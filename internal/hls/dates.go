// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package hls

import (
	"time"
)

// Slewing: each segment's date follows the previous one's end, moved by
// a correction toward the date its arrival gives: the arrival of the
// last chunk segmented before it was cut, less the audio from the
// segment's start to that chunk's end. The difference is smoothed by an exponential filter that
// weighs each segment by 1/slewFilter, and corrected by 1/slewGain of
// it per segment, at most slewLimit of the previous segment's length,
// the audio the correction is for: 1000 ppm.
// Dates thus follow the source's clock, and the arrival jitter is
// averaged out, while players see segment lengths that differ from
// their dates by no more than a clock in error.
const (
	slewFilter = 8
	slewGain   = 8
	slewLimit  = 1000
)

// fixDate dates the segment being cut, if it is not dated yet. s.mu is
// held.
func (s *Segmenter) fixDate() {
	if s.datePending {
		s.curDate, s.datePending = s.date(s.curDisc), false
	}
}

// date returns the date of the segment that begins now, at curStart on
// the timeline, and keeps it for the next segment's; disc says it
// follows a discontinuity. The first segment, and the first after a
// discontinuity, is dated from its arrival alone, but never before the
// previous segment's end. s.mu is held.
func (s *Segmenter) date(disc bool) time.Time {
	at, when := s.arrivedAt, s.arrived
	if when.IsZero() {
		at, when = s.timeline.Duration(), s.now().Round(0)
	}
	arrived := when.Add(s.curStart - at)
	var d time.Time
	switch {
	case s.lastDate.IsZero():
		d, s.slew = arrived, 0
	case disc:
		d, s.slew = arrived, 0
		if prevEnd := s.lastDate.Add(s.lastDuration); d.Before(prevEnd) {
			d = prevEnd
		}
	default:
		expected := s.lastDate.Add(s.lastDuration)
		s.slew += (arrived.Sub(expected) - s.slew) / slewFilter
		// The correction is for the time the previous segment took, so
		// it is limited by that segment's length.
		limit := s.lastDuration / slewLimit
		d = expected.Add(min(max(s.slew/slewGain, -limit), limit))
	}
	s.lastDate = d
	return d
}
