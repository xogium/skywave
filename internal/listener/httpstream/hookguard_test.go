// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package httpstream

import (
	"context"
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/netx"
)

// TestRefusals checks that a refusal is believed for refusalMemory, for
// the address's group, the mount and the same request only.
func TestRefusals(t *testing.T) {
	var r refusals
	now := time.Unix(1_800_000_000, 0)
	sum := func(host, target, agent string) [32]byte {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, target, nil)
		req.Host = host
		req.Header.Set("User-Agent", agent)
		return requestSum(req)
	}
	old := sum("example.com", "/live?token=old", "Player/1")
	r.remember(netip.MustParseAddr("2001:db8:1:2::7"), "/live", old, now)
	for _, tt := range []struct {
		name    string
		addr    string
		mount   string
		request [32]byte
		at      time.Duration
		want    bool
	}{
		{"the same address", "2001:db8:1:2::7", "/live", old, time.Second, true},
		{"another address of its /64", "2001:db8:1:2::8", "/live", old, time.Second, true},
		{"another /64", "2001:db8:1:3::7", "/live", old, time.Second, false},
		{"another mount", "2001:db8:1:2::7", "/other", old, time.Second, false},
		{"another link", "2001:db8:1:2::7", "/live", sum("example.com", "/live?token=new", "Player/1"), time.Second, false},
		{"another application", "2001:db8:1:2::7", "/live", sum("example.com", "/live?token=old", "Player/2"), time.Second, false},
		{"another host", "2001:db8:1:2::7", "/live", sum("example.net", "/live?token=old", "Player/1"), time.Second, false},
		{"once the memory has passed", "2001:db8:1:2::7", "/live", old, refusalMemory, false},
	} {
		if got := r.refused(netip.MustParseAddr(tt.addr), tt.mount, tt.request, now.Add(tt.at)); got != tt.want {
			t.Errorf("%s: refused %t, want %t", tt.name, got, tt.want)
		}
	}
}

// TestRefusalsOfManyLinks checks that an address group whose requests
// change each time is refused once maxRefusedRequests of them were, until
// one is forgotten, and that the memory stays bounded.
func TestRefusalsOfManyLinks(t *testing.T) {
	var r refusals
	now := time.Unix(1_800_000_000, 0)
	addr := netip.MustParseAddr("192.0.2.1")
	link := func(n int) (sum [32]byte) {
		binary.BigEndian.PutUint64(sum[:], uint64(n)) //nolint:gosec // Any distinct number will do.
		return sum
	}
	for i := range maxRefusedRequests {
		at := now.Add(time.Duration(i) * time.Millisecond)
		if r.refused(addr, "/live", link(i), at) {
			t.Fatalf("link %d was refused without being asked about", i+1)
		}
		r.remember(addr, "/live", link(i), at)
	}
	r.remember(addr, "/live", link(-1), now.Add(time.Second))
	if n := len(r.known[refusalKey{netip.MustParsePrefix("192.0.2.1/32"), "/live"}]); n != maxRefusedRequests {
		t.Errorf("%d links are remembered for the address, want %d", n, maxRefusedRequests)
	}
	if !r.refused(addr, "/live", link(1000), now.Add(time.Second)) {
		t.Error("a new link from an address with the most refused links was not refused")
	}
	if r.refused(netip.MustParseAddr("192.0.2.2"), "/live", link(1000), now.Add(time.Second)) {
		t.Error("another address was refused")
	}
	if r.refused(addr, "/live", link(1000), now.Add(refusalMemory)) {
		t.Error("a new link was still refused after the first refusal was forgotten")
	}
	for i := range maxRefusals + 10 {
		r.remember(netip.AddrFrom4([4]byte{198, 18, byte(i >> 8), byte(i)}), "/live", link(1), now)
	}
	if n := len(r.known); n > maxRefusals {
		t.Errorf("%d addresses are remembered, want at most %d", n, maxRefusals)
	}
}

// TestHooksPerNetwork checks that the /64s of one IPv6 /48 share
// maxHooksPerNetwork webhook requests, and that IPv4 is not counted.
func TestHooksPerNetwork(t *testing.T) {
	g := netx.NewPerGroup(maxHooksPerNetwork)
	for i := range maxHooksPerNetwork {
		addr := netip.AddrFrom16([16]byte{0x20, 0x01, 0x0d, 0xb8, 0, 1, byte(i >> 8), byte(i), 15: 1})
		if !g.Acquire(network(addr)) {
			t.Fatalf("request %d of the /48 was refused", i+1)
		}
	}
	if g.Acquire(network(netip.MustParseAddr("2001:db8:1:ff00::1"))) {
		t.Error("a /64 of a /48 that has every request it may have got one more")
	}
	if !g.Acquire(network(netip.MustParseAddr("2001:db8:2::1"))) {
		t.Error("another /48 was refused")
	}
	if network(netip.MustParseAddr("192.0.2.1")).IsValid() {
		t.Error("an IPv4 address was given a network to count in")
	}
}
