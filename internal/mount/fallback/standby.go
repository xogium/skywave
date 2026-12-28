// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package fallback decides what a mount plays while it has no live
// source. For the mount's reconnect grace time, it holds the mount's
// listeners on the stream they were playing, so that a source that comes
// back can continue it. After that, it plays the stream of the mount's
// fallback mount, or its fallback file, or ends the stream when there is
// neither.
package fallback

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/xogium/skywave/internal/audiofile"
	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/stream"
)

// Options describe what a Standby does.
type Options struct {
	// Output is the mount's output.
	Output *stream.Output
	// Hold is the content type of the stream the mount's listeners are
	// playing, which the Standby holds for Grace for a source to come
	// back, or empty when there is nothing to hold.
	Hold string
	// Grace is how long the Standby holds the stream. With a Fallback,
	// the listeners receive the fallback's stream during that time when
	// it has one they can, and wait otherwise; fallback_started is
	// announced only once Grace has passed.
	Grace time.Duration
	// Fallback is the path of the mount whose stream the mount plays
	// while it has no source, or empty for none.
	Fallback string
	// File is the audio file the mount plays in a loop while it has no
	// source and Fallback has no stream it can play, or nil for none.
	// Title is the title its listeners see meanwhile, or empty for the
	// one the file gives.
	File  *audiofile.File
	Title string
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
	// Fallback and no File it can play, before the held stream ends. It is called without any
	// lock held.
	Expired func(*Standby)
	// Log receives what the Standby reports about the mount.
	Log *slog.Logger
	// Events, when set, is told when the mount's listeners start and
	// stop receiving the fallback's stream or File, as an event for Mount, the
	// mount's path.
	Events observe.Emitter
	Mount  string
}

// Played names what a mount plays while it has no source: at most one of
// the path of its fallback mount and the name of its fallback file.
type Played struct {
	Mount, File string
}

// Field returns the field that names w in log lines and events.
func (w Played) Field() observe.Field {
	if w.File != "" {
		return observe.Field{Name: "fallback_file", Value: w.File}
	}
	return observe.Field{Name: "fallback", Value: w.Mount}
}

// Standby runs while a mount has no live source. It does its work on a
// goroutine of its own, which ends once it is stopped or its context
// ends, or, for a mount without a fallback, once the grace time has
// passed.
type Standby struct {
	stop context.CancelFunc
	// mu guards the state below. playing is what the mount's listeners
	// receive, if anything, and announced is set once fallback_started
	// has been emitted for it, in the same critical section, so that
	// whoever clears announced emits fallback_ended after
	// fallback_started, never before. taken is set once a source has
	// replaced the Standby, after which neither is set again.
	mu        sync.Mutex
	playing   Played
	announced bool
	taken     bool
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

// Playing returns what the mount's listeners are receiving, and false
// when that is nothing.
func (s *Standby) Playing() (Played, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.playing, s.playing != Played{}
}

// Announced reports whether fallback_started was emitted for what the
// mount's listeners are receiving.
func (s *Standby) Announced() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.announced
}

// Take is called by a source or a reload that replaces the Standby. It returns what
// the mount's listeners were receiving, if anything, and whether
// fallback_started was emitted for it, in which case the caller emits
// fallback_ended; nothing marks the Standby as playing afterwards.
func (s *Standby) Take() (playing Played, announced bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	playing, announced = s.playing, s.announced
	s.playing, s.announced, s.taken = Played{}, false, true
	return playing, announced
}

// setPlaying marks the mount's listeners as receiving w, unless a source
// has taken the Standby. When they were receiving something else that
// fallback_started was emitted for, it calls ended, which emits
// fallback_ended for it. ended must not block: it runs with s.mu held.
func (s *Standby) setPlaying(w Played, ended func(Played)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.taken {
		return
	}
	if s.announced && s.playing != w {
		ended(s.playing)
		s.announced = false
	}
	s.playing = w
}

// announce calls started, which emits fallback_started, if the mount's
// listeners receive something and it has not been called for it yet, and
// reports whether it did. started must not block: it runs with s.mu held.
func (s *Standby) announce(started func(Played)) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.playing != (Played{}) && !s.announced {
		started(s.playing)
		s.announced = true
		return true
	}
	return false
}

// stopPlaying marks the mount's listeners as no longer receiving
// anything. It returns what they were receiving and whether
// fallback_started was emitted for it, in which case the caller emits
// fallback_ended.
func (s *Standby) stopPlaying() (playing Played, announced bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	playing, announced = s.playing, s.announced
	s.playing, s.announced = Played{}, false
	return playing, announced
}

func (s *Standby) run(ctx context.Context, hold *stream.Feed, opt Options) {
	if f := opt.File; f != nil {
		if d := opt.Accept(f.Key); len(d) > 0 {
			opt.Log.Warn("The mount's fallback_file cannot continue the stream the mount's source played last, so the mount does not play it.",
				observe.ID("SW-FALLBACK-REFUSED"), "fallback_file", f.Name, "fallback_content_type", f.ContentType, "differences", codec.Describe(d))
			opt.File = nil
		}
	}
	if opt.Fallback != "" || opt.File != nil {
		// The fallback plays at once, so that listeners hear no gap; a
		// source that comes back within Grace takes over between two
		// frames, as from any fallback.
		p := &player{opt: opt, standby: s, feed: hold}
		if hold != nil {
			timer := time.NewTimer(opt.Grace)
			defer timer.Stop()
			p.grace = timer.C
		}
		p.run(ctx)
		return
	}
	if hold != nil {
		// Mounts that fall back to this one may have something to play
		// meanwhile.
		hold.Hold()
	}
	timer := time.NewTimer(opt.Grace)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		// A source came back, whose Feed replaced hold, or Skywave is
		// shutting down.
		if hold != nil {
			hold.Close(nil)
		}
		return
	case <-timer.C:
	}
	if opt.Expired != nil {
		opt.Expired(s)
	}
	if hold != nil {
		// Ends the stream, unless a source's Feed replaced hold.
		hold.Close(nil)
	}
}
