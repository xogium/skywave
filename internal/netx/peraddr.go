// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package netx

import (
	"net/netip"
	"sync"
	"sync/atomic"
)

// Group returns the address group of addr: the address itself for IPv4,
// including IPv4-mapped IPv6 addresses, and its /64 for IPv6, since one
// host usually controls a whole /64. It reports false for the zero Addr.
func Group(addr netip.Addr) (netip.Prefix, bool) {
	if !addr.IsValid() {
		return netip.Prefix{}, false
	}
	addr = addr.Unmap()
	if addr.Is4() {
		return netip.PrefixFrom(addr, 32), true
	}
	p, err := addr.Prefix(64)
	if err != nil {
		return netip.Prefix{}, false
	}
	return p, true
}

// RemoteAddr returns the IP address of remote, an http.Request's
// RemoteAddr, unmapped, or the zero Addr when it is not an address and
// port.
func RemoteAddr(remote string) netip.Addr {
	ap, err := netip.ParseAddrPort(remote)
	if err != nil {
		return netip.Addr{}
	}
	return ap.Addr().Unmap()
}

// PerGroup counts what each address group holds open, such as
// connections or listeners, and refuses a group more than its limit.
// The zero Addr belongs to no group and is never refused. The mutex is
// held only for map operations; the map holds only groups with a count,
// so its size is bounded by what is open.
type PerGroup struct {
	limit  atomic.Int64
	mu     sync.Mutex
	counts map[netip.Prefix]int
}

// NewPerGroup returns a PerGroup allowing each group limit at once; 0
// or less allows any number.
func NewPerGroup(limit int) *PerGroup {
	g := &PerGroup{counts: make(map[netip.Prefix]int)}
	g.SetLimit(limit)
	return g
}

// SetLimit changes the limit. What groups already hold stays open; a
// group over the new limit is refused until it falls below it.
func (g *PerGroup) SetLimit(limit int) { g.limit.Store(int64(limit)) }

// Limit returns the limit.
func (g *PerGroup) Limit() int { return int(g.limit.Load()) }

// Acquire counts one more for addr's group and reports true, or reports
// false, counting nothing, when the group already holds the limit. The
// zero Addr is always allowed and never counted.
func (g *PerGroup) Acquire(addr netip.Addr) bool {
	p, ok := Group(addr)
	if !ok {
		return true
	}
	limit := g.limit.Load()
	g.mu.Lock()
	defer g.mu.Unlock()
	if limit > 0 && int64(g.counts[p]) >= limit {
		return false
	}
	g.counts[p]++
	return true
}

// Release uncounts one that Acquire counted for addr.
func (g *PerGroup) Release(addr netip.Addr) {
	p, ok := Group(addr)
	if !ok {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	switch n := g.counts[p]; {
	case n > 1:
		g.counts[p] = n - 1
	case n == 1:
		delete(g.counts, p)
	}
}

// Full reports whether addr's group holds the limit, so that Acquire
// would refuse it now.
func (g *PerGroup) Full(addr netip.Addr) bool {
	limit := g.limit.Load()
	return limit > 0 && int64(g.Count(addr)) >= limit
}

// Count returns what addr's group holds.
func (g *PerGroup) Count(addr netip.Addr) int {
	p, ok := Group(addr)
	if !ok {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.counts[p]
}

// Probe returns once it has taken the lock that Acquire, Release and
// Count take, and released it, which shows that nothing holds it.
func (g *PerGroup) Probe() {
	g.mu.Lock()
	defer g.mu.Unlock()
}
