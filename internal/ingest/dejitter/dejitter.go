// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package dejitter holds a source's stream back by a fixed amount of
// audio and releases it at an even pace, so that listeners receive a
// steady flow when the source's audio arrives in bursts.
//
// A Buffer is a pure state machine: it does no I/O and reads no clock.
// Every call is given the time elapsed on the monotonic clock since a
// fixed origin, so tests can drive it with simulated time over days.
//
// The Buffer keeps a release clock that runs through media time: an
// item is due once the clock reaches the media time at which it starts,
// the sum of the lengths of the items before it. The clock starts once
// the Buffer holds its depth, and runs at a rate that a slow control
// loop sets from the depth it holds, so that the release rate follows
// the source's average rate and the depth stays near its target. Items
// are never dropped or duplicated. When the clock passes the end of what
// the Buffer holds, the source has stalled for longer than the depth
// covers: the Buffer stops releasing and fills to its depth again.
package dejitter

import (
	"math"
	"time"
)

// Control loop settings. The correction to the release rate is gain
// times the relative error of the smoothed depth, at most maxSlew, and
// the depth is smoothed over a time constant chosen so that the loop is
// critically damped at any depth.
const (
	gain    = 0.02
	maxSlew = 0.01
)

// Room is how much audio a Buffer holds at most beyond twice its depth;
// Full reports when it is reached.
const Room = 10 * time.Second

// MaxItems and MaxBytes are the most values, and the most bytes of
// them, a Buffer holds. Values without audio, which do not count toward
// its depth, would otherwise be held without limit while it fills: once
// it holds this much, it starts releasing whatever its depth.
const (
	MaxItems = 1 << 14
	MaxBytes = 16 << 20
)

// item is one value with the length of its audio and its size.
type item[T any] struct {
	v T
	d time.Duration
	n int
}

// Buffer holds values, each with the length of its audio, and says when
// each is due. The zero Buffer is not usable; use New.
type Buffer[T any] struct {
	depth time.Duration
	// tau is the smoothing time constant of the depth.
	tau float64

	items []item[T]
	// head is the index of the first item in items not yet released,
	// and held the size of the items from head on.
	head int
	held int
	// in is the media time at the end of every item pushed, and out the
	// media time at the start of the first item not yet released, both
	// since the Buffer was made.
	in, out time.Duration
	// pos is the release clock, in media time, frac the fraction of a
	// nanosecond it has run beyond pos, and last the time it was last
	// advanced.
	pos  time.Duration
	frac float64
	last time.Duration
	// running is set while the release clock runs; draining once the
	// source has ended, so the rest is released without filling again.
	running  bool
	draining bool
	// rate is the speed of the release clock against real time, and
	// smoothed the depth held, in seconds, smoothed over tau.
	rate     float64
	smoothed float64
	// underruns counts the times the release clock ran out of audio.
	underruns int
}

// New returns a Buffer that holds depth of audio before it releases any.
func New[T any](depth time.Duration) *Buffer[T] {
	return &Buffer[T]{depth: depth, tau: depth.Seconds() / (4 * gain), rate: 1, smoothed: depth.Seconds()}
}

// Push adds v, which holds d of audio and takes n bytes, at now. Values
// without audio, such as a new title, have d 0 and are released with
// the audio that follows them.
func (b *Buffer[T]) Push(now time.Duration, v T, d time.Duration, n int) {
	b.advance(now)
	b.items = append(b.items, item[T]{v: v, d: max(d, 0), n: max(n, 0)})
	b.in += max(d, 0)
	b.held += max(n, 0)
	b.start(now)
}

// Pop returns the next value due at now, and false when none is.
func (b *Buffer[T]) Pop(now time.Duration) (T, bool) {
	b.advance(now)
	var zero T
	if !b.running || b.head == len(b.items) || b.out > b.pos {
		return zero, false
	}
	it := b.items[b.head]
	b.items[b.head] = item[T]{}
	b.head++
	b.out += it.d
	b.held -= it.n
	if b.head == len(b.items) {
		b.items, b.head = b.items[:0], 0
	} else if b.head > len(b.items)/2 && b.head > 64 {
		n := copy(b.items, b.items[b.head:])
		clear(b.items[n:])
		b.items, b.head = b.items[:n], 0
	}
	return it.v, true
}

// Wait returns how long after now the next value is due or, when the
// Buffer has released everything it holds, how long until its release
// clock runs out of audio, which counts an underrun. It returns false
// when nothing will happen until something is pushed or Drain is called.
func (b *Buffer[T]) Wait(now time.Duration) (time.Duration, bool) {
	b.advance(now)
	if !b.running {
		return 0, false
	}
	if b.head == len(b.items) {
		if b.draining {
			return 0, false
		}
		// The clock runs out once it passes the end of what was pushed.
		return time.Duration(math.Ceil((float64(b.in-b.pos)-b.frac)/b.rate)) + 1, true
	}
	if b.out <= b.pos {
		return 0, true
	}
	return time.Duration(math.Ceil((float64(b.out-b.pos) - b.frac) / b.rate)), true
}

// Drain marks the source as ended: what the Buffer holds is released at
// the running pace, starting at once if it was filling, and it does not
// fill again.
func (b *Buffer[T]) Drain(now time.Duration) {
	b.advance(now)
	b.draining = true
	b.start(now)
}

// Drained reports whether the Buffer was drained and has released
// everything.
func (b *Buffer[T]) Drained() bool { return b.draining && b.head == len(b.items) }

// Full reports whether the Buffer holds more than twice its depth plus
// Room of audio, or MaxItems values or MaxBytes, so that the source
// should not be read until it holds less.
func (b *Buffer[T]) Full() bool { return b.in-b.out > 2*b.depth+Room || b.crowded() }

// crowded reports whether the Buffer holds MaxItems values or MaxBytes.
func (b *Buffer[T]) crowded() bool { return len(b.items)-b.head >= MaxItems || b.held >= MaxBytes }

// Depth returns the audio held ahead of the release clock at now: the
// latency the Buffer adds.
func (b *Buffer[T]) Depth(now time.Duration) time.Duration {
	b.advance(now)
	if !b.running {
		return b.in - b.out
	}
	return max(b.in-b.pos, 0)
}

// Underruns returns how many times the release clock ran out of audio.
func (b *Buffer[T]) Underruns() int { return b.underruns }

// Rate returns the speed of the release clock against real time.
func (b *Buffer[T]) Rate() float64 { return b.rate }

// start starts the release clock once the Buffer holds its depth, or
// holds anything after Drain.
func (b *Buffer[T]) start(now time.Duration) {
	if b.running || b.head == len(b.items) {
		return
	}
	if b.in-b.out >= b.depth || b.draining || b.crowded() {
		b.running, b.pos, b.frac, b.last = true, b.out, 0, now
	}
}

// advance runs the release clock from its last time to now, and stops
// it when it passes the end of what the Buffer holds.
func (b *Buffer[T]) advance(now time.Duration) {
	if !b.running || now <= b.last {
		return
	}
	dt := now - b.last
	b.last = now
	x := float64(dt)*b.rate + b.frac
	whole := math.Floor(x)
	b.pos += time.Duration(whole)
	b.frac = x - whole
	if b.pos > b.in {
		// Out of audio: everything pushed is due, and more is late.
		if b.head == len(b.items) && !b.draining {
			b.running = false
			b.underruns++
		}
		b.pos, b.frac = b.in, 0
		return
	}
	alpha := dt.Seconds() / (b.tau + dt.Seconds())
	b.smoothed += alpha * ((b.in - b.pos).Seconds() - b.smoothed)
	errRel := (b.smoothed - b.depth.Seconds()) / b.depth.Seconds()
	b.rate = 1 + min(max(gain*errRel, -maxSlew), maxSlew)
}
