// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package pace measures how a source's audio arrives against real time:
// its media time, the sum of its frames' durations, against the time on
// the monotonic clock since its first frame arrived. From the two it
// estimates the drift of the source's clock, the jitter of its
// arrivals, and how far ahead of real time it has sent audio.
//
// A Meter does no I/O and reads no clock: every call is given the time
// elapsed on the monotonic clock since a fixed origin, so tests can
// drive it with simulated time.
package pace

import (
	"math"
	"time"
)

// maxUnit is the most audio one call to Add counts; a corrupt granule
// position or frame header could otherwise claim years of audio.
const maxUnit = time.Hour

// sampleEvery is how often the Meter records a point for its estimates.
const sampleEvery = time.Second

// point is the lead at time t, both in seconds since the first audio.
type point struct{ t, lead float64 }

// Meter follows the audio of one source. The zero Meter is not usable;
// use New.
type Meter struct {
	window time.Duration

	started bool
	// start is when the first audio arrived.
	start time.Duration
	// media is the audio received, kept exactly: whole is the audio of
	// earlier sample rates, and samples the samples at rate since.
	whole   time.Duration
	samples int64
	rate    int

	// points holds a point per sampleEvery over the last window.
	points    []point
	lastPoint time.Duration
	// minLead is the lowest lead so far, burst the lead above it now,
	// and peakBurst the highest burst so far.
	minLead   time.Duration
	burst     time.Duration
	peakBurst time.Duration
}

// New returns a Meter that estimates drift and jitter over window.
func New(window time.Duration) *Meter {
	return &Meter{window: window}
}

// Add counts samples of audio at rate Hz that arrived at now. Calls with
// rate 0 or no samples only advance the estimates.
func (m *Meter) Add(now time.Duration, samples int64, rate int) {
	if rate > 0 && samples > 0 {
		if !m.started {
			m.started, m.start, m.lastPoint = true, now, now
		}
		if rate != m.rate {
			m.whole += duration(m.samples, m.rate)
			m.samples, m.rate = 0, rate
		}
		m.samples += min(samples, int64(rate)*int64(maxUnit/time.Second))
	}
	if !m.started {
		return
	}
	lead := m.Lead(now)
	m.minLead = min(m.minLead, lead)
	m.burst = lead - m.minLead
	m.peakBurst = max(m.peakBurst, m.burst)
	if now-m.lastPoint >= sampleEvery {
		m.lastPoint = now
		since := (now - m.start).Seconds()
		m.points = append(m.points, point{since, lead.Seconds()})
		cut := 0
		for cut < len(m.points) && m.points[cut].t < since-m.window.Seconds() {
			cut++
		}
		m.points = m.points[cut:]
	}
}

// duration returns the length of samples at rate without overflowing
// for any realistic stream.
func duration(samples int64, rate int) time.Duration {
	if rate <= 0 {
		return 0
	}
	r := int64(rate)
	return time.Duration(samples/r)*time.Second + time.Duration(samples%r*int64(time.Second)/r)
}

// Media returns the audio received so far.
func (m *Meter) Media() time.Duration { return m.whole + duration(m.samples, m.rate) }

// Elapsed returns the real time since the first audio arrived, as of now.
func (m *Meter) Elapsed(now time.Duration) time.Duration {
	if !m.started {
		return 0
	}
	return now - m.start
}

// Lead returns how far the audio received is ahead of real time, as of
// now: the media time less the time elapsed since the first audio
// arrived. A source sending at real-time pace keeps a steady lead,
// about the audio it sent at once when it connected; one that stalled
// has a lower one.
func (m *Meter) Lead(now time.Duration) time.Duration {
	return m.Media() - m.Elapsed(now)
}

// followPPM is the fastest drift, in parts per million, that a Guard
// follows: 3.6 seconds an hour. The clocks of sound cards and computers
// drift by up to a few hundred.
const followPPM = 1000

// Guard measures how far ahead of real time a source sends audio while
// leaving its clock's drift out: a clock a little fast gains without end,
// so a limit on the lead alone would be reached after hours or days by a
// source that never sent faster than its own clock. The zero Guard is
// ready to use.
type Guard struct {
	// base is the part of the lead put down to drift, as of last.
	base, last time.Duration
}

// Ahead returns how far lead, a Meter's Lead as of now, is above the lead
// put down to drift. That part grows toward lead by followPPM of the time
// that passes, and never shrinks, so that a source catching up after a
// stall gets back to where it was.
func (g *Guard) Ahead(lead, now time.Duration) time.Duration {
	elapsed := max(0, now-g.last)
	g.last = max(g.last, now)
	if lead > g.base {
		g.base += min(lead-g.base, time.Duration(float64(elapsed)*followPPM/1e6))
	}
	return lead - g.base
}

// Burst returns how far the lead now is above the lowest it has been,
// and PeakBurst the highest that has been: audio that arrived faster
// than real time, such as a source catching up after a stall.
func (m *Meter) Burst() time.Duration { return m.burst }

// PeakBurst returns the highest Burst so far.
func (m *Meter) PeakBurst() time.Duration { return m.peakBurst }

// Speed returns the audio received per unit of real time since the
// first audio, as of now, or 0 before any real time has passed.
func (m *Meter) Speed(now time.Duration) float64 {
	e := m.Elapsed(now)
	if e <= 0 {
		return 0
	}
	return m.Media().Seconds() / e.Seconds()
}

// Estimate returns the drift of the source's clock in parts per million,
// positive when it sends audio faster than real time, and the jitter of
// its arrivals, from a linear regression of the lead over the last
// window. ok is false until the source has sent audio for a whole window.
func (m *Meter) Estimate() (ppm float64, jitter time.Duration, ok bool) {
	n := len(m.points)
	if n < 3 || m.points[n-1].t-m.points[0].t < m.window.Seconds()*0.9 {
		return 0, 0, false
	}
	var st, sl float64
	for _, p := range m.points {
		st += p.t
		sl += p.lead
	}
	mt, ml := st/float64(n), sl/float64(n)
	var cov, vt float64
	for _, p := range m.points {
		cov += (p.t - mt) * (p.lead - ml)
		vt += (p.t - mt) * (p.t - mt)
	}
	if vt == 0 {
		return 0, 0, false
	}
	slope := cov / vt
	var sq float64
	for _, p := range m.points {
		r := p.lead - (ml + slope*(p.t-mt))
		sq += r * r
	}
	jitter = time.Duration(math.Sqrt(sq/float64(n)) * float64(time.Second))
	return slope * 1e6, jitter, true
}
