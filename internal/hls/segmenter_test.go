// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package hls

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/mp3/mp3test"
	"github.com/xogium/skywave/internal/codec/ogg/oggtest"
	"github.com/xogium/skywave/internal/hls/hlstest"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/stream"
)

// adtsFrame returns an AAC LC frame at 44.1 kHz in stereo of n bytes,
// one raw data block of 1024 samples, whose payload bytes are fill.
func adtsFrame(n int, fill byte) []byte {
	f := bytes.Repeat([]byte{fill}, n)
	f[0], f[1] = 0xFF, 0xF1
	f[2] = 1<<6 | 4<<2
	f[3] = 2<<6 | byte(n>>11&3)
	f[4] = byte(n >> 3 & 0xFF)
	f[5] = byte(n&7)<<5 | 0x1F
	f[6] = 0xFC
	return f
}

// feed writes frames to s as chunks of per frames each.
func feed(s *Segmenter, frames [][]byte, per int, rate int, samples int64) {
	for len(frames) > 0 {
		n := min(per, len(frames))
		var chunk []byte
		for _, f := range frames[:n] {
			chunk = append(chunk, f...)
		}
		s.Chunk(chunk, true, stream.Media{Samples: samples * int64(n), Rate: rate}, nil, nil)
		frames = frames[n:]
	}
}

func aacFrames(n int) [][]byte {
	out := make([][]byte, n)
	for i := range out {
		out[i] = adtsFrame(200, byte(i))
	}
	return out
}

var fourSeconds = Settings{Enabled: true, Segment: 4 * time.Second, Window: 3}

func TestTimestampTag(t *testing.T) {
	for _, c := range []struct {
		at   time.Duration
		want uint64
	}{
		{0, 0},
		{time.Second, 90000},
		{1024 * time.Second / 44100, 2089},
		// 2^33 ticks is about 26.5 hours; the timestamp wraps.
		{95444 * time.Second, 95444*90000 - 1<<33},
	} {
		tag := timestampTag(nil, c.at)
		if len(tag) != timestampTagLen {
			t.Fatalf("the tag is %d bytes, want %d", len(tag), timestampTagLen)
		}
		got, rest := hlstest.Timestamp(t, tag)
		if got != c.want || len(rest) != 0 {
			t.Errorf("timestampTag(%v) holds %d and %d bytes after it, want %d and none", c.at, got, len(rest), c.want)
		}
	}
}

// TestCutsOnFrames checks that segments hold whole frames, never more
// audio than the segment length, start with the timestamp of their first
// sample, and lose or repeat no frame, whatever the chunk sizes.
func TestCutsOnFrames(t *testing.T) {
	frames := aacFrames(1000)
	for _, per := range []int{1, 3, 50} {
		t.Run(fmt.Sprint(per), func(t *testing.T) {
			s := NewSegmenter(Settings{Enabled: true, Segment: 4 * time.Second, Window: 1000}, 7)
			s.Start("audio/aac")
			feed(s, frames, per, 44100, 1024)
			s.End()
			snap := s.Snapshot()
			// 172 frames of 1024 samples fit in 4 s at 44.1 kHz; 173 do not.
			if got := len(snap.Segments); got != 6 {
				t.Fatalf("%d segments, want 6 (5 of 172 frames and the 140 left)", got)
			}
			var all []byte
			var samples int64
			for i, seg := range snap.Segments {
				if seg.Seq != uint64(7+i) {
					t.Errorf("segment %d is numbered %d, want %d", i, seg.Seq, 7+i)
				}
				ts, audio := hlstest.Timestamp(t, seg.Data)
				if want := uint64(samples * 90000 / 44100); ts != want {
					t.Errorf("segment %d has timestamp %d, want %d", i, ts, want)
				}
				n := len(audio) / 200
				want := 172
				if i == 5 {
					want = 140
				}
				if n != want || len(audio)%200 != 0 {
					t.Errorf("segment %d holds %d bytes of audio, want %d whole frames", i, len(audio), want)
				}
				if d := (stream.Media{Samples: int64(n) * 1024, Rate: 44100}).Duration(); seg.Duration != d {
					t.Errorf("segment %d lasts %v, want %v", i, seg.Duration, d)
				}
				if seg.Duration > 4*time.Second {
					t.Errorf("segment %d lasts %v, more than 4 s", i, seg.Duration)
				}
				all = append(all, audio...)
				samples += int64(n) * 1024
			}
			var want []byte
			for _, f := range frames {
				want = append(want, f...)
			}
			if !bytes.Equal(all, want) {
				t.Errorf("the segments' audio is not the frames written, in order")
			}
			if snap.Ext != "aac" || snap.ContentType != "audio/aac" || snap.Codecs != "mp4a.40.2" {
				t.Errorf("packaging %q %q %q, want aac, audio/aac, mp4a.40.2", snap.Ext, snap.ContentType, snap.Codecs)
			}
		})
	}
}

func TestMP3(t *testing.T) {
	s := NewSegmenter(Settings{Enabled: true, Segment: 2 * time.Second, Window: 3}, 0)
	s.Start("audio/mpeg")
	var frames [][]byte
	for i := range 200 {
		frames = append(frames, mp3test.Frame(byte(i)))
	}
	feed(s, frames, 4, 44100, 1152)
	snap := s.Snapshot()
	if snap.Ext != "mp3" || snap.ContentType != "audio/mpeg" || snap.Codecs != "mp4a.40.34" {
		t.Errorf("packaging %q %q %q, want mp3, audio/mpeg, mp4a.40.34", snap.Ext, snap.ContentType, snap.Codecs)
	}
	// 76 frames of 1152 samples fit in 2 s at 44.1 kHz.
	for _, seg := range snap.Segments {
		if _, audio := hlstest.Timestamp(t, seg.Data); len(audio) != 76*417 {
			t.Errorf("segment %d holds %d bytes, want 76 frames", seg.Seq, len(audio))
		}
	}
}

// TestWindow checks that the newest 2 × window + 1 segments are kept and
// the newest window listed.
func TestWindow(t *testing.T) {
	s := NewSegmenter(fourSeconds, 100)
	s.Start("audio/aac")
	feed(s, aacFrames(172*20+2), 10, 44100, 1024)
	snap := s.Snapshot()
	// Three segments of 3.994 s last less than three target durations of
	// 4 s, so four are listed.
	if len(snap.Segments) != 9 || snap.Segments[0].Seq != 111 {
		t.Fatalf("kept %d segments from %d, want 9 from 111", len(snap.Segments), snap.Segments[0].Seq)
	}
	if l := snap.Listed(); len(l) != 4 || l[0].Seq != 116 {
		t.Fatalf("listed %d segments from %d, want 4 from 116", len(l), l[0].Seq)
	}
	if snap.Segment(110) != nil || snap.Segment(120) != nil || snap.Segment(111) == nil || snap.Segment(119) == nil {
		t.Errorf("Segment finds segments outside 111 to 119 or misses one inside")
	}
	if snap.Retention != 28*time.Second {
		t.Errorf("retention %v, want 28s", snap.Retention)
	}
	var want int64
	for _, seg := range snap.Segments {
		want += int64(len(seg.Data))
	}
	if got, disk := snap.Bytes(); got != want || got == 0 || disk != 0 {
		t.Errorf("Bytes() = %d and %d, want %d and 0", got, disk, want)
	}
}

// TestPlaylistLength checks the two rules RFC 8216 section 6.2.2 has for
// a live playlist, after every frame, whatever the settings and however
// often the source changes its title: no segment is removed when that
// leaves less than three target durations, and one that was removed can
// be fetched for its own length and that of the longest playlist that
// listed it.
func TestPlaylistLength(t *testing.T) {
	const frame = 1024 * time.Second / 44100
	for _, set := range []Settings{
		{Segment: 4 * time.Second, Window: 10, Part: time.Second},
		{Segment: 4 * time.Second, Window: 3},
		{Segment: 1500 * time.Millisecond, Window: 3},
		{Segment: time.Second, Window: 3, Part: 200 * time.Millisecond},
		{Segment: 4 * time.Second, Window: 5, Rewind: time.Minute},
	} {
		set.Enabled = true
		// The frames between two titles, one entry after the other.
		for name, titles := range map[string][]int{
			"none": {1 << 30}, "every second": {43}, "in bursts": {2000, 1, 1, 1, 30, 1, 5, 2000, 20, 20, 20, 20, 20, 20, 20, 20, 20, 20, 20, 20, 20, 20}, "every 2.5 s": {108}, "after full segments": {173, 1},
		} {
			t.Run(fmt.Sprintf("%s window %d, titles %s", set.Segment, set.Window, name), func(t *testing.T) {
				t.Parallel()
				s := NewSegmenter(set, 0)
				s.Start("audio/aac")
				longest, until := map[uint64]time.Duration{}, map[uint64]time.Duration{}
				md, left, next := entry(t, "title 0"), titles[0], 0
				var first uint64
				for i := range 12000 {
					if left == 0 {
						next++
						left = titles[next%len(titles)]
						md = entry(t, fmt.Sprintf("title %d", i))
					}
					left--
					s.Chunk(adtsFrame(200, byte(i)), true, stream.Media{Samples: 1024, Rate: 44100}, nil, md)
					at, snap := time.Duration(i+1)*frame, s.Snapshot()
					l := snap.Listed()
					if len(l) == 0 {
						continue
					}
					var length time.Duration
					for _, seg := range l {
						length += seg.Duration
					}
					for ; first < l[0].Seq; first++ {
						if want := 3 * time.Duration(snap.Target) * time.Second; length < want {
							t.Fatalf("at %v, segment %d was removed from a playlist that then lasts %v, want at least %v", at, first, length, want)
						}
						until[first] = at + longest[first]
					}
					for _, seg := range l {
						longest[seg.Seq] = max(longest[seg.Seq], length+seg.Duration)
					}
					for seq, end := range until {
						// The newest segment is listed up to two frames
						// after its end, when the audio is already further.
						if at > end-2*frame {
							delete(until, seq)
						} else if snap.Segment(seq) == nil {
							t.Fatalf("at %v, segment %d is gone, %v too early", at, seq, end-at)
						}
					}
				}
			})
		}
	}
}

// TestPlaylistOfTinySegments checks that a source which changes its title
// with every frame cannot make the playlist, or what is kept, grow
// without end, and that both go back to their usual length afterwards.
func TestPlaylistOfTinySegments(t *testing.T) {
	s := NewSegmenter(Settings{Enabled: true, Segment: 30 * time.Second, Window: 3}, 0)
	s.Start("audio/aac")
	for i := range 3 * maxWindowSegments {
		s.Chunk(adtsFrame(200, 0), true, stream.Media{Samples: 1024, Rate: 44100}, nil, entry(t, fmt.Sprintf("title %d", i)))
	}
	if snap := s.Snapshot(); len(snap.Listed()) != maxWindowSegments || len(snap.Segments) != 2*maxWindowSegments {
		t.Errorf("%d segments are listed and %d kept, want %d and twice as many", len(snap.Listed()), len(snap.Segments), maxWindowSegments)
	}
	feed(s, aacFrames(1300*12), 10, 44100, 1024)
	if snap := s.Snapshot(); len(snap.Listed()) != 4 || len(snap.Segments) != 9 {
		t.Errorf("later, %d segments are listed and %d kept, want 4 and 9", len(snap.Listed()), len(snap.Segments))
	}
}

// TestDiscontinuity checks that a stream that starts after another ended
// or replaced it starts with a discontinuity, and that the playlist
// counts discontinuities that scrolled out of it.
func TestDiscontinuity(t *testing.T) {
	s := NewSegmenter(fourSeconds, 0)
	s.Start("audio/aac")
	feed(s, aacFrames(172*2), 172, 44100, 1024)
	s.End()
	s.Start("audio/aac")
	feed(s, aacFrames(172), 172, 44100, 1024)
	s.Start("audio/aac") // A stream replacing the running one.
	feed(s, aacFrames(172*3), 172, 44100, 1024)
	s.End()
	snap := s.Snapshot()
	var disc []uint64
	for _, seg := range snap.Segments {
		if seg.Discontinuity {
			disc = append(disc, seg.Seq)
		}
	}
	if fmt.Sprint(disc) != "[2 3]" {
		t.Fatalf("discontinuities at %v, want [2 3]", disc)
	}
	m := hlstest.CheckMedia(t, snap.AppendMedia(nil, segURI))
	// Listed: 2 to 5; 2's discontinuity is counted in the sequence.
	if m.Segments[0].DiscSeq != 1 || m.Segments[1].DiscSeq != 2 || !m.Segments[1].Discontinuity || m.Segments[2].DiscSeq != 2 {
		t.Errorf("discontinuity sequence numbers %+v", m.Segments)
	}
	if !strings.Contains(string(snap.AppendMedia(nil, segURI)), "#EXT-X-DISCONTINUITY-SEQUENCE:1\n") {
		t.Errorf("the playlist does not count the discontinuity that starts it")
	}
}

// TestRepackaged checks that a playlist never lists packed audio and fMP4
// together: when a stream packaged in the other way follows, the
// playlists stand still until its first segment is cut, then begin at
// that segment, while those before it can still be fetched.
func TestRepackaged(t *testing.T) {
	aac := func(s *Segmenter, segments int) {
		s.Start("audio/aac")
		feed(s, aacFrames(172*segments+30), 10, 44100, 1024)
	}
	opus := func(s *Segmenter, segments int) {
		s.Start("audio/ogg")
		oggOpus(s, 7, 2, 312, 200*segments+50)
	}
	for _, c := range []struct {
		name          string
		first, second func(*Segmenter, int)
		ext, codecs   string
	}{{"fMP4 to packed audio", opus, aac, "m4s", "Opus"}, {"packed audio to fMP4", aac, opus, "aac", "mp4a.40.2"}} {
		t.Run(c.name, func(t *testing.T) {
			set := fourSeconds
			set.Window, set.Part, set.Rewind = 5, time.Second, time.Minute
			s := NewSegmenter(set, 100)
			c.first(s, 3)
			s.End()
			views := map[string]func() *Snapshot{"playlist": s.Snapshot, "rewind playlist": func() *Snapshot { return s.Snapshot().Rewind() }}
			playlist := func(v *Snapshot) string { return string(v.AppendLowLatency(nil, segURI, partURI, false)) }
			before := map[string]string{}
			for name, view := range views {
				before[name] = playlist(view())
			}
			c.second(s, 0)
			for name, view := range views {
				if got := playlist(view()); got != before[name] {
					t.Errorf("the %s changed before the new stream had a segment:\n%s\nwas\n%s", name, got, before[name])
				}
				if v := view(); !v.Running || !v.Packaged || v.Ext != c.ext || v.Codecs != c.codecs {
					t.Errorf("the %s says running %t, packaged %t, %s and %s, want the old stream's format while it lists that", name, v.Running, v.Packaged, v.Ext, v.Codecs)
				}
			}
			next := s.Snapshot().Next
			c.second(s, 1)
			for name, view := range views {
				v := view()
				m := hlstest.CheckMedia(t, []byte(playlist(v)))
				if got := v.Listed()[0]; got.Seq < next || got.discSeq == 0 {
					t.Errorf("the %s begins at segment %d with discontinuity sequence %d, want %d or later, and more than 0", name, got.Seq, got.discSeq, next)
				}
				for _, seg := range v.Listed() {
					if (seg.Init == nil) != (v.Listed()[0].Init == nil) {
						t.Errorf("the %s mixes packed audio and fMP4: %+v", name, m.Segments)
					}
				}
				if len(m.Parts) == 0 {
					t.Errorf("the %s lists no parts of the new stream", name)
				}
				if v.Codecs == c.codecs {
					t.Errorf("the %s still gives the codec %s", name, v.Codecs)
				}
			}
			if s.Snapshot().Segment(100) == nil {
				t.Error("the old stream's segments can no longer be fetched")
			}
		})
	}
}

// TestOffAir checks that the segments of a stream that ended leave the
// playlist once they are as old as they are long, but not the rewind
// playlist, and that a stream that starts later does not bring them back.
func TestOffAir(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	set := fourSeconds
	set.Rewind = time.Minute
	s := NewSegmenter(set, 100)
	s.now = func() time.Time { return now }
	if s.Snapshot().OffAir(now) {
		t.Error("a mount that never had a stream has one that ended")
	}
	s.Start("audio/aac")
	feed(s, aacFrames(172*5), 172, 44100, 1024)
	if s.Snapshot().OffAir(now.Add(time.Hour)) {
		t.Error("a running stream is off the air")
	}
	s.End()
	// Four segments of 3.994 s are listed.
	if snap := s.Snapshot(); snap.OffAir(now.Add(15*time.Second)) || !snap.OffAir(now.Add(16*time.Second)) || snap.Rewind().OffAir(now.Add(time.Hour)) {
		t.Error("the playlist does not end after the 16 seconds it lists, or the rewind playlist ends")
	}
	now = now.Add(5 * time.Second)
	s.Start("audio/aac")
	feed(s, aacFrames(172), 172, 44100, 1024)
	s.End()
	if l := s.Snapshot().Listed(); len(l) != 4 || l[0].Seq != 102 {
		t.Fatalf("after a short break, the playlist lists %d segments from %d, want 4 from 102", len(l), l[0].Seq)
	}
	now = now.Add(time.Hour)
	s.Start("audio/aac")
	if l := s.Snapshot().Listed(); len(l) != 0 {
		t.Errorf("a new stream begins with %d segments of one that ended an hour ago", len(l))
	}
	feed(s, aacFrames(172+2), 172, 44100, 1024)
	if l := s.Snapshot().Listed(); len(l) != 1 || l[0].Seq != 106 {
		t.Errorf("the playlist lists %d segments, want only the new stream's", len(l))
	}
	if l := s.Snapshot().Rewind().Listed(); len(l) != 7 {
		t.Errorf("the rewind playlist lists %d segments, want all 7", len(l))
	}
}

// TestBoundary checks that where another encoder continues the stream,
// the segment being cut ends and the next follows a discontinuity, with
// timestamps that go on from the last segment's end.
func TestBoundary(t *testing.T) {
	s := NewSegmenter(fourSeconds, 0)
	s.Start("audio/aac")
	feed(s, aacFrames(172+50), 172, 44100, 1024)
	s.Boundary()
	feed(s, aacFrames(172), 172, 44100, 1024)
	s.End()
	segs := s.Snapshot().Segments
	if len(segs) != 3 {
		t.Fatalf("%d segments, want 3", len(segs))
	}
	if segs[0].Discontinuity || segs[1].Discontinuity || !segs[2].Discontinuity {
		t.Errorf("discontinuities %v %v %v, want only the third", segs[0].Discontinuity, segs[1].Discontinuity, segs[2].Discontinuity)
	}
	if want := (stream.Media{Samples: 50 * 1024, Rate: 44100}).Duration(); segs[1].Duration != want {
		t.Errorf("the segment cut at the boundary lasts %v, want %v", segs[1].Duration, want)
	}
	const start = 222 * 1024 * 90000 / 44100
	if got, _ := hlstest.Timestamp(t, segs[2].Data); got != start {
		t.Errorf("the segment after the boundary starts at %d, want %d", got, start)
	}
	// A boundary with nothing cut yet adds no discontinuity.
	s = NewSegmenter(fourSeconds, 0)
	s.Start("audio/aac")
	s.Boundary()
	feed(s, aacFrames(172), 172, 44100, 1024)
	s.End()
	if segs := s.Snapshot().Segments; len(segs) != 1 || segs[0].Discontinuity {
		t.Errorf("a boundary before any segment marked a discontinuity")
	}
}

// TestLoneFrame checks that a single frame left after a full segment
// ends that segment, however the stream goes on, so that no segment
// holds a single frame, which GStreamer does not recognize, and that
// every frame is still sent once and in order, in parts no longer than
// the part target.
func TestLoneFrame(t *testing.T) {
	mp3Frames := func(n int) [][]byte {
		out := make([][]byte, n)
		for i := range out {
			out[i] = mp3test.Frame(byte(i))
		}
		return out
	}
	one, two := entry(t, "One"), entry(t, "Two")
	for _, f := range []struct {
		ctype   string
		frames  func(int) [][]byte
		samples int64
		full    int // Frames in a full segment of 4 s.
	}{
		{"audio/aac", aacFrames, 1024, 172},
		{"audio/mpeg", mp3Frames, 1152, 153},
	} {
		for _, then := range []string{"end", "start", "boundary", "metadata"} {
			for _, left := range []int{1, 2} {
				for _, per := range []int{1, 7, 1000} {
					t.Run(fmt.Sprintf("%s/%s/%d left/%d per chunk", f.ctype, then, left, per), func(t *testing.T) {
						set := lowLatency
						set.Window = 10
						s := NewSegmenter(set, 0)
						write := func(frames [][]byte, md *meta.Block) {
							for len(frames) > 0 {
								n := min(per, len(frames))
								s.Chunk(bytes.Join(frames[:n], nil), true, stream.Media{Samples: f.samples * int64(n), Rate: 44100}, nil, md)
								frames = frames[n:]
							}
						}
						first, second := f.frames(2*f.full+left), f.frames(f.full+10)
						s.Start(f.ctype)
						write(first, one)
						md := one
						switch then {
						case "end":
							s.End()
							s.Start(f.ctype)
						case "start":
							s.Start(f.ctype)
						case "boundary":
							s.Boundary()
						case "metadata":
							md = two
						}
						write(second, md)
						s.End()

						want := []int{f.full, f.full + 1, f.full, 10}
						disc := 2
						if left == 2 {
							want, disc = []int{f.full, f.full, 2, f.full, 10}, 3
						}
						snap := s.Snapshot()
						if len(snap.Segments) != len(want) {
							t.Fatalf("%d segments, want %d", len(snap.Segments), len(want))
						}
						var all []byte
						var samples int64
						for i, seg := range snap.Segments {
							ts, rest := hlstest.Timestamp(t, seg.Data)
							if w := uint64(samples * 90000 / 44100); ts != w {
								t.Errorf("segment %d has timestamp %d, want %d", i, ts, w)
							}
							_, audio := hlstest.Metadata(t, rest)
							all = append(all, audio...)
							samples += int64(want[i]) * f.samples
							if d := (stream.Media{Samples: int64(want[i]) * f.samples, Rate: 44100}).Duration(); seg.Duration != d {
								t.Errorf("segment %d lasts %v, want %v, %d frames", i, seg.Duration, d, want[i])
							}
							if w := i == disc && then != "metadata"; seg.Discontinuity != w {
								t.Errorf("segment %d follows a discontinuity: %t, want %t", i, seg.Discontinuity, w)
							}
							song := "One"
							if i >= disc && then == "metadata" {
								song = "Two"
							}
							if seg.Song != song {
								t.Errorf("segment %d has the song %q, want %q", i, seg.Song, song)
							}
							for _, g := range snap.Parts {
								if g.Seq != seg.Seq {
									continue
								}
								checkPartDurations(t, g, time.Second)
								var joined []byte
								for _, p := range g.Parts {
									_, part := hlstest.Timestamp(t, served(p))
									joined = append(joined, part...)
								}
								if !bytes.Equal(joined, rest) {
									t.Errorf("the parts of segment %d do not hold its metadata and audio", i)
								}
							}
						}
						if !bytes.Equal(all, append(bytes.Join(first, nil), bytes.Join(second, nil)...)) {
							t.Error("the segments' audio is not the frames written, each once and in order")
						}
						if m := hlstest.CheckMedia(t, snap.AppendMedia(nil, segURI)); m.Target != 4 {
							t.Errorf("target duration %d, want 4", m.Target)
						}
					})
				}
			}
		}
	}
}

// TestLongFrames checks that frames longer than half a segment do not
// share one: the frame held after a full segment begins the next, and
// the frame after it must fit there as well.
func TestLongFrames(t *testing.T) {
	s := NewSegmenter(Settings{Enabled: true, Segment: time.Second, Window: 10}, 0)
	s.Start("audio/aac")
	// Four raw data blocks of 1024 samples at 7350 Hz last 557 ms.
	for range 6 {
		s.Chunk([]byte{0xFF, 0xF1, 0x30, 0x30, 0x00, 0xFF, 0xFF}, true, stream.Media{}, nil, nil)
	}
	segs := s.Snapshot().Segments
	if len(segs) != 4 {
		t.Fatalf("%d segments, want one for each frame that two others follow", len(segs))
	}
	for _, seg := range segs {
		if seg.Duration > time.Second {
			t.Errorf("segment %d lasts %v, more than the segment length of 1s", seg.Seq, seg.Duration)
		}
	}
}

// TestFullSegmentHeld checks that a full segment is published once two
// frames follow it, and that turning segmenting off drops a frame held
// after it.
func TestFullSegmentHeld(t *testing.T) {
	s := NewSegmenter(fourSeconds, 0)
	s.Start("audio/aac")
	feed(s, aacFrames(173), 1, 44100, 1024)
	if n := len(s.Snapshot().Segments); n != 0 {
		t.Errorf("%d segments after a full one and a frame, want none yet", n)
	}
	feed(s, aacFrames(1), 1, 44100, 1024)
	if n := len(s.Snapshot().Segments); n != 1 {
		t.Errorf("%d segments after a full one and two frames, want 1", n)
	}
	feed(s, aacFrames(171), 1, 44100, 1024)
	s.SetSettings(Settings{})
	s.SetSettings(fourSeconds)
	feed(s, aacFrames(3), 1, 44100, 1024)
	s.End()
	segs := s.Snapshot().Segments
	if len(segs) != 1 {
		t.Fatalf("%d segments after turning segmenting off and on, want 1", len(segs))
	}
	if _, audio := hlstest.Timestamp(t, segs[0].Data); len(audio) != 3*200 {
		t.Errorf("the segment holds %d bytes of audio, want the 3 frames written since", len(audio))
	}
}

func segURI(dst []byte, seq uint64, ext string) []byte {
	return fmt.Appendf(dst, "%d.%s", seq, ext)
}

// stepClock returns a clock that starts at start and moves on by step
// each time it is read, as when each read is the arrival of one more
// frame of a source that sends in real time.
func stepClock(start time.Time, step time.Duration) func() time.Time {
	now := start
	return func() time.Time {
		now = now.Add(step)
		return now
	}
}

// frameTime is the length of an AAC frame of 1024 samples at 44.1 kHz.
const frameTime = time.Duration(1024 * int64(time.Second) / 44100)

func TestMediaPlaylist(t *testing.T) {
	s := NewSegmenter(fourSeconds, 1765000000)
	s.now = stepClock(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), frameTime)
	s.Start("audio/aac")
	feed(s, aacFrames(172*2+2), 1, 44100, 1024)
	got := string(s.Snapshot().AppendMedia(nil, segURI))
	want := "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:4\n#EXT-X-MEDIA-SEQUENCE:1765000000\n" +
		"#EXT-X-PROGRAM-DATE-TIME:2026-01-02T03:04:05.000Z\n#EXTINF:3.994,\n1765000000.aac\n" +
		"#EXT-X-PROGRAM-DATE-TIME:2026-01-02T03:04:08.994Z\n#EXTINF:3.994,\n1765000001.aac\n"
	if got != want {
		t.Errorf("playlist\n%s\nwant\n%s", got, want)
	}
	hlstest.CheckMedia(t, []byte(got))
	mv := s.Snapshot().AppendMultivariant(nil, "hls.m3u8?session=x")
	v := hlstest.CheckMultivariant(t, mv)
	// 172 frames of 200 bytes and the 73-byte tag in 3.994 s.
	if v.URI != "hls.m3u8?session=x" || v.Codecs != "mp4a.40.2" || v.Bandwidth != 69053 {
		t.Errorf("variant %+v", v)
	}
}

// TestNotPackaged checks that a stream Skywave cannot package is not
// segmented and says so, and that chunks a listener may not start at do
// not start a segment.
func TestNotPackaged(t *testing.T) {
	s := NewSegmenter(fourSeconds, 0)
	s.Start("application/ogg")
	vorbis := append([]byte("\x01vorbis"), make([]byte, 23)...)
	s.Chunk(oggtest.Page(1, 0, 2, 0, false, vorbis), false, stream.Media{}, nil, nil)
	snap := s.Snapshot()
	if snap.Packaged || !snap.Running || snap.StreamType != "Ogg Vorbis" || len(snap.Segments) != 0 {
		t.Errorf("snapshot %+v", snap)
	}
	s.Start("audio/aac")
	s.Chunk(adtsFrame(200, 0), false, stream.Media{Samples: 1024, Rate: 44100}, nil, nil)
	s.End()
	if n := len(s.Snapshot().Segments); n != 0 {
		t.Errorf("a chunk a listener may not start at started a segment")
	}
}

func TestSettings(t *testing.T) {
	s := NewSegmenter(fourSeconds, 0)
	s.Start("audio/aac")
	feed(s, aacFrames(172*3), 172, 44100, 1024)
	s.SetSettings(Settings{Enabled: true, Segment: 2 * time.Second, Window: 3})
	feed(s, aacFrames(87*2), 1, 44100, 1024)
	snap := s.Snapshot()
	last := snap.Segments[len(snap.Segments)-1]
	if last.Duration > 2*time.Second || snap.Target != 4 {
		t.Errorf("after a shorter segment length: last segment %v, target %d; want at most 2s and 4 while 4 s segments are listed", last.Duration, snap.Target)
	}
	s.SetSettings(Settings{Segment: 4 * time.Second, Window: 3})
	feed(s, aacFrames(172*2), 1, 44100, 1024)
	if snap := s.Snapshot(); snap.Enabled || len(snap.Segments) != 0 {
		t.Errorf("turned off, the segmenter kept %d segments", len(snap.Segments))
	}
}

// TestTap checks that a Segmenter set as an Output's tap receives what
// the Output publishes.
func TestTap(t *testing.T) {
	out := stream.NewOutput(1<<20, 1024, 0)
	s := NewSegmenter(fourSeconds, 0)
	out.SetTap(s)
	f := out.Start("audio/aac")
	for _, fr := range aacFrames(172 * 2) {
		f.WriteMedia(fr, true, stream.Media{Samples: 1024, Rate: 44100})
	}
	f.Close(nil)
	snap := s.Snapshot()
	if len(snap.Segments) != 2 || snap.Running {
		t.Errorf("%d segments, running %v; want 2, not running", len(snap.Segments), snap.Running)
	}
}

// FuzzChunk feeds a segmenter chunks of arbitrary bytes, as a source
// that sends anything could, and checks that it does not panic, that
// every segment and part starts with its timestamp, that a segment lasts
// at most one frame more than the segment length, and a part at most the
// part length or one frame, and that the playlist follows the rules, so
// that its part target covers a part of one long frame.
func FuzzChunk(f *testing.F) {
	var aac, mp3 []byte
	for i := range 60 {
		aac = append(aac, adtsFrame(150, byte(i))...)
		mp3 = append(mp3, mp3test.Frame(byte(i))...)
	}
	f.Add(byte(0), byte(7), aac)
	f.Add(byte(1), byte(3), mp3)
	f.Add(byte(0), byte(1), []byte{0xFF, 0xF1, 0x50, 0x80, 0x00, 0x1F, 0xFC})
	f.Add(byte(1), byte(0), []byte{0xFF, 0xFB, 0x90})
	// Frames of three raw data blocks at 7350 Hz last 418 ms, so two fill
	// a segment, and the third is left alone after it.
	f.Add(byte(0), byte(6), bytes.Repeat([]byte{0xFF, 0xF1, 0x30, 0x30, 0x00, 0xFF, 0xFE}, 3))
	f.Add(byte(0), byte(2), append([]byte("ID3\x04\x00\x00\x00\x00\x00\x05abcde"), aac...))
	f.Fuzz(func(t *testing.T, kind, split byte, data []byte) {
		contentType := "audio/aac"
		if kind%2 == 1 {
			contentType = "audio/mpeg"
		}
		s := NewSegmenter(Settings{Enabled: true, Segment: time.Second, Window: 3, Part: 300 * time.Millisecond}, 0)
		s.Start(contentType)
		step := int(split)%500 + 1
		var longest time.Duration
		for len(data) > 0 {
			n := min(step, len(data))
			longest = max(longest, longestFrame(contentType, data[:n]))
			s.Chunk(data[:n], true, stream.Media{}, nil, nil)
			data = data[n:]
		}
		s.End()
		for _, seg := range s.Snapshot().Segments {
			hlstest.Timestamp(t, seg.Data)
			if seg.Duration > time.Second+longest {
				t.Fatalf("segment %d lasts %v, with frames of at most %v", seg.Seq, seg.Duration, longest)
			}
		}
		for _, g := range s.Snapshot().Parts {
			for _, p := range g.Parts {
				hlstest.Timestamp(t, served(p))
				if p.Duration > max(300*time.Millisecond, longest) {
					t.Fatalf("part %d.%d lasts %v, with frames of at most %v", p.Seq, p.Index, p.Duration, longest)
				}
			}
		}
		hlstest.CheckMedia(t, s.Snapshot().AppendLowLatency(nil, segURI, partURI, false))
	})
}

// longestFrame returns how long the longest of the whole frames at the
// start of chunk, packed audio of contentType, lasts.
func longestFrame(contentType string, chunk []byte) time.Duration {
	parse := packagingFor(contentType).parse
	var longest time.Duration
	for len(chunk) > 0 {
		h, st := parse(chunk)
		if st != codec.Valid || h.Length <= 0 || h.Length > len(chunk) || h.SampleRate <= 0 {
			break
		}
		longest = max(longest, stream.Media{Samples: int64(h.Samples), Rate: h.SampleRate}.Duration())
		chunk = chunk[h.Length:]
	}
	return longest
}
