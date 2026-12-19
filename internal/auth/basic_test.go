// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package auth

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/observe"
)

// testHash returns a cheap hash of password.
func testHash(t testing.TB, password string) *Hash {
	t.Helper()
	s, err := HashPassword([]byte(password), Params{Memory: 64, Time: 1, Threads: 1, SaltLen: 16, KeyLen: 32}, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	h, err := ParseHash(s)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// syncLog collects log output from concurrent goroutines.
type syncLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *syncLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *syncLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// clock is a fake clock for the backoff.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// authEnv is a Verifier with a fake clock and a hash of "secret" for the
// user "source", with helpers to authenticate as a client.
type authEnv struct {
	v     *Verifier
	h     *Hash
	clock *clock
	log   *syncLog
}

func newAuthEnv(t testing.TB, slots int) *authEnv {
	t.Helper()
	e := &authEnv{v: NewVerifier(slots), h: testHash(t, "secret"), clock: &clock{t: time.Unix(1_800_000_000, 0)}, log: &syncLog{}}
	e.v.now = e.clock.now
	e.v.backoff = newBackoff(e.clock.now())
	return e
}

// try authenticates from client with user and pass, or with no
// credentials when user is empty.
func (e *authEnv) try(ctx context.Context, t testing.TB, client, user, pass string) Outcome {
	t.Helper()
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.com/live", nil)
	if err != nil {
		t.Fatal(err)
	}
	if user != "" {
		r.SetBasicAuth(user, pass)
	}
	var addr netip.Addr
	if client != "" {
		addr = netip.MustParseAddr(client)
	}
	return e.v.Authenticate(ctx, Check{
		Request: r, Client: addr, Mount: "/live", User: "source", Hash: e.h,
		Log: observe.NewLogger(e.log, observe.Options{}), Subject: "A thing", ID: observe.NewMessageID("SW-TEST-AUTH"),
	})
}

func TestAuthenticate(t *testing.T) {
	tests := []struct {
		name, user, pass string
		ok               bool
		logged           string
	}{
		{name: "match", user: "source", pass: "secret", ok: true},
		{name: "wrong password", user: "source", pass: "nope", logged: "A thing gave a wrong user name or password, so it was refused."},
		{name: "wrong user", user: "dj", pass: "secret", logged: "A thing gave a wrong user name or password, so it was refused."},
		{name: "none", logged: "A thing sent no user name and password, so it was refused."},
	}
	for _, tt := range tests {
		e := newAuthEnv(t, 1)
		out := e.try(context.Background(), t, "192.0.2.1", tt.user, tt.pass)
		if out.Accepted != tt.ok || out.RetryAfter != 0 {
			t.Errorf("%s: Authenticate = %+v, want accepted %v", tt.name, out, tt.ok)
		}
		line := e.log.String()
		if tt.ok {
			if line != "" {
				t.Errorf("%s: a success logged %q", tt.name, line)
			}
			continue
		}
		if !strings.Contains(line, "WARN "+tt.logged) || !strings.Contains(line, "id=SW-TEST-AUTH") || strings.Contains(line, "nope") {
			t.Errorf("%s: logged %q, want %q with id=SW-TEST-AUTH and no password", tt.name, line, tt.logged)
		}
	}
}

// TestAuthenticateLogin checks that credentials given as a Login, not in
// a request, are checked and counted toward the backoff the same way.
func TestAuthenticateLogin(t *testing.T) {
	e := newAuthEnv(t, 1)
	check := func(user, pass string) Outcome {
		return e.v.Authenticate(context.Background(), Check{
			Login: &Login{User: user, Password: pass}, Client: netip.MustParseAddr("192.0.2.1"), Mount: "/live", User: "source", Hash: e.h,
			Log: observe.NewLogger(e.log, observe.Options{}), Subject: "A thing", ID: observe.NewMessageID("SW-TEST-AUTH"),
		})
	}
	if out := check("source", "secret"); !out.Accepted {
		t.Errorf("the right Login was refused: %+v", out)
	}
	for range 3 {
		if out := check("source", "nope"); out.Accepted {
			t.Fatalf("a wrong Login was accepted")
		}
	}
	if out := check("source", "secret"); out.Accepted || out.RetryAfter == 0 {
		t.Errorf("after 3 wrong Logins the address was not backed off: %+v", out)
	}
	if strings.Contains(e.log.String(), "nope") {
		t.Errorf("a password was logged: %s", e.log.String())
	}
}

func TestAuthenticateNoFreeSlot(t *testing.T) {
	e := newAuthEnv(t, 1)
	e.v.slots <- struct{}{}
	defer func() { <-e.v.slots }()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if out := e.try(ctx, t, "192.0.2.1", "source", "secret"); out.Accepted || out.RetryAfter != 0 {
		t.Errorf("Authenticate with no free slot = %+v, want a refusal", out)
	}
	if !strings.Contains(e.log.String(), "A thing was refused because its password could not be checked in time.") {
		t.Errorf("logged %q", e.log.String())
	}
	if e.v.backoff.size() != 0 {
		t.Error("a check that never ran counted as a failure")
	}
}

func TestAuthenticateBacksOff(t *testing.T) {
	e := newAuthEnv(t, 1)
	ctx := context.Background()
	for i := 1; i < freeFailures; i++ {
		if out := e.try(ctx, t, "192.0.2.1", "source", "nope"); out.RetryAfter != 0 {
			t.Fatalf("failure %d: backed off already: %+v", i, out)
		}
	}
	if strings.Contains(e.log.String(), "SW-AUTH-BACKOFF") {
		t.Fatal("the free failures started a backoff")
	}
	e.try(ctx, t, "192.0.2.1", "source", "nope")
	if n := strings.Count(e.log.String(), "SW-AUTH-BACKOFF"); n != 1 {
		t.Fatalf("SW-AUTH-BACKOFF logged %d times after the third failure, want once:\n%s", n, e.log.String())
	}
	if !strings.Contains(e.log.String(), "addresses=192.0.2.1/32 failures=3 delay=2s") {
		t.Errorf("backoff line lacks the group, count or delay:\n%s", e.log.String())
	}

	// While backed off, even the right password is refused without a
	// check, and nothing more is logged.
	before := e.log.String()
	for range 5 {
		if out := e.try(ctx, t, "192.0.2.1", "source", "secret"); out.Accepted || out.RetryAfter != 2*time.Second || out.RetryAfterSeconds() != 2 {
			t.Errorf("a request during the backoff = %+v, want a refusal with 2s to wait", out)
		}
	}
	if e.log.String() != before {
		t.Errorf("refusals during the backoff were logged:\n%s", strings.TrimPrefix(e.log.String(), before))
	}

	// Other addresses are unaffected.
	if out := e.try(ctx, t, "192.0.2.2", "source", "secret"); !out.Accepted {
		t.Errorf("another address = %+v, want it accepted", out)
	}

	// Once the delay has passed, the right password is accepted and the
	// address starts afresh.
	e.clock.advance(1500 * time.Millisecond)
	if out := e.try(ctx, t, "192.0.2.1", "source", "secret"); out.RetryAfterSeconds() != 1 {
		t.Errorf("half a second before the end = %+v, want 1 second to wait, rounded up", out)
	}
	e.clock.advance(500 * time.Millisecond)
	if out := e.try(ctx, t, "192.0.2.1", "source", "secret"); !out.Accepted {
		t.Errorf("after the delay = %+v, want it accepted", out)
	}
	if e.v.backoff.size() != 0 {
		t.Error("a success did not clear the address's failures")
	}
}

func TestBackoffDelays(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	b := newBackoff(now)
	addr := netip.MustParseAddr("192.0.2.1")
	var got []time.Duration
	for range 12 {
		_, _, d := b.fail(addr, "", now)
		got = append(got, d)
		now = now.Add(d + time.Second)
	}
	want := []time.Duration{0, 0, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second,
		64 * time.Second, 128 * time.Second, 256 * time.Second, 5 * time.Minute, 5 * time.Minute}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("delays = %v, want %v", got, want)
	}

	// After a quiet period the count starts again.
	now = now.Add(backoffQuiet)
	if d := b.blocked(addr, now); d != 0 {
		t.Errorf("blocked after a quiet period = %v", d)
	}
	if _, count, d := b.fail(addr, "", now); count != 1 || d != 0 {
		t.Errorf("first failure after a quiet period: count %d, delay %v; want 1, 0", count, d)
	}
}

func TestBackoffGroups(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	b := newBackoff(now)
	for range freeFailures {
		b.fail(netip.MustParseAddr("2001:db8:0:1::1"), "", now)
	}
	tests := []struct {
		addr    string
		blocked bool
	}{
		{"2001:db8:0:1::1", true},
		{"2001:db8:0:1:ffff:ffff:ffff:ffff", true},
		{"2001:db8:0:2::1", false},
		{"192.0.2.1", false},
	}
	for _, tt := range tests {
		if got := b.blocked(netip.MustParseAddr(tt.addr), now) > 0; got != tt.blocked {
			t.Errorf("%s blocked = %v, want %v", tt.addr, got, tt.blocked)
		}
	}

	for range freeFailures {
		b.fail(netip.MustParseAddr("::ffff:192.0.2.9"), "", now)
	}
	if b.blocked(netip.MustParseAddr("192.0.2.9"), now) == 0 {
		t.Error("an IPv4 address in IPv6 form is not grouped with its IPv4 form")
	}
	if b.blocked(netip.MustParseAddr("192.0.2.10"), now) != 0 {
		t.Error("IPv4 addresses are grouped beyond /32")
	}

	for range 10 {
		b.fail(netip.Addr{}, "", now)
	}
	if b.blocked(netip.Addr{}, now) != 0 {
		t.Error("the zero address was backed off")
	}
}

func TestBackoffEviction(t *testing.T) {
	start := time.Unix(1_800_000_000, 0)
	b := newBackoff(start)
	addr := func(i int) netip.Addr {
		var a [4]byte
		binary.BigEndian.PutUint32(a[:], 10<<24|uint32(i)) //nolint:gosec // i is below backoffSize.
		return netip.AddrFrom4(a)
	}
	for i := range backoffSize {
		b.fail(addr(i), "", start.Add(time.Duration(i)*time.Millisecond))
	}
	if b.size() != backoffSize {
		t.Fatalf("size = %d, want %d", b.size(), backoffSize)
	}
	// A new group evicts the one whose last failure is oldest.
	now := start.Add(backoffSize * time.Millisecond)
	b.fail(addr(backoffSize), "", now)
	if b.size() != backoffSize {
		t.Errorf("size = %d after eviction, want %d", b.size(), backoffSize)
	}
	_, k0, _ := group(addr(0))
	_, k1, _ := group(addr(1))
	b.mu.Lock()
	_, first := b.groups[k0]
	_, second := b.groups[k1]
	b.mu.Unlock()
	if first || !second {
		t.Errorf("after eviction: oldest present %v, next oldest present %v; want only the oldest gone", first, second)
	}
}

func TestAuthenticateRechecksAfterWaiting(t *testing.T) {
	e := newAuthEnv(t, 1)
	e.v.slots <- struct{}{} // Hold the only slot.
	waiting := make(chan struct{})
	e.v.waiting = func() { close(waiting) }
	done := make(chan Outcome)
	go func() { done <- e.try(context.Background(), t, "192.0.2.1", "source", "secret") }()
	<-waiting
	e.v.waiting = nil
	// The address is backed off while the request waits.
	for range freeFailures {
		e.v.backoff.fail(netip.MustParseAddr("192.0.2.1"), "", e.clock.now())
	}
	<-e.v.slots
	if out := <-done; out.Accepted || out.RetryAfter == 0 {
		t.Errorf("a request that waited while its address was backed off = %+v, want a refusal without a check", out)
	}
	if len(e.v.slots) != 0 {
		t.Error("the slot was not released")
	}
}

func TestAuthenticateConcurrent(t *testing.T) {
	e := newAuthEnv(t, 2)
	ctx := context.Background()
	var wg sync.WaitGroup
	var mu sync.Mutex
	var refusedGood []Outcome
	for i := range 64 {
		wg.Go(func() {
			// Even goroutines are good sources at their own addresses; odd
			// ones guess from a few attacking addresses.
			if i%2 == 0 {
				out := e.try(ctx, t, fmt.Sprintf("198.51.100.%d", i), "source", "secret")
				if !out.Accepted {
					mu.Lock()
					refusedGood = append(refusedGood, out)
					mu.Unlock()
				}
				return
			}
			for j := range 5 {
				e.try(ctx, t, fmt.Sprintf("203.0.113.%d", (i+j)%4), "source", "guess")
				e.clock.advance(time.Millisecond)
			}
		})
	}
	wg.Wait()
	if len(refusedGood) > 0 {
		t.Errorf("%d good sources were refused: %+v", len(refusedGood), refusedGood)
	}
	if n := e.v.backoff.size(); n != 4 {
		t.Errorf("%d address groups recorded, want the 4 attacking ones", n)
	}
	if len(e.v.slots) != 0 {
		t.Errorf("%d slots still taken", len(e.v.slots))
	}
}

func TestClientAddr(t *testing.T) {
	tests := []struct{ remote, want string }{
		{"192.0.2.7:4000", "192.0.2.7"},
		{"[2001:db8::1]:4000", "2001:db8::1"},
		{"[::ffff:192.0.2.7]:4000", "192.0.2.7"},
		{"not an address", "invalid IP"},
		{"", "invalid IP"},
	}
	for _, tt := range tests {
		r := &http.Request{RemoteAddr: tt.remote}
		if got := ClientAddr(r).String(); got != tt.want {
			t.Errorf("ClientAddr(%q) = %s, want %s", tt.remote, got, tt.want)
		}
	}
}

// TestBackoffWideTier checks that failures spread over many /64s of one
// IPv6 /48 back off the whole /48 once it has used its free failures,
// without touching other /48s, and that the /48's entry outlasts the
// /64s cycling through the table.
func TestBackoffWideTier(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	b := newBackoff(now)
	addrIn := func(subnet int) netip.Addr {
		a := [16]byte{0x20, 0x01, 0x0d, 0xb8, 0, 1, 15: 1}
		binary.BigEndian.PutUint16(a[6:8], uint16(subnet)) //nolint:gosec // Tests use subnets below 65536.
		return netip.AddrFrom16(a)
	}
	for i := range wideFreeFailures - 1 {
		if _, _, d := b.fail(addrIn(i), "", now); d != 0 {
			t.Fatalf("failure %d, one per /64, started a delay of %s", i+1, d)
		}
	}
	g, count, d := b.fail(addrIn(wideFreeFailures), "", now)
	if d == 0 || g.Bits() != 48 || count != wideFreeFailures {
		t.Fatalf("failure %d of the /48 gave group %s, count %d, delay %s; want the /48 backed off", wideFreeFailures, g, count, d)
	}
	if b.blocked(addrIn(5000), now) == 0 {
		t.Error("a fresh /64 of the backed-off /48 is not blocked")
	}
	if b.blocked(netip.MustParseAddr("2001:db8:2::1"), now) != 0 {
		t.Error("another /48 is blocked")
	}
	b.succeed(addrIn(0), "")
	if b.blocked(addrIn(0), now) == 0 {
		t.Error("a success from one /64 cleared the whole /48")
	}
	// Filling the table with other groups does not evict the /48, whose
	// last failure is always the newest.
	for i := range backoffSize {
		now = now.Add(time.Millisecond)
		b.fail(addrIn(i), "", now)
	}
	if b.blocked(addrIn(9999), now) == 0 {
		t.Error("the /48 was forgotten while its /64s cycled through the table")
	}
}

// TestBackoffSuccessOfOthers checks that a success clears only failures
// that were all against the same credentials, so that someone holding
// one valid credential cannot guess another's password without end.
func TestBackoffSuccessOfOthers(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	addr := netip.MustParseAddr("192.0.2.7")
	admin, listener := Target("", "admin"), Target("listener /live", "alice")

	b := newBackoff(now)
	for range 200 {
		b.fail(addr, admin, now)
		b.fail(addr, admin, now)
		b.succeed(addr, listener)
		if d := b.blocked(addr, now); d > 0 {
			return // Backed off, as it should be.
		}
	}
	t.Error("200 rounds of two wrong admin passwords and one right listener login were never backed off")

	b = newBackoff(now)
	b.fail(addr, admin, now)
	b.fail(addr, admin, now)
	b.succeed(addr, admin)
	if _, count, _ := b.fail(addr, admin, now); count != 1 {
		t.Errorf("after mistakes and then the right password, the next failure counted %d, want 1", count)
	}

	b = newBackoff(now)
	b.fail(addr, admin, now)
	b.fail(addr, listener, now)
	b.succeed(addr, admin)
	if _, count, _ := b.fail(addr, admin, now); count != 3 {
		t.Errorf("failures against two credentials were cleared by a success of one: the next counted %d, want 3", count)
	}
}

// tryStreaming authenticates from client with user and pass for the
// mount while a source that logged in as streaming streams to it.
func (e *authEnv) tryStreaming(t testing.TB, streaming *SourceLogin, client, user, pass string) Outcome {
	t.Helper()
	return e.v.Authenticate(context.Background(), Check{
		Login: &Login{User: user, Password: pass}, Client: netip.MustParseAddr(client), Mount: "/live", User: "source", Hash: e.h, Streaming: streaming,
		Log: observe.NewLogger(e.log, observe.Options{}), Subject: "A thing", ID: observe.NewMessageID("SW-TEST-AUTH"),
	})
}

// TestAuthenticateStreaming checks that the credentials a streaming
// source logged in with pass besides the mount's own, from the source's
// address group only.
func TestAuthenticateStreaming(t *testing.T) {
	old := testHash(t, "old")
	v4 := &SourceLogin{User: "source", Hash: old, Client: netip.MustParseAddr("192.0.2.7")}
	v6 := &SourceLogin{User: "source", Hash: old, Client: netip.MustParseAddr("2001:db8::1")}
	renamed := &SourceLogin{User: "former", Hash: old, Client: v4.Client}
	for _, tt := range []struct {
		name               string
		streaming          *SourceLogin
		client, user, pass string
		want               bool
	}{
		{"earlier password", v4, "192.0.2.7", "source", "old", true},
		{"earlier password, written as IPv6", v4, "::ffff:192.0.2.7", "source", "old", true},
		{"present password", v4, "192.0.2.7", "source", "secret", true},
		{"present password from elsewhere", v4, "192.0.2.8", "source", "secret", true},
		{"earlier password from elsewhere", v4, "192.0.2.8", "source", "old", false},
		{"earlier password from the same /64", v6, "2001:db8::2", "source", "old", true},
		{"earlier password from another /64", v6, "2001:db8:0:1::1", "source", "old", false},
		{"wrong password", v4, "192.0.2.7", "source", "guess", false},
		{"earlier user name and password", renamed, "192.0.2.7", "former", "old", true},
		{"earlier user name, present password", renamed, "192.0.2.7", "former", "secret", false},
		{"present user name, earlier password", renamed, "192.0.2.7", "source", "old", false},
		{"earlier password without a source", nil, "192.0.2.7", "source", "old", false},
		{"earlier password of a source at an unknown address", &SourceLogin{User: "source", Hash: old}, "192.0.2.7", "source", "old", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newAuthEnv(t, 1)
			// The second time, a success is remembered.
			for range 2 {
				if out := e.tryStreaming(t, tt.streaming, tt.client, tt.user, tt.pass); out.Accepted != tt.want {
					t.Errorf("Accepted = %v, want %v", out.Accepted, tt.want)
				}
			}
		})
	}
}

// TestAuthenticateStreamingRemembered checks that a streaming source's
// earlier password is remembered apart from the mount's own, so that
// neither costs argon2id each time while both are in use, and that it is
// refused at once when the source has left.
func TestAuthenticateStreamingRemembered(t *testing.T) {
	e := newAuthEnv(t, 1)
	s := &SourceLogin{User: "source", Hash: testHash(t, "old"), Client: netip.MustParseAddr("192.0.2.7")}
	e.tryStreaming(t, s, "192.0.2.7", "source", "old")
	e.tryStreaming(t, s, "192.0.2.7", "source", "secret")
	checks := 0
	e.v.waiting = func() { checks++ }
	for range 3 {
		for _, pass := range []string{"old", "secret"} {
			if out := e.tryStreaming(t, s, "192.0.2.7", "source", pass); !out.Accepted {
				t.Errorf("the password %q was refused", pass)
			}
		}
	}
	if checks != 0 {
		t.Errorf("remembered passwords were checked with argon2id %d times", checks)
	}
	if out := e.tryStreaming(t, nil, "192.0.2.7", "source", "old"); out.Accepted {
		t.Error("the earlier password was accepted after the source left")
	}
}

// TestAuthenticateStreamingKeepsFailures checks that a success with a
// streaming source's earlier password does not clear failures, so that
// it cannot be used to guess the mount's present password without end.
func TestAuthenticateStreamingKeepsFailures(t *testing.T) {
	e := newAuthEnv(t, 1)
	s := &SourceLogin{User: "source", Hash: testHash(t, "old"), Client: netip.MustParseAddr("192.0.2.7")}
	for i := range freeFailures {
		if out := e.tryStreaming(t, s, "192.0.2.7", "source", "old"); !out.Accepted {
			t.Fatalf("the earlier password was refused after %d failures", i)
		}
		if out := e.tryStreaming(t, s, "192.0.2.7", "source", "guess"); out.Accepted || out.RetryAfter > 0 {
			t.Fatalf("guess %d gave %+v", i+1, out)
		}
	}
	if out := e.tryStreaming(t, s, "192.0.2.7", "source", "old"); out.RetryAfter == 0 {
		t.Errorf("%d guesses between right logins were not backed off: %+v", freeFailures, out)
	}
}
