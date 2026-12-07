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
