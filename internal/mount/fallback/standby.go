// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package fallback decides what a mount plays while it has no live
// source. For the mount's reconnect grace time, it holds the mount's
// listeners on the stream they were playing, so that a source that comes
// back can continue it; after that, the stream ends.
package fallback

import (
	"context"
	"sync"
	"time"

	"github.com/xogium/skywave/internal/stream"
)

// Options describe what a Standby does.
type Options struct {
	// Output is the mount's output.
	Output *stream.Output
	// Hold is the content type of the stream the mount's listeners are
	// playing, which the Standby holds for Grace, or empty when there
	// is nothing to hold.
	Hold string
	// Grace is how long the Standby holds the stream.
	Grace time.Duration
	// Expired, when set, is called with the Standby once Grace has
	// passed without the Standby being stopped, before the held stream
	// ends. It is called without any lock held.
	Expired func(*Standby)
}

// Standby runs while a mount has no live source. It does its work on a
// goroutine of its own, which ends once it is stopped, its context ends
// or the grace time has passed.
type Standby struct {
	stop context.CancelFunc
}

// Start starts a Standby, which runs on a goroutine added to wg until ctx
// ends or Stop is called. If Options.Hold is set, the Standby has
// already taken over the mount's stream when Start returns: until a new
// source's Feed replaces it, nothing else is written, and listeners
// wait. Start may be called with the mount's lock held.
func Start(ctx context.Context, wg *sync.WaitGroup, opt Options) *Standby {
	ctx, cancel := context.WithCancel(ctx)
	s := &Standby{stop: cancel}
	var hold *stream.Feed
	if opt.Hold != "" {
		hold = opt.Output.Start(opt.Hold)
	}
	wg.Go(func() {
		defer cancel()
		timer := time.NewTimer(opt.Grace)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			// A source came back, whose Feed replaced hold, or Skywave
			// is shutting down.
		case <-timer.C:
			if opt.Expired != nil {
				opt.Expired(s)
			}
		}
		if hold != nil {
			// Ends the stream, unless a source's Feed replaced hold.
			hold.Close(nil)
		}
	})
	return s
}

// Stop stops the Standby. A source that attaches to the mount calls it
// after its Feed has replaced the Standby's. It does not wait for the
// Standby's goroutine to end.
func (s *Standby) Stop() { s.stop() }
