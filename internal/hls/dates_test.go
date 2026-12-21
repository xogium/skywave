// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package hls

import (
	"bytes"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/hls/hlstest"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/stream"
)

// adts8k returns an AAC LC frame at 8 kHz in stereo of 16 bytes: 1024
// samples, 128 ms.
func adts8k() []byte {
	f := adtsFrame(16, 0)
	f[2] = 1<<6 | 11<<2
	return f
}

// dateRun drives a Segmenter with a simulated source whose clock runs
// drift fast or slow against the wall clock, and whose chunks arrive
// late by up to jitter, checking every segment as it is cut.
type dateRun struct {
	t     *testing.T
	s     *Segmenter
	start time.Time
	// now is the clock the Segmenter reads.
	now time.Time
	// content is the audio segmented so far, by the segments' lengths.
	content time.Duration
	seen    uint64
	prev    *Segment
	// wraps counts the packed audio timestamps that went past 2^33.
	wraps   int
	lastTS  uint64
	checked int
}

func newDateRun(t *testing.T, set Settings) *dateRun {
	r := &dateRun{t: t, s: NewSegmenter(set, 0), start: time.Date(2026, 3, 29, 0, 30, 0, 0, time.UTC)}
	r.s.now = func() time.Time { return r.now }
	return r
}

// check checks the segments cut since the last call. ideal returns when
// the audio at a point of the content began, by the simulated wall
// clock, and slack how far a date may stray from it.
func (r *dateRun) check(ideal func(time.Duration) time.Time, slack time.Duration) {
	r.t.Helper()
	for _, seg := range r.s.Snapshot().Segments {
		if seg.Seq < r.seen {
			continue
		}
		r.seen = seg.Seq + 1
		if r.prev != nil && !seg.Discontinuity {
			step := seg.Date.Sub(r.prev.Date)
			if off := (step - r.prev.Duration).Abs(); off > r.prev.Duration/slewLimit {
				r.t.Fatalf("segment %d is dated %v after the previous one, which lasts %v", seg.Seq, step, r.prev.Duration)
			}
		}
		if dev := seg.Date.Sub(ideal(r.content)).Abs(); slack > 0 && dev > slack {
			r.t.Fatalf("segment %d, at %v into the stream, is dated %v, %v from %v", seg.Seq, r.content, seg.Date, dev, ideal(r.content))
		}
		if seg.Init == nil {
			ts, _ := hlstest.Timestamp(r.t, seg.Data)
			if want := ticks(r.content) & (1<<33 - 1); ts != want {
				r.t.Fatalf("segment %d starts at %d, want %d", seg.Seq, ts, want)
			}
			if ts < r.lastTS {
				r.wraps++
			}
			r.lastTS = ts
		}
		r.content += seg.Duration
		r.prev = seg
		if r.checked++; r.checked%5000 == 0 {
			hlstest.CheckMedia(r.t, r.s.Snapshot().AppendMedia(nil, segURI))
		}
	}
}

// TestDatesOverDays checks dates over two simulated days of a source
// whose clock runs 20 ppm slow and whose chunks arrive up to 200 ms
// late, with the wall clock set 2 seconds forward on the second day:
// dates follow the source within the jitter, never move by more than
// 1000 ppm of a segment's length from one segment to the next, and
// packed audio timestamps wrap past 2^33 without a break.
func TestDatesOverDays(t *testing.T) {
	if testing.Short() {
		t.Skip("simulates two days of audio")
	}
	const (
		drift = 20e-6
		days  = 2
	)
	r := newDateRun(t, fourSeconds)
	rng := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // A repeatable simulated jitter, not a secret.
	frame := adts8k()
	chunk := bytes.Repeat(frame, 8)
	chunkTime := 8 * stream.Media{Samples: 1024, Rate: 8000}.Duration()
	var offset time.Duration // The wall clock's step.
	stepAt := (24 + 3) * time.Hour
	scale := func(d time.Duration) time.Duration { return d + time.Duration(float64(d)*drift) }
	// Audio starts when the first chunk was sent, and arrives on average
	// 100 ms late.
	ideal := func(content time.Duration) time.Time {
		return r.start.Add(scale(content) + offset + 100*time.Millisecond)
	}
	r.s.Start("audio/aac")
	for sent := time.Duration(0); sent < days*24*time.Hour; sent += chunkTime {
		elapsed := scale(sent + chunkTime)
		if elapsed >= stepAt {
			offset = 2 * time.Second
		}
		r.now = r.start.Add(elapsed + offset + time.Duration(rng.Int64N(int64(200*time.Millisecond))))
		r.s.Chunk(chunk, true, stream.Media{}, nil, nil)
		var slack time.Duration
		switch {
		case elapsed < time.Hour:
			// Settling from the first segment's arrival.
		case elapsed >= stepAt && elapsed < stepAt+2*time.Hour:
			// Slewing 2 s at 1000 ppm takes over half an hour.
		default:
			slack = 100 * time.Millisecond
		}
		r.check(ideal, slack)
	}
	if r.wraps != 1 {
		t.Errorf("the packed audio timestamps wrapped %d times in two days, want 1", r.wraps)
	}
}

// TestDatesAcrossDiscontinuities checks that the segment after a
// discontinuity is dated by its arrival, not by the previous segment's
// end, yet never before that end.
func TestDatesAcrossDiscontinuities(t *testing.T) {
	r := newDateRun(t, fourSeconds)
	frame := adts8k()
	frameTime := stream.Media{Samples: 1024, Rate: 8000}.Duration()
	send := func(frames int) {
		for range frames {
			r.now = r.now.Add(frameTime)
			r.s.Chunk(frame, true, stream.Media{}, nil, nil)
		}
	}
	r.now = r.start
	r.s.Start("audio/aac")
	send(31 * 3)
	r.s.Boundary()
	segs := r.s.Snapshot().Segments
	end := segs[2].Date.Add(segs[2].Duration)
	// Another encoder sends 10 seconds at once.
	r.now = r.now.Add(-10 * time.Second)
	send(31)
	r.s.Boundary()
	segs = r.s.Snapshot().Segments
	if !segs[3].Discontinuity || !segs[3].Date.Equal(end) {
		t.Errorf("the segment after a burst is dated %v, discontinuity %v, want %v, true", segs[3].Date, segs[3].Discontinuity, end)
	}
	// Then 30 seconds pass without audio.
	r.now = r.now.Add(30 * time.Second)
	send(31)
	r.s.End()
	segs = r.s.Snapshot().Segments
	if want := r.now.Add(-segs[4].Duration); !segs[4].Discontinuity || !segs[4].Date.Equal(want) {
		t.Errorf("the segment after a gap is dated %v, discontinuity %v, want %v, true", segs[4].Date, segs[4].Discontinuity, want)
	}
	hlstest.CheckMedia(t, r.s.Snapshot().AppendMedia(nil, segURI))
}

// TestFMP4DecodeTimeBeyond32Bits checks that fMP4 decode times go on
// past 2^32 ticks, which a 48 kHz stream reaches after a day.
func TestFMP4DecodeTimeBeyond32Bits(t *testing.T) {
	s := NewSegmenter(fourSeconds, 0)
	// A day and a half of audio, an hour at a time.
	for range 36 {
		s.timeline.Add(stream.Media{Samples: 3600 * 48000, Rate: 48000})
	}
	start := ticksAt(s.timeline.Duration(), 48000)
	s.Start("audio/ogg")
	oggOpus(s, 1, 2, 312, 250)
	s.End()
	segs := s.Snapshot().Segments
	if len(segs) != 2 {
		t.Fatalf("%d segments, want 2", len(segs))
	}
	if got := hlstest.DecodeTime(t, segs[0].Data); got != start || got < 1<<32 {
		t.Errorf("the first segment decodes at %d, want %d", got, start)
	}
	if got := hlstest.DecodeTime(t, segs[1].Data); got != start+200*960 {
		t.Errorf("the second segment decodes at %d, want %d", got, start+200*960)
	}
}

// TestDatesAfterShortSegments checks that the correction after a short
// segment, such as one cut by a title change, stays within 1000 ppm of
// that segment's length, not of the longer one after it, while dates
// catch up with a wall clock set 2 seconds forward.
func TestDatesAfterShortSegments(t *testing.T) {
	r := newDateRun(t, fourSeconds)
	chunk := bytes.Repeat(adts8k(), 2)
	chunkTime := 2 * stream.Media{Samples: 1024, Rate: 8000}.Duration()
	titles := []*meta.Block{meta.NewBlock("Artist - One"), meta.NewBlock("Artist - Two")}
	r.s.Start("audio/aac")
	for i, sent := 0, time.Duration(0); sent < 10*time.Minute; i, sent = i+1, sent+chunkTime {
		r.now = r.start.Add(sent + chunkTime)
		if sent >= 10*time.Second {
			r.now = r.now.Add(2 * time.Second)
		}
		// A new title every 17 chunks, 4.352 s, cuts a short segment
		// after each 4 s one.
		r.s.Chunk(chunk, true, stream.Media{}, nil, titles[i/17%2])
		r.check(func(time.Duration) time.Time { return time.Time{} }, 0)
	}
	short := 0
	for _, seg := range r.s.Snapshot().Segments {
		if seg.Duration < time.Second {
			short++
		}
	}
	if short == 0 {
		t.Fatal("no short segments were cut; the test does not exercise them")
	}
}

// TestDatesAfterPause checks that a source whose first chunk after a
// pause holds more than a segment gets dates from when that chunk
// arrived, rather than from when the last one before the pause did.
func TestDatesAfterPause(t *testing.T) {
	for name, pause := range map[string]func(*Segmenter){
		"a new stream":    func(s *Segmenter) { s.End(); s.Start("audio/aac") },
		"the same stream": (*Segmenter).Boundary,
	} {
		s := NewSegmenter(fourSeconds, 100)
		clock := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
		s.now = func() time.Time { return clock }
		s.Start("audio/aac")
		for range 10 {
			clock = clock.Add(time.Second)
			feed(s, aacFrames(43), 43, 44100, 1024)
		}
		pause(s)
		clock = clock.Add(3 * time.Hour)
		feed(s, aacFrames(230), 230, 44100, 1024) // 5.3 s in one chunk.
		for range 20 {
			clock = clock.Add(time.Second)
			feed(s, aacFrames(43), 43, 44100, 1024)
		}
		segs := s.Snapshot().Segments
		last := segs[len(segs)-1]
		if off := clock.Sub(last.Date.Add(last.Duration)).Abs(); off > 10*time.Second {
			t.Errorf("%s: 20 s after the pause, the newest segment is dated %v off the clock", name, off)
		}
	}
}
