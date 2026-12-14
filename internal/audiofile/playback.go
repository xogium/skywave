// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package audiofile

import (
	"time"

	"github.com/xogium/skywave/internal/stream"
)

// Playback plays a File in place of the live audio of a stream: each of
// the file's units is due once the audio it replaces has gone by, so that
// whoever hears the file ends up no further behind the stream than before
// it. It is used by one goroutine.
type Playback struct {
	// File is the file that plays.
	File *File
	// next is the index of the file's unit to play next.
	next int
	// passed is the live audio that went by, since the time since, when
	// the first of it did, and step the length of the last chunk of it.
	passed stream.Timeline
	since  time.Time
	step   time.Duration
}

// Pass records that a chunk of the stream that holds m has gone by.
func (p *Playback) Pass(m stream.Media) {
	if p.since.IsZero() {
		p.since = time.Now()
	}
	p.passed.Add(m)
	if d := m.Duration(); d > 0 {
		p.step = d
	}
}

// Due returns the file's units that are due and that Take has not taken.
// last is set when they are the file's last, and the stream goes on after
// them: that is when leaving the stream's next chunk to be heard comes
// closer to the file's end than passing over it too.
func (p *Playback) Due() (units []Unit, last bool) {
	gone := p.passed.Duration()
	if gone == 0 && !p.since.IsZero() {
		// The stream does not say how long its audio is.
		gone = time.Since(p.since)
	}
	rest := p.File.Units[p.next:]
	if gone > 0 && gone+p.step/2 >= p.File.Duration {
		return rest, true
	}
	n := 0
	for n < len(rest) && rest[n].Start < gone {
		n++
	}
	return rest[:n], false
}

// Take records that the next n units have been played.
func (p *Playback) Take(n int) { p.next += n }
