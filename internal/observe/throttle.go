// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package observe

import (
	"context"
	"log/slog"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"
)

// Limits of throttled log lines.
const (
	// ThrottleLines is the most lines of one throttled message ID
	// written for one address group per ThrottleWindow.
	ThrottleLines = 5
	// ThrottleWindow is the time over which ThrottleLines are counted.
	ThrottleWindow = time.Minute
	// maxThrottleKeys is the most message ID and address group pairs
	// remembered; beyond it, new addresses share one count per ID.
	maxThrottleKeys = 4096
	// SuppressedKey is the attribute that gives how many lines of the
	// same ID and address group were left out before this one.
	SuppressedKey = "suppressed"
)

// throttledIDs are the message IDs of lines that anyone can cause once
// per connection or request, and that are therefore throttled. A test
// of cmd/skywave requires every other ID to be listed there with the
// reason that nobody can cause its line at will.
var throttledIDs = map[string]bool{
	"SW-PROXY-REFUSED":             true,
	"SW-PROXY-HEADER-INVALID":      true,
	"SW-METRICS-REFUSED":           true,
	"SW-METRICS-PROXY-REFUSED":     true,
	"SW-ADMIN-AUTH-FAILED":         true,
	"SW-ADMIN-DISABLED":            true,
	"SW-HTTP-SERVER":               true,
	"SW-SOURCE-AUTH-FAILED":        true,
	"SW-METADATA-AUTH-FAILED":      true,
	"SW-METADATA-REFUSED":          true,
	"SW-CROSS-SITE-REFUSED":        true,
	"SW-LISTENER-LIMIT":            true,
	"SW-LISTENER-ADDRESS-REFUSED":  true,
	"SW-LISTENER-URL-REFUSED":      true,
	"SW-LISTENER-AUTH-FAILED":      true,
	"SW-LISTENER-WEBHOOK-FAILED":   true,
	"SW-LISTENER-WEBHOOK-REFUSED":  true,
	"SW-HLS-SESSION-STARTED":       true,
	"SW-SHOUTCAST-LOGIN-INVALID":   true,
	"SW-SHOUTCAST-STREAM-UNKNOWN":  true,
	"SW-SHOUTCAST-HEADERS-INVALID": true,
	"SW-SRT-STREAMID-INVALID":      true,
	"SW-SRT-MOUNT-REFUSED":         true,
	"SW-SRT-UNENCRYPTED":           true,
}

// Throttled reports whether lines with the message ID id are throttled.
func Throttled(id string) bool { return throttledIDs[id] }

// throttleKey is a message ID and an address group; the zero Prefix
// is the group shared by addresses beyond maxThrottleKeys.
type throttleKey struct {
	id    string
	group netip.Prefix
}

// throttleCount is what was written and left out for one key in its
// current window.
type throttleCount struct {
	start      time.Time
	written    int
	suppressed int
}

// suppressedLines counts the lines every throttle has left out since
// the process started, for /metrics.
var suppressedLines atomic.Uint64

// throttle counts throttled lines by message ID and address group.
type throttle struct {
	mu     sync.Mutex
	counts map[throttleKey]*throttleCount
	now    func() time.Time
	// pruned is when prune last looked at every key.
	pruned time.Time
}

// allow reports whether a line with message ID id about addr may be
// written, and how many such lines were left out before it.
func (t *throttle) allow(id string, addr netip.Addr) (bool, int) {
	group := netip.Prefix{}
	if addr.IsValid() {
		addr = addr.Unmap()
		bits := 64
		if addr.Is4() {
			bits = 32
		}
		if p, err := addr.Prefix(bits); err == nil {
			group = p
		}
	}
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	k := throttleKey{id, group}
	c := t.counts[k]
	if c == nil {
		if len(t.counts) >= maxThrottleKeys {
			t.prune(now)
		}
		if len(t.counts) >= maxThrottleKeys {
			k.group = netip.Prefix{}
			c = t.counts[k]
		}
		if c == nil {
			c = &throttleCount{start: now}
			t.counts[k] = c
		}
	}
	if now.Sub(c.start) >= ThrottleWindow {
		c.start, c.written = now, 0
	}
	if c.written >= ThrottleLines {
		c.suppressed++
		suppressedLines.Add(1)
		return false, 0
	}
	c.written++
	n := c.suppressed
	c.suppressed = 0
	return true, n
}

// prune forgets the keys whose window has ended, at most once a second,
// since it looks at every key. The number of lines that were left out
// for a forgotten address is added to its ID's shared count, whose next
// line gives it. t.mu is held.
func (t *throttle) prune(now time.Time) {
	if now.Sub(t.pruned) < time.Second {
		return
	}
	t.pruned = now
	for k, c := range t.counts {
		if k.group == (netip.Prefix{}) || now.Sub(c.start) < ThrottleWindow {
			continue
		}
		delete(t.counts, k)
		if c.suppressed == 0 {
			continue
		}
		shared := t.counts[throttleKey{id: k.id}]
		if shared == nil {
			shared = &throttleCount{start: now}
			t.counts[throttleKey{id: k.id}] = shared
		}
		shared.suppressed += c.suppressed
	}
}

// NewThrottleHandler returns a handler that passes lines on to next,
// except that it writes at most ThrottleLines lines of each throttled
// message ID per ThrottleWindow for each address group, an IPv4 address
// or an IPv6 /64, taken from the line's remote attribute. The next line
// written after some were left out carries their number in a suppressed
// attribute. Lines without a remote attribute are throttled together.
func NewThrottleHandler(next slog.Handler) slog.Handler {
	return &throttleHandler{next: next, t: &throttle{counts: make(map[throttleKey]*throttleCount), now: time.Now}}
}

// throttleHandler is the handler NewThrottleHandler returns, with the
// message ID and remote address that WithAttrs gave it, if any.
type throttleHandler struct {
	next   slog.Handler
	t      *throttle
	id     string
	remote string
	// grouped is set once WithGroup was called, after which attributes
	// are no longer the line's own id and remote.
	grouped bool
}

// Enabled reports whether next writes lines at level l.
func (h *throttleHandler) Enabled(ctx context.Context, l slog.Level) bool {
	return h.next.Enabled(ctx, l)
}

// Handle writes r through next unless it is a throttled line over its
// limit.
func (h *throttleHandler) Handle(ctx context.Context, r slog.Record) error {
	id, remote := h.id, h.remote
	if !h.grouped {
		r.Attrs(func(a slog.Attr) bool {
			switch a.Key {
			case IDKey:
				id = a.Value.String()
			case "remote":
				remote = a.Value.String()
			}
			return true
		})
	}
	if !throttledIDs[id] {
		return h.next.Handle(ctx, r)
	}
	ok, suppressed := h.t.allow(id, remoteAddr(remote))
	if !ok {
		return nil
	}
	if suppressed > 0 {
		r = r.Clone()
		r.AddAttrs(slog.Int(SuppressedKey, suppressed))
	}
	return h.next.Handle(ctx, r)
}

// remoteAddr returns the address in a remote attribute, written as an
// address and port or as an address alone, or the zero Addr.
func remoteAddr(s string) netip.Addr {
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr()
	}
	if a, err := netip.ParseAddr(s); err == nil {
		return a
	}
	return netip.Addr{}
}

// WithAttrs returns a handler that adds attrs to every line, noting a
// message ID or remote address among them.
func (h *throttleHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	c := *h
	c.next = h.next.WithAttrs(attrs)
	if !h.grouped {
		for _, a := range attrs {
			switch a.Key {
			case IDKey:
				c.id = a.Value.String()
			case "remote":
				c.remote = a.Value.String()
			}
		}
	}
	return &c
}

// WithGroup returns a handler that puts later attributes in group name.
func (h *throttleHandler) WithGroup(name string) slog.Handler {
	c := *h
	c.next = h.next.WithGroup(name)
	c.grouped = true
	return &c
}
