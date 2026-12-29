// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package stream

import (
	"slices"
	"sync/atomic"

	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/meta"
)

// Feed is the handle one source writes to an Output through. Only one
// goroutine may write through it; its metadata may be read and set from
// any.
type Feed struct {
	out         *Output
	contentType string
	// metadata is the Feed's current ICY block, nil until a title is set.
	metadata atomic.Pointer[meta.Block]
	// info is what the Feed's source declares about its stream, nil
	// until SetInfo is called.
	info atomic.Pointer[meta.StreamInfo]
	// onReady, when set, is what StartNext was given to call.
	onReady func()

	// The fields below are guarded by out.mu.
	key   string
	setup *Setup
	// meta is the metadata of the data the Feed writes from now on.
	meta *meta.Block
	// pending holds what the Feed wrote before it was published, and
	// pendingBytes its size; ready is set once it holds a chunk a
	// listener may start at.
	pending      []pending
	pendingBytes int
	ready        bool
	closed       bool
	// outcome says what publishing the Feed did to the stream that was
	// running.
	outcome Outcome
	// settled is closed once outcome is final.
	settled chan struct{}
	// mismatches are the fields in which the Feed's key differed from
	// the running stream's, when its outcome is Restarted.
	mismatches []codec.Mismatch
}

// pending is a chunk a Feed wrote before it was published.
type pending struct {
	data  []byte
	join  bool
	setup *Setup
	meta  *meta.Block
	media Media
}

// Outcome says what a Feed's first data did to the stream that was
// running when it was published.
type Outcome int

// Outcomes of publishing a Feed.
const (
	// Unpublished means the Feed has published nothing yet.
	Unpublished Outcome = iota
	// Started means no stream was running: the Feed started one.
	Started
	// Continued means the Feed continued the running stream after a
	// boundary, so its listeners kept playing.
	Continued
	// Restarted means the Feed's stream could not continue the running
	// one, which ended, and the Feed started a new one.
	Restarted
)

// SetKey sets the key that says which streams the Feed's stream can
// continue: a running stream whose key has no codec.Mismatches with it.
// Once the Feed has published, its listeners go on through a change of
// key, as when a source goes on with frames of another sample rate, and
// what follows must be able to continue the stream they receive now.
func (f *Feed) SetKey(key string) {
	o := f.out
	o.mu.Lock()
	defer o.mu.Unlock()
	if key == f.key {
		return
	}
	f.key = key
	if f == o.writer && f == o.active {
		o.setRunKey(codec.Merge(o.run.key, key))
		o.notifyChanged()
	}
}

// StartStream says that what the Feed writes from now on is another
// stream than what it wrote before, of the same content type and with the
// key key, as when a source goes on with another FLAC file, whose
// STREAMINFO a listener in the middle of a stream cannot be sent. When it
// can continue the running stream, listeners go on after a boundary.
// Otherwise the running stream ends, as when a Feed that cannot continue
// it is published, another begins, and StartStream returns the fields in
// which they differ. A larger max_frame_size does not count: it differs
// from file to file, and decoders size nothing by it that a larger frame
// would not fit in. What a Feed that has not published yet wrote before is
// dropped.
func (f *Feed) StartStream(key string) []codec.Mismatch {
	o := f.out
	o.mu.Lock()
	defer o.mu.Unlock()
	f.key = key
	switch {
	case f != o.active && f != o.next || f.closed:
		return nil // Replaced: what it writes is discarded.
	case f != o.writer:
		f.pending, f.pendingBytes, f.ready = nil, 0, false
		return nil
	}
	mismatches := slices.DeleteFunc(codec.Mismatches(o.run.key, key), func(m codec.Mismatch) bool { return m.Field == "max_frame_size" })
	if len(mismatches) == 0 {
		o.setRunKey(codec.Merge(o.run.key, key))
		o.notifyChanged()
		o.run.ring.MarkBoundary()
		if o.tap != nil {
			o.tap.Boundary()
		}
		return nil
	}
	o.run.ring.Close()
	o.newRun(f)
	o.setRunKey(key)
	return mismatches
}

// SetSetup sets the setup data that new listeners starting at data the
// Feed writes from now on receive first.
func (f *Feed) SetSetup(s *Setup) {
	f.out.mu.Lock()
	f.setup = s
	f.out.mu.Unlock()
}

// Write publishes data as a chunk a new listener may start at, as
// Ring.Append does. The Output takes ownership of data. Data from a Feed
// that is no longer the newest is discarded.
func (f *Feed) Write(data []byte) { f.WriteMedia(data, true, Media{}) }

// WriteContinuation publishes data like Write, as a chunk a new listener
// may not start at, as Ring.AppendContinuation does.
func (f *Feed) WriteContinuation(data []byte) { f.WriteMedia(data, false, Media{}) }

// WriteMedia publishes data like Write when join is set, or like
// WriteContinuation when it is not, as a chunk holding m audio, which
// the Output's timeline counts once the chunk is published. It reports
// whether the Feed is still the newest, or the next, so that the data was
// kept.
func (f *Feed) WriteMedia(data []byte, join bool, m Media) bool {
	kept, ready := f.write(data, join, m)
	if ready && f.onReady != nil {
		f.onReady()
	}
	return kept
}

// write does what WriteMedia describes, and reports whether data was kept
// and whether it made f, still the next Feed, ready to be published.
func (f *Feed) write(data []byte, join bool, m Media) (kept, ready bool) {
	o := f.out
	o.mu.Lock()
	defer o.mu.Unlock()
	switch {
	case f != o.active && f != o.next:
		return false, false // Replaced: discarded.
	case len(data) == 0:
	case f == o.writer:
		o.append(f, data, join, m)
		o.setHeld(false)
	default:
		f.pending = append(f.pending, pending{data: data, join: join, setup: f.setup, meta: f.meta, media: m})
		f.pendingBytes += len(data)
		ready = f == o.next && join && !f.ready
		f.ready = f.ready || join
		o.publish(f)
	}
	return true, ready
}

// MarkBoundary marks the next data the Feed writes as the start of a
// different stream, as the Output marks a source taking over: for a
// Feed that forwards another stream, such as a fallback's, whose own
// source changed. It does nothing until the Feed has published, since
// its first data begins a stream anyway, or once it is replaced.
func (f *Feed) MarkBoundary() {
	o := f.out
	o.mu.Lock()
	defer o.mu.Unlock()
	if f != o.active || f != o.writer {
		return
	}
	o.run.ring.MarkBoundary()
	if o.tap != nil {
		o.tap.Boundary()
	}
}

// Hold says that the Feed has nothing to write for now and only keeps
// the running stream open, so that Output.Held reports it until the Feed
// writes again or another publishes. It does nothing once the Feed has
// closed or been replaced.
func (f *Feed) Hold() {
	o := f.out
	o.mu.Lock()
	defer o.mu.Unlock()
	if f == o.active && o.run != nil {
		o.setHeld(true)
	}
}

// Close ends the Feed. end, which may be nil, is what the Feed's stream
// needs to end cleanly, such as the last pages of an Ogg stream cut off
// in the middle; it is written after the Feed's data if listeners are
// receiving that data. When no newer Feed has replaced it, the running
// stream ends, unless a next Feed waits for its turn; otherwise the newer
// Feed may now publish. A Feed that never published discards what it held.
func (f *Feed) Close(end []byte) {
	o := f.out
	o.mu.Lock()
	defer o.mu.Unlock()
	if f.closed {
		return
	}
	f.closed = true
	if f.outcome == Unpublished {
		close(f.settled)
	}
	f.pending, f.pendingBytes = nil, 0
	switch f {
	case o.writer:
		if len(end) > 0 {
			o.append(f, end, false, Media{})
		}
		if o.active == f {
			o.active = nil
		}
		if o.active == nil {
			o.endIdle()
		} else {
			o.publish(o.active)
		}
	case o.active:
		o.active = nil
		o.endIdle()
	case o.next:
		o.next = nil
		o.endIdle()
	}
	if o.run != nil && o.active == nil {
		// Only the next Feed is left, which waits for its turn.
		o.setHeld(true)
	}
}

// endIdle ends the running stream if no Feed is left that may write to
// it, now or next. o.mu is held.
func (o *Output) endIdle() {
	if o.active == nil && o.next == nil && (o.writer == nil || o.writer.closed) {
		o.endRun()
	}
}

// Outcome returns what publishing the Feed did to the stream that was
// running, or Unpublished if it has published nothing yet.
func (f *Feed) Outcome() Outcome {
	f.out.mu.Lock()
	defer f.out.mu.Unlock()
	return f.outcome
}

// Mismatches returns the fields in which the Feed's stream could not
// continue the running one, when its Outcome is Restarted, and nil
// otherwise.
func (f *Feed) Mismatches() []codec.Mismatch {
	f.out.mu.Lock()
	defer f.out.mu.Unlock()
	return f.mismatches
}

// Key returns the Feed's key, as SetKey last set it.
func (f *Feed) Key() string {
	f.out.mu.Lock()
	defer f.out.mu.Unlock()
	return f.key
}

// Settled returns a channel that is closed once the Feed's Outcome is
// final: when the Feed is published, or when it closes unpublished.
func (f *Feed) Settled() <-chan struct{} { return f.settled }

// SetInfo sets what the Feed's source declares about its stream, such
// as the station's name, which listeners are told when they connect
// while the Feed is shown.
func (f *Feed) SetInfo(info meta.StreamInfo) { f.info.Store(&info) }

// Info returns what SetInfo last set, or nothing.
func (f *Feed) Info() meta.StreamInfo {
	if p := f.info.Load(); p != nil {
		return *p
	}
	return meta.StreamInfo{}
}

// Metadata returns the Feed's current metadata, or nil if none has been
// set. A new Feed starts without any.
func (f *Feed) Metadata() *meta.Block { return f.metadata.Load() }

// SetMetadata replaces the Feed's metadata from the data it writes next
// on: a listener sends the new block once it is sending that data, so
// each listener receives the title of the audio it is receiving, however
// far behind the newest data it is. A Feed that has closed or been
// replaced keeps the metadata it had, so a source that is being replaced
// cannot change the title of what listeners receive from it.
func (f *Feed) SetMetadata(b *meta.Block) {
	o := f.out
	o.mu.Lock()
	defer o.mu.Unlock()
	if f != o.active && f != o.next || f.closed {
		return
	}
	f.metadata.Store(b)
	f.meta = b
	if o.shown.Load() == f {
		o.notifyMetadata()
	}
}
