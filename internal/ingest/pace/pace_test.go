// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package pace

import (
	"math"
	"math/rand/v2"
	"testing"
	"time"
)

// feed simulates a source sending frames of 1152 samples at 44100 Hz
// for total real time, whose clock runs ppm fast, with arrival times
// spread by up to jitter, and returns the Meter and the last time.
func feed(t *testing.T, total time.Duration, ppm float64, jitter time.Duration) (*Meter, time.Duration) {
	t.Helper()
	m := New(5 * time.Minute)
	rng := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // Seeded test jitter, not security.
	frame := 1152.0 / 44100
	var now time.Duration
	for i := 0; ; i++ {
		// The source's clock says frame i is due at i*frame; a fast
		// clock reaches that sooner in real time.
		due := time.Duration(float64(i) * frame / (1 + ppm/1e6) * float64(time.Second))
		if due > total {
			return m, now
		}
		now = due
		if jitter > 0 {
			now += time.Duration(rng.Int64N(int64(jitter)))
		}
		m.Add(now, 1152, 44100)
	}
}

func TestEstimateDrift(t *testing.T) {
	for _, ppm := range []float64{0, 500, -500, 2000} {
		m, _ := feed(t, 6*time.Minute, ppm, 20*time.Millisecond)
		got, jitter, ok := m.Estimate()
		if !ok {
			t.Fatalf("%v ppm: no estimate after six minutes", ppm)
		}
		if math.Abs(got-ppm) > 50 {
			t.Errorf("a clock %v ppm fast was estimated at %.1f ppm", ppm, got)
		}
		if jitter <= 0 || jitter > 20*time.Millisecond {
			t.Errorf("%v ppm: jitter %s, want above 0 and within the 20ms spread", ppm, jitter)
		}
	}
}

func TestEstimateNeedsAWholeWindow(t *testing.T) {
	m, _ := feed(t, 4*time.Minute, 500, 0)
	if _, _, ok := m.Estimate(); ok {
		t.Error("an estimate was given before a whole window of audio")
	}
}

func TestMediaAndLead(t *testing.T) {
	m := New(time.Minute)
	if m.Lead(time.Hour) != 0 || m.Elapsed(time.Hour) != 0 {
		t.Error("a Meter without audio has a lead or elapsed time")
	}
	// Five seconds of audio sent at once on connect.
	m.Add(10*time.Second, 5*48000, 48000)
	if got := m.Lead(10 * time.Second); got != 5*time.Second {
		t.Errorf("Lead = %s, want 5s", got)
	}
	// The rate changes; media time stays exact across it.
	m.Add(11*time.Second, 44100, 44100)
	if got := m.Media(); got != 6*time.Second {
		t.Errorf("Media = %s, want 6s", got)
	}
	if got := m.Lead(12 * time.Second); got != 4*time.Second {
		t.Errorf("Lead two seconds after the first audio = %s, want 4s", got)
	}
	if got := m.Speed(12 * time.Second); got != 3 {
		t.Errorf("Speed = %v, want 3", got)
	}
	// A unit claiming years of audio counts as at most an hour.
	m.Add(13*time.Second, 1<<60, 44100)
	if got := m.Media(); got > 6*time.Second+maxUnit {
		t.Errorf("after a huge unit, Media = %s", got)
	}
}

func TestBurst(t *testing.T) {
	m := New(time.Minute)
	frame := time.Duration(1152) * time.Second / 44100
	var now time.Duration
	send := func(n int) {
		for range n {
			m.Add(now, 1152, 44100)
			now += frame
		}
	}
	send(100)
	if m.PeakBurst() > 100*time.Millisecond {
		t.Errorf("a paced source has a peak burst of %s", m.PeakBurst())
	}
	// A three-second stall, then the source catches up all at once.
	now += 3 * time.Second
	m.Add(now, 0, 0)
	stalled := now
	for range 115 {
		m.Add(stalled, 1152, 44100)
	}
	if got := m.Burst(); got < 2900*time.Millisecond || got > 3100*time.Millisecond {
		t.Errorf("after catching up three seconds, Burst = %s", got)
	}
	if m.PeakBurst() < m.Burst() {
		t.Errorf("PeakBurst %s is below Burst %s", m.PeakBurst(), m.Burst())
	}
}

// TestGuardFollowsDrift checks that a source whose clock runs fast stays
// near real time for a Guard over a month, that it may then still catch up
// after a stall, and that a source sending faster than a clock drifts does
// not go unnoticed.
func TestGuardFollowsDrift(t *testing.T) {
	const (
		connect = 9 * time.Second // The audio the source sent at once.
		day     = 24 * time.Hour
	)
	for _, tt := range []struct {
		name string
		ppm  float64
		// most is the furthest ahead the source may seem.
		most time.Duration
	}{
		{"a clock at real time", 0, connect},
		{"a fast clock", 300, connect},
		{"a clock as fast as is followed", followPPM, connect + time.Millisecond},
		{"a slow clock", -300, connect},
	} {
		var g Guard
		lead := func(now time.Duration) time.Duration {
			return connect + time.Duration(float64(now)*tt.ppm/1e6)
		}
		var now, most time.Duration
		for ; now < 30*day; now += time.Second {
			most = max(most, g.Ahead(lead(now), now))
		}
		if most > tt.most {
			t.Errorf("%s seems up to %s ahead in a month, want at most %s", tt.name, most, tt.most)
		}
		// It stalls for a minute, then catches up at once.
		before := g.Ahead(lead(now), now)
		for range 60 {
			now += time.Second
			g.Ahead(lead(now)-time.Minute, now)
		}
		if got := g.Ahead(lead(now), now); got > before+time.Second {
			t.Errorf("%s seems %s ahead after it caught up with a stall, and %s before", tt.name, got, before)
		}
	}
	var g Guard
	reached := time.Duration(0)
	for now := time.Duration(0); now < day && reached == 0; now += time.Second {
		if g.Ahead(now/100, now) > 10*time.Second { // A hundredth faster than real time.
			reached = now
		}
	}
	if reached == 0 || reached > 20*time.Minute {
		t.Errorf("a source 1%% faster than real time was 10 seconds ahead after %s, want within 20 minutes", reached)
	}
}
