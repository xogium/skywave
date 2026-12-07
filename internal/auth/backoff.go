// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package auth

import (
	"encoding/binary"
	"net/netip"
	"sync"
	"time"
)

// Limits of the per-address backoff after failed password checks. They
// are fixed rather than configurable: they suit any station, and the
// table size is what bounds the memory an attacker can make Skywave use.
const (
	// freeFailures is how many failed checks an address group may make
	// before it is backed off.
	freeFailures = 3
	// backoffBase is the first delay; each further failure doubles it.
	backoffBase = 2 * time.Second
	// backoffCap is the longest delay.
	backoffCap = 5 * time.Minute
	// backoffQuiet is how long after its last failure a group's count
	// starts again from zero.
	backoffQuiet = 15 * time.Minute
	// backoffSize is the most address groups the table holds.
	backoffSize = 4096
)

// groupKey identifies an address group compactly: the IPv4 address, or
// the first 64 bits of the IPv6 address.
type groupKey struct {
	bits uint64
	v6   bool
}

// failures is what the backoff table records for one address group.
// Times are offsets from the table's creation on the monotonic clock,
// which keeps an entry small and unaffected by changes to the wall
// clock.
type failures struct {
	count int32
	// last is the time of the last failure, until the end of the current
	// delay.
	last, until time.Duration
}

// backoff tracks failed password checks per address group: the address
// itself for IPv4, its /64 for IPv6. After freeFailures failures a group
// is refused without checking passwords until a delay has passed since
// its last failure. The delay doubles with each further failure up to
// backoffCap. The mutex is only held for map operations.
type backoff struct {
	mu     sync.Mutex
	start  time.Time
	groups map[groupKey]failures
}

func newBackoff(now time.Time) *backoff {
	return &backoff{start: now, groups: make(map[groupKey]failures)}
}

// group returns the address group of addr and its key, and false for
// the zero Addr, which is never backed off.
func group(addr netip.Addr) (netip.Prefix, groupKey, bool) {
	if !addr.IsValid() {
		return netip.Prefix{}, groupKey{}, false
	}
	addr = addr.Unmap()
	if addr.Is4() {
		a := addr.As4()
		return netip.PrefixFrom(addr, 32), groupKey{bits: uint64(binary.BigEndian.Uint32(a[:]))}, true
	}
	p, err := addr.Prefix(64)
	if err != nil {
		return netip.Prefix{}, groupKey{}, false
	}
	a := addr.As16()
	return p, groupKey{bits: binary.BigEndian.Uint64(a[:8]), v6: true}, true
}

// blocked returns how long addr's group is still backed off at now, or 0
// if it is not.
func (b *backoff) blocked(addr netip.Addr, now time.Time) time.Duration {
	_, k, ok := group(addr)
	if !ok {
		return 0
	}
	at := now.Sub(b.start)
	b.mu.Lock()
	defer b.mu.Unlock()
	f, ok := b.groups[k]
	if !ok {
		return 0
	}
	if at-f.last >= backoffQuiet {
		delete(b.groups, k)
		return 0
	}
	if at < f.until {
		return f.until - at
	}
	return 0
}

// fail records a failed check from addr at now. It returns the group,
// the number of failures counted, and the delay that starts now, which
// is 0 while the group still has free failures.
func (b *backoff) fail(addr netip.Addr, now time.Time) (netip.Prefix, int, time.Duration) {
	g, k, ok := group(addr)
	if !ok {
		return g, 0, 0
	}
	at := now.Sub(b.start)
	b.mu.Lock()
	defer b.mu.Unlock()
	f, ok := b.groups[k]
	if !ok && len(b.groups) >= backoffSize {
		b.evict()
	}
	if ok && at-f.last >= backoffQuiet {
		f = failures{}
	}
	if f.count < 1<<30 {
		f.count++
	}
	f.last = at
	var delay time.Duration
	if f.count >= freeFailures {
		delay = backoffCap
		if shift := f.count - freeFailures; shift < 20 {
			delay = min(backoffBase<<shift, backoffCap)
		}
		f.until = at + delay
	}
	b.groups[k] = f
	return g, int(f.count), delay
}

// succeed forgets addr's group after a successful check.
func (b *backoff) succeed(addr netip.Addr) {
	_, k, ok := group(addr)
	if !ok {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.groups, k)
}

// evict removes the group whose last failure is the oldest. The caller
// holds b.mu. The scan is linear, but it only runs when a new group
// fails while the table is full.
func (b *backoff) evict() {
	var oldest groupKey
	var at time.Duration
	first := true
	for k, f := range b.groups {
		if first || f.last < at {
			oldest, at, first = k, f.last, false
		}
	}
	delete(b.groups, oldest)
}

// size returns the number of groups in the table.
func (b *backoff) size() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.groups)
}
