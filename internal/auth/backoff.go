// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package auth

import (
	"encoding/binary"
	"hash/fnv"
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
	// wideFreeFailures is how many failed checks an IPv6 /48 may make,
	// across all its /64 groups, before the whole /48 is backed off, so
	// that an attacker holding many /64s cannot get 3 free checks from
	// each without end.
	wideFreeFailures = 30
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

// groupKey identifies an address group compactly: the IPv4 address,
// the first 64 bits of the IPv6 address, or, for the wider tier, its
// first 48 bits.
type groupKey struct {
	bits uint64
	v6   bool
	wide bool
}

// failures is what the backoff table records for one address group.
// Times are offsets from the table's creation on the monotonic clock,
// which keeps an entry small and unaffected by changes to the wall
// clock.
type failures struct {
	count int32
	// target identifies the credentials the failures were against, as
	// targetHash gives it, and mixed is set once failures were against
	// more than one.
	target uint64
	mixed  bool
	// last is the time of the last failure, until the end of the current
	// delay.
	last, until time.Duration
}

// backoff tracks failed password checks per address group: the address
// itself for IPv4, its /64 for IPv6, and for IPv6 also its /48, which
// may fail wideFreeFailures times. After freeFailures failures a group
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

// tier is an address group and how many failures it may make before it
// is backed off.
type tier struct {
	prefix netip.Prefix
	key    groupKey
	free   int32
}

// tiers returns the groups addr counts in: its own group and, for IPv6,
// its /48. It returns none for the zero Addr, which is never backed off.
func tiers(addr netip.Addr) []tier {
	p, k, ok := group(addr)
	if !ok {
		return nil
	}
	t := []tier{{prefix: p, key: k, free: freeFailures}}
	if k.v6 {
		wide, err := addr.Unmap().Prefix(48)
		if err == nil {
			t = append(t, tier{prefix: wide, key: groupKey{bits: k.bits &^ 0xFFFF, v6: true, wide: true}, free: wideFreeFailures})
		}
	}
	return t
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

// sameGroup reports whether a and b are known addresses of one group:
// the same IPv4 address or the same IPv6 /64.
func sameGroup(a, b netip.Addr) bool {
	_, ka, oka := group(a)
	_, kb, okb := group(b)
	return oka && okb && ka == kb
}

// blocked returns how long addr is still backed off at now, through its
// own group or its wider one, or 0 if it is not.
func (b *backoff) blocked(addr netip.Addr, now time.Time) time.Duration {
	at := now.Sub(b.start)
	b.mu.Lock()
	defer b.mu.Unlock()
	var left time.Duration
	for _, t := range tiers(addr) {
		f, ok := b.groups[t.key]
		if !ok {
			continue
		}
		if at-f.last >= backoffQuiet {
			delete(b.groups, t.key)
			continue
		}
		if at < f.until {
			left = max(left, f.until-at)
		}
	}
	return left
}

// fail records a failed check from addr at now, in each group it counts
// in. It returns the group whose delay starts now, with the number of
// failures it counted and that delay, or addr's own group with a delay
// of 0 while every group still has free failures.
func (b *backoff) fail(addr netip.Addr, target string, now time.Time) (netip.Prefix, int, time.Duration) {
	ts := tiers(addr)
	if len(ts) == 0 {
		return netip.Prefix{}, 0, 0
	}
	at := now.Sub(b.start)
	b.mu.Lock()
	defer b.mu.Unlock()
	g, count, delay := ts[0].prefix, 0, time.Duration(0)
	for i, t := range ts {
		n, d := b.failOne(t, targetHash(target), at)
		if i == 0 || d > delay {
			g, count, delay = t.prefix, n, d
		}
	}
	return g, count, delay
}

// failOne records a failure of t's group against target at at, and
// returns the number of failures counted and the delay that starts.
// b.mu is held.
func (b *backoff) failOne(t tier, target uint64, at time.Duration) (int, time.Duration) {
	f, ok := b.groups[t.key]
	if !ok && len(b.groups) >= backoffSize {
		b.evict()
	}
	if ok && at-f.last >= backoffQuiet {
		f = failures{}
	}
	switch {
	case f.count == 0:
		f.target = target
	case f.target != target:
		f.mixed = true
	}
	if f.count < 1<<30 {
		f.count++
	}
	f.last = at
	var delay time.Duration
	if f.count >= t.free {
		delay = backoffCap
		if shift := f.count - t.free; shift < 20 {
			delay = min(backoffBase<<shift, backoffCap)
		}
		f.until = at + delay
	}
	b.groups[t.key] = f
	return int(f.count), delay
}

// succeed forgets the failures of addr's own group after a successful
// check of target, when they were all against target: someone who
// mistyped a password and then gave it is not held back by the
// mistakes. Failures against other credentials stay until the group
// is quiet for backoffQuiet, or a valid credential of one's own, such
// as a listener account, would let one guess another's password
// without end. The wider group keeps its failures, which other
// addresses may have made.
func (b *backoff) succeed(addr netip.Addr, target string) {
	_, k, ok := group(addr)
	if !ok {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if f, ok := b.groups[k]; ok && !f.mixed && f.target == targetHash(target) {
		delete(b.groups, k)
	}
}

// targetHash returns a short identifier of target, the credentials a
// check was against, for the backoff table. A collision only lets a
// success clear failures it should not have.
func targetHash(target string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(target)) // A hash never fails to write.
	return h.Sum64()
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
