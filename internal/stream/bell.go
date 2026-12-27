// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package stream

import (
	"sync"
	"sync/atomic"
	"time"
)

// bell wakes every goroutine that waits for new data, at most once per
// interval, so that a flow of small chunks does not wake each of them
// for every chunk.
type bell struct {
	interval time.Duration
	// rung is closed and replaced to wake those who wait. mu guards the
	// replacement and the pending timer; those who wait only load rung.
	rung    atomic.Pointer[chan struct{}]
	mu      sync.Mutex
	last    time.Time
	timer   *time.Timer
	pending bool
	count   atomic.Uint64 // How often it rang, for tests.
}

func newBell(interval time.Duration) *bell {
	b := &bell{interval: interval}
	ch := make(chan struct{})
	b.rung.Store(&ch)
	return b
}

// wait returns a channel that is closed when the bell next rings.
func (b *bell) wait() <-chan struct{} { return *b.rung.Load() }

// ring wakes those who wait, at once when now is set or the last time was
// an interval ago, and otherwise when the interval is over.
func (b *bell) ring(now bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !now && b.interval > 0 {
		if wait := b.interval - time.Since(b.last); wait > 0 {
			if !b.pending {
				b.pending = true
				if b.timer == nil {
					b.timer = time.AfterFunc(wait, b.ringPending)
				} else {
					b.timer.Reset(wait)
				}
			}
			return
		}
	}
	b.ringLocked()
}

// ringPending runs on the timer.
func (b *bell) ringPending() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pending {
		b.ringLocked()
	}
}

func (b *bell) ringLocked() {
	b.pending = false
	b.last = time.Now()
	ch := make(chan struct{})
	old := b.rung.Swap(&ch)
	close(*old)
	b.count.Add(1)
}
