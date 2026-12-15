// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package httpstream

import (
	"net/netip"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/netx"
)

// TestRefusals checks that a refusal is believed for refusalMemory, for
// the address's group and the mount only.
func TestRefusals(t *testing.T) {
	var r refusals
	now := time.Unix(1_800_000_000, 0)
	addr := netip.MustParseAddr("2001:db8:1:2::7")
	r.remember(addr, "/live", now)
	for _, tt := range []struct {
		name  string
		addr  string
		mount string
		at    time.Duration
		want  bool
	}{
		{"the same address", "2001:db8:1:2::7", "/live", time.Second, true},
		{"another address of its /64", "2001:db8:1:2::8", "/live", time.Second, true},
		{"another /64", "2001:db8:1:3::7", "/live", time.Second, false},
		{"another mount", "2001:db8:1:2::7", "/other", time.Second, false},
		{"once the memory has passed", "2001:db8:1:2::7", "/live", refusalMemory, false},
	} {
		if got := r.refused(netip.MustParseAddr(tt.addr), tt.mount, now.Add(tt.at)); got != tt.want {
			t.Errorf("%s: refused %t, want %t", tt.name, got, tt.want)
		}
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
