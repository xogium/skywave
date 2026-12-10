// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package pump

import (
	"context"
	"sync"
	"time"
)

// DeadlineGuard sets read deadlines on a connection until its context
// ends; from then on every deadline it sets is in the past, so a pending
// or later read fails at once and a per-read deadline cannot undo the
// stop. mu orders the two writers; it guards no network I/O.
type DeadlineGuard struct {
	mu       sync.Mutex
	stopped  bool
	setRaw   func(time.Time) error
	cancelFn func() bool
}

// NewDeadlineGuard returns a guard that sets deadlines through set
// until ctx ends. Stop releases it.
func NewDeadlineGuard(ctx context.Context, set func(time.Time) error) *DeadlineGuard {
	g := &DeadlineGuard{setRaw: set}
	g.cancelFn = context.AfterFunc(ctx, func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.stopped = true
		_ = g.setRaw(time.Now()) // Best effort: the connection may already be closed.
	})
	return g
}

// Set sets the read deadline to t, or to now once the context has ended.
func (g *DeadlineGuard) Set(t time.Time) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.stopped {
		t = time.Now()
	}
	return g.setRaw(t)
}

// Stop releases the guard's context hook.
func (g *DeadlineGuard) Stop() { g.cancelFn() }
