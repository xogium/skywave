// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package httpstream

import (
	"net/netip"
	"sync"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/netx"
)

// maxHooksPerNetwork is the most webhook requests one IPv6 /48 may have
// under way at once, across its /64 groups: a home or a small network
// often holds a /56 or a /48, so its /64s alone would let it hold every
// one of auth.MaxHookRequests.
const maxHooksPerNetwork = auth.MaxHookRequests / 4

// network returns the address that stands for addr's IPv6 /48 in a
// netx.PerGroup, whose groups are /64s, or the zero Addr, which is never
// counted, for IPv4.
func network(addr netip.Addr) netip.Addr {
	addr = addr.Unmap()
	if !addr.Is6() {
		return netip.Addr{}
	}
	p, err := addr.Prefix(48)
	if err != nil {
		return netip.Addr{}
	}
	return p.Addr()
}

// refusalMemory is how long a mount's webhook refusing a listener that
// gave no credentials is believed for the listener's address group,
// without asking it again.
const refusalMemory = 10 * time.Second

// maxRefusals is the most refusals refusals remembers; past it, it
// forgets them all, which only means asking the webhook again.
const maxRefusals = 4096

// refusalKey is an address group and a mount.
type refusalKey struct {
	group netip.Prefix
	mount string
}

// refusals remembers, for refusalMemory, the address groups whose
// listeners without credentials a mount's webhook refused, so that
// requests without credentials, which no backoff counts, cannot keep
// the webhook's requests busy without end.
type refusals struct {
	mu    sync.Mutex
	until map[refusalKey]time.Time
}

// refused reports whether the webhook of mount refused a listener
// without credentials from addr's group less than refusalMemory ago.
func (r *refusals) refused(addr netip.Addr, mount string, now time.Time) bool {
	g, ok := netx.Group(addr)
	if !ok {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	until, ok := r.until[refusalKey{g, mount}]
	if ok && !now.Before(until) {
		delete(r.until, refusalKey{g, mount})
		return false
	}
	return ok
}

// remember records that the webhook of mount refused a listener without
// credentials from addr's group at now.
func (r *refusals) remember(addr netip.Addr, mount string, now time.Time) {
	g, ok := netx.Group(addr)
	if !ok {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.until == nil || len(r.until) >= maxRefusals {
		r.until = make(map[refusalKey]time.Time)
	}
	r.until[refusalKey{g, mount}] = now.Add(refusalMemory)
}
