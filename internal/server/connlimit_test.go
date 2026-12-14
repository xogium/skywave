// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/observe/observetest"
)

// answered reports whether a request on a new connection to addr gets a
// response.
func answered(ctx context.Context, t *testing.T, addr string) bool {
	t.Helper()
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }() // Test cleanup.
	if err := c.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Write([]byte("GET /nothing HTTP/1.1\r\nHost: example.com\r\n\r\n")); err != nil {
		return false
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		return false
	}
	_ = resp.Body.Close() // Test cleanup.
	return true
}

// dialIdle opens a connection to addr that sends nothing, after prefix.
func dialIdle(ctx context.Context, t *testing.T, addr string, prefix string) net.Conn {
	t.Helper()
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() }) // Test cleanup.
	if prefix != "" {
		if _, err := c.Write([]byte(prefix)); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func TestConnectionsPerAddress(t *testing.T) {
	for _, tt := range []struct {
		name, extra string
		refused     bool
	}{
		{name: "limited", extra: "max_connections_per_address = 2\n", refused: true},
		{name: "trusted proxy", extra: "max_connections_per_address = 2\ntrusted_proxies = [\"127.0.0.1\"]\n"},
		{name: "no limit", extra: "max_connections_per_address = 0\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var logs observetest.Logs
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			addr := freeAddr(t)
			s, _ := reloadable(t, &logs, fmt.Sprintf("%q", addr), tt.extra)
			_, done := start(ctx, t, s)
			first := dialIdle(ctx, t, addr, "")
			dialIdle(ctx, t, addr, "")
			if got := answered(ctx, t, addr); got == tt.refused {
				t.Fatalf("a third connection from one address answered = %t, want %t", got, !tt.refused)
			}
			if tt.refused {
				waitLog(t, &logs, "limit=server.max_connections_per_address")
				waitLog(t, &logs, "SW-CONNECTION-LIMIT")
				// Once a connection closes, its place is free.
				_ = first.Close() // Frees a place.
				deadline := time.Now().Add(5 * time.Second)
				for !answered(ctx, t, addr) {
					if time.Now().After(deadline) {
						t.Fatal("no place was freed after a connection closed")
					}
					time.Sleep(20 * time.Millisecond)
				}
			}
			cancel()
			if err := wait(t, done); err != nil {
				t.Errorf("Run returned %v", err)
			}
		})
	}
}

// TestConnectionsPerAddressBehindProxyProtocol checks that a socket
// with proxy_protocol counts connections by the client address its
// PROXY header gives, not by the proxy's.
func TestConnectionsPerAddressBehindProxyProtocol(t *testing.T) {
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr := freeAddr(t)
	extra := fmt.Sprintf("max_connections_per_address = 1\nproxy_protocol_from = [\"127.0.0.0/8\"]\n[[server.listener]]\naddress = %q\nproxy_protocol = true\n", addr)
	s, _ := reloadable(t, &logs, "", extra)
	_, done := start(ctx, t, s)
	const client7 = "PROXY TCP4 192.0.2.7 198.51.100.1 5000 80\r\n"
	dialIdle(ctx, t, addr, client7)
	// Each connection's PROXY header is read on its own goroutine, so
	// the first must be counted before the second is opened, or the
	// second could be counted first and the first refused.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		if l := s.limits.Load(); l != nil && l.perAddress.Count(netip.MustParseAddr("192.0.2.7")) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the first connection was not counted for its client within 5 seconds")
		}
	}
	if c := dialIdle(ctx, t, addr, client7); !closedWithoutAnswer(t, c) {
		t.Error("a second connection for one client behind the proxy was kept")
	}
	waitLog(t, &logs, "remote=192.0.2.7:5000")
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }() // Test cleanup.
	if got := wrongSource(t, c, []byte("PROXY TCP4 192.0.2.8 198.51.100.1 5000 80\r\n")); got != http.StatusUnauthorized {
		t.Errorf("another client behind the same proxy got status %d, want 401", got)
	}
	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v", err)
	}
}

func TestConnLimitsInAll(t *testing.T) {
	var logs observetest.Logs
	l := newConnLimits(0, observe.NewLogger(&logs, observe.Options{}), &observe.Counters{})
	l.maxOpen.Store(1)
	a, peerA := net.Pipe()
	defer func() { _ = peerA.Close() }() // Test cleanup.
	cc := l.admit(a, "127.0.0.1:8000")
	if cc == nil {
		t.Fatal("the first connection was refused")
	}
	for range 2 {
		b, peerB := net.Pipe()
		if l.admit(b, "127.0.0.1:8000") != nil {
			t.Fatal("a connection past the cap was admitted")
		}
		if _, err := peerB.Write([]byte("x")); err == nil {
			t.Error("a refused connection was not closed")
		}
	}
	if n := strings.Count(logs.String(), "SW-CONNECTION-LIMIT"); n != 1 {
		t.Errorf("two refusals in a row were logged %d times, want once", n)
	}
	if n := l.counters.ConnectionsRefusedFileLimit.Load(); n != 2 {
		t.Errorf("counted %d refusals at the cap, want 2", n)
	}
	if err := cc.Close(); err != nil {
		t.Fatal(err)
	}
	c, peerC := net.Pipe()
	defer func() { _ = peerC.Close() }() // Test cleanup.
	if cc := l.admit(c, "127.0.0.1:8000"); cc == nil {
		t.Error("a connection was refused after another closed")
	} else {
		_ = cc.Close() // Test cleanup.
	}
}

func TestConnectionCap(t *testing.T) {
	defer func(f func() (uint64, bool, error)) { fileLimit = f }(fileLimit)
	for _, tt := range []struct {
		limit uint64
		ok    bool
		want  int64
	}{
		{limit: 65536, ok: true, want: 65536 - reservedFiles - 2},
		{limit: 100, ok: true, want: 0},
		{limit: 1 << 62, ok: true, want: 0},
		{ok: false, want: 0},
	} {
		fileLimit = func() (uint64, bool, error) { return tt.limit, tt.ok, nil }
		if got := connectionCap(2); got != tt.want {
			t.Errorf("connectionCap with a limit of %d, %t = %d, want %d", tt.limit, tt.ok, got, tt.want)
		}
	}
}

// TestOpenFileLimits checks that HLS segment files count per address,
// but not for proxies, and in all together with connections.
func TestOpenFileLimits(t *testing.T) {
	var logs observetest.Logs
	l := newConnLimits(2, observe.NewLogger(&logs, observe.Options{}), &observe.Counters{})
	proxy, a, b, c := netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("198.51.100.1"), netip.MustParseAddr("2001:db8::1"), netip.MustParseAddr("2001:db8:0:1::1")
	l.exempt.Store(&[]netip.Prefix{netip.PrefixFrom(proxy, 32)})
	first, second := l.openFile(a), l.openFile(a)
	if first == nil || second == nil || l.openFile(a) != nil {
		t.Fatal("an address could not have exactly the 2 files that its limit allows")
	}
	if !strings.Contains(logs.String(), "SW-HLS-FILE-LIMIT") || !strings.Contains(logs.String(), "limit=server.max_connections_per_address") {
		t.Errorf("the refusal was not logged:\n%s", &logs)
	}
	first()
	if first = l.openFile(a); first == nil {
		t.Error("closing a file did not make room for another")
	}
	for range 3 {
		if l.openFile(proxy) == nil {
			t.Fatal("a proxy was held to the limit of one address")
		}
	}
	// Five files are open. With room for six descriptors, there is one
	// left, for a file or a connection.
	l.maxOpen.Store(6)
	last := l.openFile(b)
	if last == nil || l.openFile(c) != nil {
		t.Fatal("the limit in all did not allow exactly one more file")
	}
	if !strings.Contains(logs.String(), `limit="open-file limit"`) {
		t.Errorf("the refusal was not logged:\n%s", &logs)
	}
	conn := func() net.Conn {
		client, server := net.Pipe()
		t.Cleanup(func() { _ = client.Close() }) // Test cleanup.
		return server
	}
	if l.admit(conn(), "127.0.0.1:8000") != nil {
		t.Error("a connection was accepted with every descriptor in use")
	}
	last()
	cc := l.admit(conn(), "127.0.0.1:8000")
	if cc == nil {
		t.Fatal("a connection was refused after a file was closed")
	}
	if l.openFile(b) != nil {
		t.Error("a file was opened with every descriptor in use")
	}
	_ = cc.Close() // Test cleanup.
	if n := l.filesPerAddress.Count(b); n != 0 {
		t.Errorf("a refused file still counts, %d for its address", n)
	}
}

func TestRefusalsLogged(t *testing.T) {
	var r refusals
	now := time.Now()
	a := netip.MustParsePrefix("192.0.2.1/32")
	if !r.allow(a, now) || r.allow(a, now.Add(time.Second)) {
		t.Error("a group's refusals were not logged once per interval")
	}
	if !r.allow(a, now.Add(refusalLogInterval)) {
		t.Error("a refusal after the interval was not logged")
	}
	for i := range maxRefusalKeys {
		r.allow(netip.PrefixFrom(netip.AddrFrom4([4]byte{198, 51, byte(i >> 8), byte(i)}), 32), now)
	}
	if n := len(r.last); n > maxRefusalKeys {
		t.Errorf("%d groups are remembered, want at most %d", n, maxRefusalKeys)
	}
	if !r.allow(netip.MustParsePrefix("203.0.113.1/32"), now.Add(2*refusalLogInterval)) {
		t.Error("a full table was not pruned of groups logged long ago")
	}
}
