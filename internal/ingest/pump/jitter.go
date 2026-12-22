// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package pump

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/xogium/skywave/internal/ingest/dejitter"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/stream"
)

// sink is what a streamer publishes a source's stream through: the
// mount's Source, or a jitter buffer in front of it.
type sink interface {
	WriteMedia(data []byte, join bool, m stream.Media)
	SetMetadata(b *meta.Block)
	SetSetup(s *stream.Setup)
	SetKey(key string)
	// StartStream says that what follows is another stream, whose key is
	// key, and logs what that did to the mount's listeners.
	StartStream(key string)
}

// direct is a sink that publishes through the Source at once.
type direct struct {
	*mount.Source
	log *slog.Logger
}

// StartStream starts another stream on the Source.
func (d direct) StartStream(key string) { startStream(d.Source, key, d.log) }

// opKind says what an op does to the Source.
type opKind int

const (
	opWrite opKind = iota
	opMetadata
	opSetup
	opKey
	opStream
)

// op is one call a streamer made on its sink, held for the Source.
type op struct {
	kind  opKind
	data  []byte
	join  bool
	media stream.Media
	meta  *meta.Block
	setup *stream.Setup
	key   string
}

// size returns about how many bytes o holds.
func (o op) size() int {
	n := len(o.data) + len(o.key)
	if o.meta != nil {
		n += len(o.meta.Bytes())
	}
	if o.setup != nil {
		n += o.setup.Len()
	}
	return n
}

// apply makes the call o holds on src, logging to log.
func (o op) apply(src *mount.Source, log *slog.Logger) {
	switch o.kind {
	case opWrite:
		src.WriteMedia(o.data, o.join, o.media)
	case opMetadata:
		src.SetMetadata(o.meta)
	case opSetup:
		src.SetSetup(o.setup)
	case opKey:
		src.SetKey(o.key)
	case opStream:
		startStream(src, o.key, log)
	}
}

// jitter is a sink that holds a source's calls in a de-jitter buffer
// and makes them on the Source at an even pace, from a goroutine of its
// own, so that a title, setup data or key still applies to the audio it
// came with. The streamer's calls never wait, except while the buffer
// is full, which keeps reading from the source at the pace of release.
type jitter struct {
	ctx    context.Context
	src    *mount.Source
	log    *slog.Logger
	depth  time.Duration
	origin time.Time

	mu  sync.Mutex
	buf *dejitter.Buffer[op]
	// room is closed and replaced whenever calls are released, for a
	// streamer waiting while the buffer is full.
	room chan struct{}
	// wake has room for one signal that a call was pushed or the buffer
	// drained.
	wake chan struct{}
	// done is closed when run returns.
	done chan struct{}
}

// newJitter returns a jitter that holds depth of audio for src and
// starts its goroutine, which ends when ctx does or, after drain, once
// it has released everything.
func newJitter(ctx context.Context, src *mount.Source, depth time.Duration, log *slog.Logger) *jitter {
	j := &jitter{
		ctx: ctx, src: src, log: log, depth: depth, origin: time.Now(),
		buf: dejitter.New[op](depth), room: make(chan struct{}), wake: make(chan struct{}, 1), done: make(chan struct{}),
	}
	go j.run()
	return j
}

// now returns the time on the monotonic clock since the jitter was made.
func (j *jitter) now() time.Duration { return time.Since(j.origin) }

// push holds o, which carries d of audio, waiting while the buffer is
// full. A call made after ctx ended is dropped.
func (j *jitter) push(o op, d time.Duration) {
	j.mu.Lock()
	for j.buf.Full() {
		room := j.room
		j.mu.Unlock()
		select {
		case <-j.ctx.Done():
			return
		case <-room:
		}
		j.mu.Lock()
	}
	j.buf.Push(j.now(), o, d, o.size())
	j.mu.Unlock()
	j.signal()
}

func (j *jitter) signal() {
	select {
	case j.wake <- struct{}{}:
	default:
	}
}

// WriteMedia holds a write of data.
func (j *jitter) WriteMedia(data []byte, join bool, m stream.Media) {
	j.push(op{kind: opWrite, data: data, join: join, media: m}, m.Duration())
}

// SetMetadata holds a change of title.
func (j *jitter) SetMetadata(b *meta.Block) { j.push(op{kind: opMetadata, meta: b}, 0) }

// setMetadata holds metadata set through the administration
// interfaces, after the audio already held. A value without audio never
// needs room, so unlike push it does not wait while the buffer is full,
// and the request that set it is not held up.
func (j *jitter) setMetadata(b *meta.Block) {
	if j.ctx.Err() != nil {
		return
	}
	j.mu.Lock()
	o := op{kind: opMetadata, meta: b}
	j.buf.Push(j.now(), o, 0, o.size())
	j.mu.Unlock()
	j.signal()
}

// SetSetup holds a change of setup data.
func (j *jitter) SetSetup(s *stream.Setup) { j.push(op{kind: opSetup, setup: s}, 0) }

// SetKey holds a change of key.
func (j *jitter) SetKey(key string) { j.push(op{kind: opKey, key: key}, 0) }

// StartStream holds the start of another stream.
func (j *jitter) StartStream(key string) { j.push(op{kind: opStream, key: key}, 0) }

// status describes the buffer now, for the administration interfaces.
func (j *jitter) status() mount.Dejitter {
	j.mu.Lock()
	defer j.mu.Unlock()
	return mount.Dejitter{Target: j.depth, Depth: j.buf.Depth(j.now()), Underruns: j.buf.Underruns()}
}

// finish waits for the goroutine to end: once it has released what the
// buffer holds, at pace, when the source ended on its own, or at once,
// dropping it, when ctx has ended because another source took over the
// mount, an administrator disconnected the source, or Skywave is
// shutting down.
func (j *jitter) finish() {
	if j.ctx.Err() == nil {
		j.mu.Lock()
		j.buf.Drain(j.now())
		j.mu.Unlock()
		j.signal()
	}
	<-j.done
}

// run makes the held calls on the Source as they fall due.
func (j *jitter) run() {
	defer close(j.done)
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	var due []op
	underruns := 0
	for {
		j.mu.Lock()
		now := j.now()
		for {
			o, ok := j.buf.Pop(now)
			if !ok {
				break
			}
			due = append(due, o)
		}
		if len(due) > 0 {
			close(j.room)
			j.room = make(chan struct{})
		}
		wait, pending := j.buf.Wait(now)
		drained := j.buf.Drained()
		n := j.buf.Underruns()
		j.mu.Unlock()

		for i, o := range due {
			o.apply(j.src, j.log)
			due[i] = op{}
		}
		due = due[:0]
		if n > underruns {
			underruns = n
			j.log.Warn("The source sent no audio for longer than the mount's de-jitter buffer holds, so the buffer ran empty; listeners wait until it holds dejitter_buffer of audio again.",
				observe.ID("SW-SOURCE-UNDERRUN"), "dejitter_buffer", j.depth, "underruns", n)
		}
		if drained {
			return
		}
		if pending {
			timer.Reset(wait)
		}
		select {
		case <-j.ctx.Done():
			return
		case <-j.wake:
		case <-timer.C:
		}
		timer.Stop()
	}
}
