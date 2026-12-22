// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package httpstream

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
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
// gave no credentials is believed for the same request from the
// listener's address group, without asking it again.
const refusalMemory = 10 * time.Second

// maxRefusedRequests is the most different requests one address group
// may have refused by a mount's webhook within refusalMemory; past it,
// its further requests are refused without asking the webhook, so that
// changing the link each time does not make it ask without end.
const maxRefusedRequests = 32

// maxRefusals is the most address groups and mounts refusals remembers;
// past it, it forgets them all, which only means asking the webhook
// again.
const maxRefusals = 4096

// refusalKey is an address group and a mount.
type refusalKey struct {
	group netip.Prefix
	mount string
}

// refusal is one request a webhook refused, believed until a time.
type refusal struct {
	request [sha256.Size]byte
	until   time.Time
}

// refusals remembers, for refusalMemory, the requests without
// credentials that a mount's webhook refused, so that they, which no
// backoff counts, cannot keep the webhook's requests busy without end.
// It keeps them by address group, mount and requestSum, since people
// behind one address may hold different links to the mount.
type refusals struct {
	mu    sync.Mutex
	known map[refusalKey][]refusal
}

// requestSum identifies what a webhook may judge a request without
// credentials by, besides its address: the host, the path with its query
// string, which may hold a token, and the User-Agent.
func requestSum(r *http.Request) [sha256.Size]byte {
	h := sha256.New()
	for _, s := range []string{r.Host, r.URL.RequestURI(), r.UserAgent()} {
		_, _ = fmt.Fprintf(h, "%d:%s", len(s), s) // Writing to a hash never fails.
	}
	return [sha256.Size]byte(h.Sum(nil))
}

// refused reports whether the webhook of mount refused request from
// addr's group less than refusalMemory ago, or maxRefusedRequests others.
func (r *refusals) refused(addr netip.Addr, mount string, request [sha256.Size]byte, now time.Time) bool {
	g, ok := netx.Group(addr)
	if !ok {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	known := r.current(refusalKey{g, mount}, now)
	return len(known) >= maxRefusedRequests ||
		slices.ContainsFunc(known, func(k refusal) bool { return k.request == request })
}

// remember records that the webhook of mount refused request, which gave
// no credentials, from addr's group at now.
func (r *refusals) remember(addr netip.Addr, mount string, request [sha256.Size]byte, now time.Time) {
	g, ok := netx.Group(addr)
	if !ok {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	key := refusalKey{g, mount}
	known := r.current(key, now)
	if len(known) >= maxRefusedRequests {
		return // Requests asked about at the same time; the group is refused already.
	}
	if r.known == nil || (len(known) == 0 && len(r.known) >= maxRefusals) {
		r.known = make(map[refusalKey][]refusal)
	}
	r.known[key] = append(known, refusal{request, now.Add(refusalMemory)})
}

// current returns what is still believed of key at now and forgets the
// rest. r.mu is held.
func (r *refusals) current(key refusalKey, now time.Time) []refusal {
	known, ok := r.known[key]
	if !ok {
		return nil
	}
	known = slices.DeleteFunc(known, func(k refusal) bool { return !now.Before(k.until) })
	if len(known) == 0 {
		delete(r.known, key)
		return nil
	}
	r.known[key] = known
	return known
}
