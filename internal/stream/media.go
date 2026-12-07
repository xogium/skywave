// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package stream

import "time"

// maxMedia is the most audio one chunk counts, so that a corrupt frame
// header or granule position cannot claim years of audio.
const maxMedia = time.Hour

// Media is the length of a chunk's audio: Samples samples at Rate Hz.
// The zero Media is a chunk without audio of a known length, such as
// setup data or a stream passed through without framing.
type Media struct {
	Samples int64
	Rate    int
}

// Duration returns the length of m's audio, rounded down to a
// nanosecond, and 0 when it holds none.
func (m Media) Duration() time.Duration {
	if !m.valid() {
		return 0
	}
	return samplesDuration(min(m.Samples, int64(m.Rate)*int64(maxMedia/time.Second)), m.Rate)
}

// valid reports whether m holds audio.
func (m Media) valid() bool { return m.Samples > 0 && m.Rate > 0 }

// Timeline is the running total of the audio of a mount's chunks, kept
// exactly: as whole, the audio counted at earlier sample rates, and as
// samples at the current rate. The zero Timeline is empty.
type Timeline struct {
	whole   time.Duration
	samples int64
	rate    int
}

// Add counts m. A chunk claiming more than an hour counts an hour.
func (t *Timeline) Add(m Media) {
	if !m.valid() {
		return
	}
	if m.Rate != t.rate {
		t.whole += samplesDuration(t.samples, t.rate)
		t.samples, t.rate = 0, m.Rate
	}
	t.samples += min(m.Samples, int64(m.Rate)*int64(maxMedia/time.Second))
}

// Duration returns the audio counted, rounded down to a nanosecond.
func (t Timeline) Duration() time.Duration { return t.whole + samplesDuration(t.samples, t.rate) }

// samplesDuration returns the length of samples at rate Hz.
func samplesDuration(samples int64, rate int) time.Duration {
	if rate <= 0 {
		return 0
	}
	sec := samples / int64(rate)
	rest := samples % int64(rate)
	return time.Duration(sec)*time.Second + time.Duration(rest)*time.Second/time.Duration(rate)
}
