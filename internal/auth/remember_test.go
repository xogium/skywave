// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package auth

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// noSlots takes every verification slot until the test ends, so that any
// request needing argon2id is refused as unable to be checked in time,
// and returns a context that has already ended.
func noSlots(t *testing.T, e *authEnv) context.Context {
	t.Helper()
	for range cap(e.v.slots) {
		e.v.slots <- struct{}{}
	}
	t.Cleanup(func() {
		for range cap(e.v.slots) {
			<-e.v.slots
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

func TestRememberedSuccess(t *testing.T) {
	e := newAuthEnv(t, 1)
	if out := e.try(context.Background(), t, "192.0.2.1", "source", "secret"); !out.Accepted {
		t.Fatalf("first login = %+v", out)
	}
	if e.v.memory.size() != 1 {
		t.Fatalf("%d successes remembered, want 1", e.v.memory.size())
	}
	// The mount and user name are the entry's key; the password must
	// appear nowhere.
	if strings.Contains(fmt.Sprintf("%+v %x", e.v.memory.entries, e.v.memory.entries[rememberKey{"/live", "source"}].mac), "secret") {
		t.Error("the remembered entry holds the password in the clear")
	}

	// With every slot taken, only a remembered success can pass.
	ctx := noSlots(t, e)
	if out := e.try(ctx, t, "192.0.2.99", "source", "secret"); !out.Accepted {
		t.Errorf("the same credentials again = %+v, want them accepted without argon2id", out)
	}

	// A wrong password is not matched, goes on to argon2id, and leaves the
	// entry in place.
	if out := e.try(ctx, t, "192.0.2.1", "source", "nope"); out.Accepted {
		t.Error("a wrong password was accepted")
	}
	if !strings.Contains(e.log.String(), "could not be checked in time") {
		t.Errorf("a wrong password did not go on to argon2id:\n%s", e.log.String())
	}
	if e.v.memory.size() != 1 {
		t.Error("a wrong password removed the remembered success")
	}

	// Another user name or mount does not match.
	if out := e.try(ctx, t, "192.0.2.1", "dj", "secret"); out.Accepted {
		t.Error("another user name matched")
	}
	e.v.memory.remember("/other", "source", "secret", e.h, e.clock.now())
	if !e.v.memory.match("/other", "source", "secret", e.h, e.clock.now()) || e.v.memory.match("/other", "source", "secreT", e.h, e.clock.now()) {
		t.Error("matching is not by exact password")
	}

	// Entries expire rememberFor after the check, however often used.
	e.clock.advance(rememberFor - time.Second)
	if out := e.try(ctx, t, "192.0.2.1", "source", "secret"); !out.Accepted {
		t.Error("the success was forgotten before it expired")
	}
	e.clock.advance(time.Second)
	if out := e.try(ctx, t, "192.0.2.1", "source", "secret"); out.Accepted {
		t.Error("an expired success was still accepted")
	}
}

func TestWrongPasswordNotRemembered(t *testing.T) {
	e := newAuthEnv(t, 1)
	e.try(context.Background(), t, "192.0.2.1", "source", "nope")
	e.try(context.Background(), t, "192.0.2.1", "dj", "secret")
	if e.v.memory.size() != 0 {
		t.Errorf("%d entries after only failures, want none", e.v.memory.size())
	}
}

func TestRememberedSuccessNeedsSameHash(t *testing.T) {
	e := newAuthEnv(t, 1)
	e.try(context.Background(), t, "192.0.2.1", "source", "secret")

	// The same hash parsed again, as for a mount created anew, matches.
	same, err := ParseHash(e.h.String())
	if err != nil {
		t.Fatal(err)
	}
	if !e.v.memory.match("/live", "source", "secret", same, e.clock.now()) {
		t.Error("an equal hash parsed again did not match")
	}

	// A new hash of the same password does not, and drops the entry.
	if e.v.memory.match("/live", "source", "secret", testHash(t, "secret"), e.clock.now()) {
		t.Error("a success was accepted against a different hash")
	}
	if e.v.memory.size() != 0 {
		t.Error("an entry for a changed hash was kept")
	}
}

func TestRememberEviction(t *testing.T) {
	m := newMemory(time.Unix(1_800_000_000, 0))
	h := &Hash{}
	now := m.start
	for i := range rememberSize {
		m.remember(fmt.Sprintf("/m%d", i), "source", "pw", h, now.Add(time.Duration(i)*time.Millisecond))
	}
	m.remember("/new", "source", "pw", h, now.Add(time.Hour))
	if m.size() != rememberSize {
		t.Errorf("size = %d, want %d", m.size(), rememberSize)
	}
	if _, ok := m.entries[rememberKey{"/m0", "source"}]; ok {
		t.Error("the entry expiring soonest was not evicted")
	}
	if _, ok := m.entries[rememberKey{"/m1", "source"}]; !ok {
		t.Error("an entry other than the soonest expiring was evicted")
	}
	// Replacing an existing entry evicts nothing.
	m.remember("/m5", "source", "pw", h, now.Add(time.Hour))
	if m.size() != rememberSize {
		t.Errorf("size = %d after replacing an entry", m.size())
	}
}

func TestMACSeparatesFields(t *testing.T) {
	m := newMemory(time.Now())
	if m.mac("/ab", "c", "d") == m.mac("/a", "bc", "d") || m.mac("/a", "b", "cd") == m.mac("/a", "bc", "d") {
		t.Error("moving bytes between fields gives the same HMAC")
	}
	if newMemory(time.Now()).mac("/a", "b", "c") == m.mac("/a", "b", "c") {
		t.Error("two tables share a key")
	}
}

func TestForget(t *testing.T) {
	e := newAuthEnv(t, 1)
	e.try(context.Background(), t, "192.0.2.1", "source", "secret")
	e.v.Forget()
	if e.v.memory.size() != 0 {
		t.Error("Forget kept an entry")
	}
}

func TestRememberConcurrent(t *testing.T) {
	e := newAuthEnv(t, 2)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var wrong []string
	for i := range 64 {
		wg.Go(func() {
			client := fmt.Sprintf("198.51.100.%d", i%16)
			for j := range 20 {
				pass := "secret"
				if (i+j)%5 == 0 {
					pass = "nope"
				}
				out := e.try(context.Background(), t, client, "source", pass)
				if out.RetryAfter == 0 && out.Accepted != (pass == "secret") {
					mu.Lock()
					wrong = append(wrong, fmt.Sprintf("%s with %s: %+v", client, pass, out))
					mu.Unlock()
				}
				if j%7 == 0 {
					e.v.Forget()
				}
				e.clock.advance(time.Second)
			}
		})
	}
	wg.Wait()
	if len(wrong) > 0 {
		t.Errorf("%d wrong outcomes, such as %s", len(wrong), wrong[0])
	}
	if e.v.memory.size() > 1 {
		t.Errorf("%d entries for one mount and user", e.v.memory.size())
	}
}

// TestBackoffBeforeRemembered checks that an address group backed off
// after wrong passwords is refused even with a remembered success: the
// memory saves argon2id work for known credentials, it does not let a
// guesser's addresses past the backoff.
func TestBackoffBeforeRemembered(t *testing.T) {
	e := newAuthEnv(t, 1)
	if out := e.try(context.Background(), t, "192.0.2.1", "source", "secret"); !out.Accepted {
		t.Fatalf("first login = %+v", out)
	}
	for range freeFailures + 1 {
		e.try(context.Background(), t, "192.0.2.50", "source", "guess")
	}
	out := e.try(context.Background(), t, "192.0.2.50", "source", "secret")
	if out.Accepted || out.RetryAfter <= 0 {
		t.Errorf("a backed-off address with remembered credentials got %+v, want a refusal with Retry-After", out)
	}
}

// TestRememberedPerHash checks that a success remembered for one kind of
// login, such as a listener of a users file, is not taken for another
// with the same mount and user name, such as the mount's source, whose
// hash differs.
func TestRememberedPerHash(t *testing.T) {
	e := newAuthEnv(t, 1)
	listener := testHash(t, "listen-pw")
	e.v.memory.remember("/live", "source", "listen-pw", listener, e.clock.now())
	ctx := noSlots(t, e)
	if out := e.try(ctx, t, "192.0.2.1", "source", "listen-pw"); out.Accepted {
		t.Error("a listener's remembered login was accepted as the source's")
	}
}
