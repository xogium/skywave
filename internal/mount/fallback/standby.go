// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package fallback decides what a mount plays while it has no live
// source. For the mount's reconnect grace time, it holds the mount's
// listeners on the stream they were playing, so that a source that comes
// back can continue it. After that, it plays the stream of the mount's
// fallback mount, or ends the stream when there is none.
package fallback

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/stream"
)

// Options describe what a Standby does.
type Options struct {
	// Output is the mount's output.
	Output *stream.Output
	// Hold is the content type of the stream the mount's listeners are
	// playing, which the Standby holds for Grace before playing the
	// fallback, or empty when there is nothing to hold.
	Hold string
	// Grace is how long the Standby holds the stream.
	Grace time.Duration
	// Fallback is the path of the mount whose stream the mount plays
	// once Grace has passed, or empty for none.
	Fallback string
	// Find returns the Output of the mount at a path, or nil when there
	// is no such mount, and a channel that is closed when that may
	// change. It is called without any lock held.
	Find func(path string) (*stream.Output, <-chan struct{})
	// Accept returns the fields in which a stream with key cannot
	// continue the stream the mount played last, or nil when it may
	// play on the mount. It is called without any lock held.
	Accept func(key string) []codec.Mismatch
	// StartFeed, when set, starts a Feed on Output for a stream of
	// contentType, as stream.Output.Start does, but only while s is
	// still the mount's Standby, and returns nil otherwise. It must
	// decide under the lock the mount holds when a source replaces the
	// Standby, so that a stopped Standby never replaces the source's
	// Feed. It is called without any lock held.
	StartFeed func(s *Standby, contentType string) *stream.Feed
	// Expired, when set, is called with the Standby once Grace has
	// passed without the Standby being stopped, when there is no
	// Fallback, before the held stream ends. It is called without any
	// lock held.
	Expired func(*Standby)
	// Log receives what the Standby reports about the mount.
	Log *slog.Logger
	// Events, when set, is told when the mount's listeners start and
	// stop receiving the fallback's stream, as an event for Mount, the
	// mount's path.
	Events observe.Emitter
	Mount  string
}

// Standby runs while a mount has no live source. It does its work on a
// goroutine of its own, which ends once it is stopped or its context
// ends, or, for a mount without a fallback, once the grace time has
// passed.
type Standby struct {
	stop context.CancelFunc
	// mu guards playing, which is set while the mount's listeners
	// receive the fallback. The player sets it in the same critical
	// section that emits fallback_started, so that whoever takes it
	// emits fallback_ended after fallback_started, never before.
	mu      sync.Mutex
	playing bool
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
	if opt.Events == nil {
		opt.Events = observe.NoEvents{}
	}
	if opt.Log == nil {
		opt.Log = slog.New(slog.DiscardHandler)
	}
	if opt.StartFeed == nil {
		opt.StartFeed = func(_ *Standby, contentType string) *stream.Feed { return opt.Output.Start(contentType) }
	}
	wg.Go(func() {
		defer cancel()
		s.run(ctx, hold, opt)
	})
	return s
}

// Stop stops the Standby. A source that attaches to the mount calls it
// after its Feed has replaced the Standby's. It does not wait for the
// Standby's goroutine to end.
func (s *Standby) Stop() { s.stop() }

// Playing reports whether the mount's listeners are receiving the
// fallback's stream.
func (s *Standby) Playing() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.playing
}

// Take reports whether the mount's listeners were receiving the
// fallback's stream and marks them as no longer receiving it, so that
// only one caller emits fallback_ended for it. A source that attaches to
// the mount calls it before emitting that event.
func (s *Standby) Take() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	was := s.playing
	s.playing = false
	return was
}

// begin marks the mount's listeners as receiving the fallback's stream
// and calls started, which logs and emits fallback_started, if they were
// not already. started must not block: it runs with s.mu held.
func (s *Standby) begin(started func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.playing {
		started()
		s.playing = true
	}
}

func (s *Standby) run(ctx context.Context, hold *stream.Feed, opt Options) {
	if hold != nil || opt.Fallback == "" {
		timer := time.NewTimer(opt.Grace)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			// A source came back, whose Feed replaced hold, or Skywave
			// is shutting down.
			if hold != nil {
				hold.Close(nil)
			}
			return
		case <-timer.C:
		}
	}
	if opt.Fallback == "" {
		if opt.Expired != nil {
			opt.Expired(s)
		}
		if hold != nil {
			// Ends the stream, unless a source's Feed replaced hold.
			hold.Close(nil)
		}
		return
	}
	p := &player{opt: opt, standby: s, feed: hold}
	p.run(ctx)
}
