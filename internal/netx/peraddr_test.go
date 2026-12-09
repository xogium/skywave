// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package netx

import (
	"net/netip"
	"sync"
	"testing"
)

func TestGroup(t *testing.T) {
	for _, c := range []struct{ addr, want string }{
		{"192.0.2.7", "192.0.2.7/32"},
		{"::ffff:192.0.2.7", "192.0.2.7/32"},
		{"2001:db8:1:2:3:4:5:6", "2001:db8:1:2::/64"},
	} {
		got, ok := Group(netip.MustParseAddr(c.addr))
		if !ok || got.String() != c.want {
			t.Errorf("Group(%s) = %v, %t; want %s", c.addr, got, ok, c.want)
		}
	}
	if _, ok := Group(netip.Addr{}); ok {
		t.Error("the zero Addr has a group")
	}
}

func TestPerGroup(t *testing.T) {
	g := NewPerGroup(2)
	a := netip.MustParseAddr("2001:db8::1")
	sameGroup := netip.MustParseAddr("2001:db8::ffff")
	other := netip.MustParseAddr("2001:db8:0:1::1")
	if !g.Acquire(a) || !g.Acquire(sameGroup) {
		t.Fatal("a group was refused below its limit")
	}
	if g.Acquire(a) {
		t.Error("a group was allowed past its limit")
	}
	if !g.Acquire(other) {
		t.Error("another /64 was refused because of a full one")
	}
	g.Release(sameGroup)
	if !g.Acquire(a) {
		t.Error("a group was refused after it released one")
	}
	g.SetLimit(0)
	if !g.Acquire(a) {
		t.Error("a limit of 0 refused a group")
	}
	if !g.Acquire(netip.Addr{}) {
		t.Fatal("the zero Addr was refused")
	}
	for range 3 {
		g.Release(a)
	}
	g.Release(other)
	if n := len(g.counts); n != 0 {
		t.Errorf("%d groups remain after everything was released", n)
	}
	g.Release(a) // Releasing more than was acquired leaves nothing below zero.
	if g.Count(a) != 0 {
		t.Errorf("Count = %d after an extra Release, want 0", g.Count(a))
	}
}

// TestPerGroupConcurrent checks under the race detector that concurrent
// acquires never pass the limit.
func TestPerGroupConcurrent(t *testing.T) {
	const limit = 5
	g := NewPerGroup(limit)
	a := netip.MustParseAddr("192.0.2.1")
	var wg sync.WaitGroup
	var mu sync.Mutex
	got := 0
	for range 50 {
		wg.Go(func() {
			if g.Acquire(a) {
				mu.Lock()
				got++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if got != limit || g.Count(a) != limit {
		t.Errorf("%d acquires succeeded and the count is %d, want %d", got, g.Count(a), limit)
	}
}
