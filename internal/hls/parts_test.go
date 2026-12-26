// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package hls

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/codec/flac/flactest"
	"github.com/xogium/skywave/internal/codec/mp3/mp3test"
	"github.com/xogium/skywave/internal/hls/hlstest"
	"github.com/xogium/skywave/internal/stream"
)

// lowLatency cuts 4 s segments in parts of at most 1 s.
var lowLatency = Settings{Enabled: true, Segment: 4 * time.Second, Window: 3, Part: time.Second}

// served returns p as listeners receive it.
func served(p *Part) []byte { return slices.Concat(p.Head, p.Body) }

// checkPartDurations fails t unless every part of g lasts at most the
// part target, every part but the last at least 85% of it
// (draft-pantos-hls-rfc8216bis section 4.4.4.9), and the parts the
// whole segment.
func checkPartDurations(t *testing.T, g PartGroup, target time.Duration) {
	t.Helper()
	var sum time.Duration
	for i, p := range g.Parts {
		if p.Seq != g.Seq || p.Index != i {
			t.Errorf("part %d of segment %d is numbered %d.%d", i, g.Seq, p.Seq, p.Index)
		}
		if p.Duration > target || (i < len(g.Parts)-1 && p.Duration < target*85/100) {
			t.Errorf("part %d.%d lasts %v, with a part target of %v", g.Seq, i, p.Duration, target)
		}
		sum += p.Duration
	}
	if diff := (sum - g.Duration).Abs(); diff > time.Duration(len(g.Parts))*time.Microsecond {
		t.Errorf("the parts of segment %d last %v, the segment %v", g.Seq, sum, g.Duration)
	}
}

// TestPackedParts checks that the parts of packed audio segments hold
// whole frames, each starting with the timestamp of its first sample,
// the first with the segment's metadata, and together hold exactly the
// segment's audio, whatever the chunk sizes.
func TestPackedParts(t *testing.T) {
	for _, per := range []int{1, 5, 60} {
		t.Run(fmt.Sprint(per), func(t *testing.T) {
			s := NewSegmenter(lowLatency, 0)
			s.Start("audio/aac")
			md := entry(t, "A - One", "artist", "A", "title", "One")
			frames := aacFrames(172*3 + 20)
			for len(frames) > 0 {
				n := min(per, len(frames))
				var chunk []byte
				for _, f := range frames[:n] {
					chunk = append(chunk, f...)
				}
				s.Chunk(chunk, true, stream.Media{Samples: 1024 * int64(n), Rate: 44100}, nil, md)
				frames = frames[n:]
			}
			snap := s.Snapshot()
			if snap.PartTarget != time.Second || len(snap.Segments) != 3 || len(snap.Parts) != 3 || snap.Next != 3 {
				t.Fatalf("part target %v, %d segments, %d part groups, next %d", snap.PartTarget, len(snap.Segments), len(snap.Parts), snap.Next)
			}
			// 43 frames of 1024 samples fit in 1 s at 44.1 kHz, so each
			// segment of 172 frames has four parts of 43.
			var samples int64
			for i, g := range snap.Parts {
				seg := snap.Segments[i]
				if g.Seq != seg.Seq || len(g.Parts) != 4 {
					t.Fatalf("part group %d is of segment %d with %d parts, want %d with 4", i, g.Seq, len(g.Parts), seg.Seq)
				}
				checkPartDurations(t, g, time.Second)
				_, segRest := hlstest.Timestamp(t, seg.Data)
				var joined []byte
				for j, p := range g.Parts {
					ts, rest := hlstest.Timestamp(t, served(p))
					if want := uint64(samples * 90000 / 44100); ts != want {
						t.Errorf("part %d.%d has timestamp %d, want %d", i, j, ts, want)
					}
					if j == 0 {
						tags, audio := hlstest.Metadata(t, rest)
						if tags["TIT2"] != "One" || len(audio) != 43*200 {
							t.Errorf("part %d.0 has the tags %q and %d bytes of audio", i, tags, len(audio))
						}
					} else if rest[0] != 0xFF || len(rest) != 43*200 {
						t.Errorf("part %d.%d holds %d bytes not starting with a frame", i, j, len(rest))
					}
					joined = append(joined, rest...)
					samples += 43 * 1024
				}
				if !bytes.Equal(joined, segRest) {
					t.Errorf("the parts of segment %d do not hold the segment's metadata and audio", i)
				}
			}
			// The fourth segment is being cut: its first part is done, the
			// rest of its 20 frames are not a part yet.
			if len(snap.Current) != 0 && per == 1 {
				t.Errorf("%d parts of the segment being cut, want none", len(snap.Current))
			}
			s.End()
			snap = s.Snapshot()
			if g := snap.Parts[len(snap.Parts)-1]; g.Seq != 3 || len(g.Parts) != 1 || len(served(g.Parts[0])) < 20*200 {
				t.Errorf("the last segment's parts %+v", g)
			}
		})
	}
}

// TestMP3Parts checks parts of MP3: 2 s segments of 76 frames in parts
// of at most 500 ms, 19 frames each.
func TestMP3Parts(t *testing.T) {
	s := NewSegmenter(Settings{Enabled: true, Segment: 2 * time.Second, Window: 3, Part: 500 * time.Millisecond}, 0)
	s.Start("audio/mpeg")
	var frames [][]byte
	for i := range 160 {
		frames = append(frames, mp3test.Frame(byte(i)))
	}
	feed(s, frames, 3, 44100, 1152)
	snap := s.Snapshot()
	for _, g := range snap.Parts {
		checkPartDurations(t, g, 500*time.Millisecond)
		if len(g.Parts) != 4 {
			t.Errorf("segment %d has %d parts, want 4", g.Seq, len(g.Parts))
		}
		for _, p := range g.Parts {
			if _, audio := hlstest.Timestamp(t, served(p)); len(audio) != 19*417 {
				t.Errorf("part %d.%d holds %d bytes, want 19 frames", p.Seq, p.Index, len(audio))
			}
		}
	}
}

// TestFMP4Parts checks that the parts of an fMP4 segment are movie
// fragments of their own, each decoding where the one before ends, the
// first at the segment's decode time.
func TestFMP4Parts(t *testing.T) {
	s := NewSegmenter(lowLatency, 0)
	s.Start("audio/ogg")
	oggOpus(s, 7, 2, 312, 450)
	s.End()
	snap := s.Snapshot()
	if len(snap.Parts) != 3 {
		t.Fatalf("%d part groups, want 3", len(snap.Parts))
	}
	// Segments of 200 packets of 20 ms, in parts of 50; the last segment
	// has 50 packets.
	var decode uint64
	for i, g := range snap.Parts {
		checkPartDurations(t, g, time.Second)
		tfdt := findBox(t, snap.Segments[i].Data, "moof", "traf", "tfdt")
		if got := binary.BigEndian.Uint64(tfdt[4:]); got != decode {
			t.Errorf("segment %d decodes at %d, want %d", i, got, decode)
		}
		for j, p := range g.Parts {
			tfdt := findBox(t, served(p), "moof", "traf", "tfdt")
			if got := binary.BigEndian.Uint64(tfdt[4:]); got != decode {
				t.Errorf("part %d.%d decodes at %d, want %d", i, j, got, decode)
			}
			trun := findBox(t, served(p), "moof", "traf", "trun")
			n := binary.BigEndian.Uint32(trun[4:])
			if n != 50 {
				t.Errorf("part %d.%d holds %d samples, want 50", i, j, n)
			}
			decode += uint64(n) * 960
		}
	}
}

// TestFLACParts checks that FLAC parts end on frames: 43 frames of 4096
// samples make a segment, 10 a part.
func TestFLACParts(t *testing.T) {
	s := NewSegmenter(lowLatency, 0)
	s.Start("audio/flac")
	setup := stream.NewSetup([]byte("fLaC"), flactest.StreamInfo(true))
	for _, f := range flacFrames(90) {
		s.Chunk(f, true, stream.Media{}, setup, nil)
	}
	snap := s.Snapshot()
	for _, g := range snap.Parts {
		checkPartDurations(t, g, time.Second)
		var counts []string
		for _, p := range g.Parts {
			trun := findBox(t, served(p), "moof", "traf", "trun")
			counts = append(counts, fmt.Sprint(binary.BigEndian.Uint32(trun[4:])))
		}
		if got := strings.Join(counts, " "); got != "10 10 10 10 3" {
			t.Errorf("segment %d's parts hold %s frames, want 10 10 10 10 3", g.Seq, got)
		}
	}
}

// TestPartTargetOfLongFrames checks that frames longer than hls_part are
// parts of their own, and that the part target and the hold back grow to
// cover them while they are kept, and no longer.
func TestPartTargetOfLongFrames(t *testing.T) {
	set := lowLatency
	set.Part = 300 * time.Millisecond
	s := NewSegmenter(set, 0)
	s.Start("audio/aac")
	// Three raw data blocks of 1024 samples at 7350 Hz last 417.96 ms.
	long := []byte{0xFF, 0xF1, 0x30, 0x30, 0x00, 0xFF, 0xFE}
	check := func(target float64) {
		t.Helper()
		m := hlstest.CheckMedia(t, s.Snapshot().AppendLowLatency(nil, segURI, partURI, false))
		if m.PartTarget != target {
			t.Errorf("part target %v, want %v", m.PartTarget, target)
		}
	}
	check(0.3)
	for range 3 {
		s.Chunk(long, true, stream.Media{}, nil, nil)
	}
	if snap := s.Snapshot(); len(snap.Current) != 2 {
		t.Fatalf("%d current parts, want one for each frame that another follows", len(snap.Current))
	}
	check(0.418)
	s.End()
	check(0.418)
	// Ordinary frames, until the long parts are no longer kept.
	s.Start("audio/aac")
	feed(s, aacFrames(172*8), 10, 44100, 1024)
	check(0.3)
}

// TestLowLatencyPlaylist checks the playlist of a live mount with parts:
// the parts of the segments near its end and of the segment being cut,
// the hint for the next part, and that it follows the draft's rules.
func TestLowLatencyPlaylist(t *testing.T) {
	s := NewSegmenter(lowLatency, 0)
	s.now = stepClock(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), frameTime)
	s.Start("audio/aac")
	// Five segments and two parts of the sixth.
	feed(s, aacFrames(172*5+43*2+5), 1, 44100, 1024)
	snap := s.Snapshot()
	m := hlstest.CheckMedia(t, snap.AppendLowLatency(nil, segURI, partURI, false))
	if !m.CanBlock || m.PartTarget != 1 || m.PartHoldBack != 3 {
		t.Errorf("server control %v, part hold back %v, part target %v", m.CanBlock, m.PartHoldBack, m.PartTarget)
	}
	// Segments 2, 3 and 4 are listed, and all end within 12 s of the
	// end, so they list their parts, then come the two parts of segment
	// 5.
	var uris []string
	for _, p := range m.Parts {
		uris = append(uris, p.URI)
	}
	want := "2.0.aac 2.1.aac 2.2.aac 2.3.aac 3.0.aac 3.1.aac 3.2.aac 3.3.aac 4.0.aac 4.1.aac 4.2.aac 4.3.aac 5.0.aac 5.1.aac"
	if got := strings.Join(uris, " "); got != want || m.Hint != "5.2.aac" {
		t.Errorf("parts %s and hint %s, want %s and 5.2.aac", got, m.Hint, want)
	}
	// The playlist without parts is unchanged.
	if strings.Contains(string(snap.AppendMedia(nil, segURI)), "PART") {
		t.Error("AppendMedia lists parts")
	}
	// A mount without parts has no low-latency tags.
	off := NewSegmenter(fourSeconds, 0)
	off.Start("audio/aac")
	feed(off, aacFrames(400), 1, 44100, 1024)
	if b := off.Snapshot().AppendLowLatency(nil, segURI, partURI, false); bytes.Contains(b, []byte("PART")) || bytes.Contains(b, []byte("SERVER-CONTROL")) {
		t.Errorf("a mount without parts has low-latency tags:\n%s", b)
	}
	// Once the stream ends, no part is hinted.
	s.End()
	if m := hlstest.CheckMedia(t, s.Snapshot().AppendLowLatency(nil, segURI, partURI, false)); m.Hint != "" {
		t.Errorf("a stream that ended hints at %s", m.Hint)
	}
}

// TestLowLatencyFMP4Playlist checks that the tags of a segment being cut
// that is the first after a discontinuity, with a new initialization
// segment, come before its first part.
func TestLowLatencyFMP4Playlist(t *testing.T) {
	s := NewSegmenter(lowLatency, 0)
	s.Start("audio/ogg")
	oggOpus(s, 7, 2, 312, 400)
	// A new link with another configuration.
	oggOpus(s, 8, 1, 0, 60)
	snap := s.Snapshot()
	body := snap.AppendLowLatency(nil, segURI, partURI, false)
	m := hlstest.CheckMedia(t, body)
	if len(snap.Current) != 1 || m.Version != 6 {
		t.Fatalf("%d current parts, version %d:\n%s", len(snap.Current), m.Version, body)
	}
	tail := string(body[bytes.LastIndex(body, []byte("#EXTINF")):])
	if !strings.Contains(tail, "#EXT-X-DISCONTINUITY\n#EXT-X-MAP:URI=") || strings.Index(tail, "#EXT-X-MAP") > strings.Index(tail, "#EXT-X-PART:") {
		t.Errorf("the segment being cut lacks its discontinuity and map before its first part:\n%s", body)
	}
}

// TestHasPart checks the parts a blocking playlist reload waits for.
func TestHasPart(t *testing.T) {
	s := NewSegmenter(lowLatency, 0)
	s.Start("audio/aac")
	feed(s, aacFrames(172+43+1), 1, 44100, 1024)
	snap := s.Snapshot()
	for _, c := range []struct {
		seq   uint64
		index int
		want  bool
	}{
		{0, 0, true}, {0, 3, true},
		// Past the last part of segment 0 is the first of segment 1.
		// However far past.
		{0, 4, true}, {0, 9, true}, {1, 0, true}, {1, 1, false},
		{2, 0, false},
	} {
		if got := snap.HasPart(c.seq, c.index); got != c.want {
			t.Errorf("HasPart(%d, %d) = %v, want %v", c.seq, c.index, got, c.want)
		}
	}
	if p := snap.Part(1, 0); p == nil || p.Seq != 1 {
		t.Errorf("Part(1, 0) = %+v", p)
	}
	if snap.Part(1, 1) != nil || snap.Part(0, -1) != nil || snap.Part(9, 0) != nil {
		t.Error("Part returned a part that does not exist")
	}
}

// TestChanged checks that a snapshot's Changed channel is closed when a
// part is cut, and not before.
func TestChanged(t *testing.T) {
	s := NewSegmenter(lowLatency, 0)
	s.Start("audio/aac")
	feed(s, aacFrames(2), 1, 44100, 1024)
	snap := s.Snapshot()
	feed(s, aacFrames(40), 1, 44100, 1024)
	select {
	case <-snap.Changed():
		t.Fatal("Changed closed before a part was cut")
	default:
	}
	feed(s, aacFrames(2), 1, 44100, 1024)
	select {
	case <-snap.Changed():
	default:
		t.Fatal("Changed is still open after a part was cut")
	}
	if len(s.Snapshot().Current) != 1 {
		t.Errorf("%d current parts, want 1", len(s.Snapshot().Current))
	}
}

// TestPartsTrimmed checks that the parts of segments that ended more
// than six target durations ago are dropped, and that turning parts off
// drops them all.
func TestPartsTrimmed(t *testing.T) {
	s := NewSegmenter(lowLatency, 0)
	s.Start("audio/aac")
	feed(s, aacFrames(172*20), 10, 44100, 1024)
	snap := s.Snapshot()
	// Segment 19 is not cut until audio after it arrives. Six target
	// durations of 4 s hold six segments of 3.994 s and a seventh that
	// starts within them.
	if n := len(snap.Parts); n != 7 || snap.Parts[n-1].Seq != 18 {
		t.Errorf("%d part groups kept, the last of segment %d; want 7, the last of 18", n, snap.Parts[n-1].Seq)
	}
	off := lowLatency
	off.Part = 0
	s.SetSettings(off)
	feed(s, aacFrames(200), 10, 44100, 1024)
	if snap := s.Snapshot(); len(snap.Parts) != 0 || len(snap.Current) != 0 || snap.PartTarget != 0 {
		t.Errorf("parts kept after they were turned off: %d groups, %d current, target %v", len(snap.Parts), len(snap.Current), snap.PartTarget)
	}
}

func partURI(dst []byte, seq uint64, index int, ext string) []byte {
	return fmt.Appendf(dst, "%d.%d.%s", seq, index, ext)
}

// TestPartSettingChanges checks that when hls_part changes while a
// segment is being cut, that segment gets no parts, parts of the old
// length are dropped, and the next segment is cut in parts of the new
// length.
func TestPartSettingChanges(t *testing.T) {
	for _, part := range []time.Duration{0, 500 * time.Millisecond} {
		t.Run(part.String(), func(t *testing.T) {
			start := lowLatency
			start.Part = part
			s := NewSegmenter(start, 0)
			s.Start("audio/aac")
			feed(s, aacFrames(172+60), 1, 44100, 1024)
			s.SetSettings(lowLatency)
			if snap := s.Snapshot(); len(snap.Parts) != 0 || len(snap.Current) != 0 {
				t.Errorf("parts of another length kept: %d groups, %d current", len(snap.Parts), len(snap.Current))
			}
			feed(s, aacFrames(172+50), 1, 44100, 1024)
			// Segment 1 ended without parts; segment 2, being cut, has
			// two of 43 frames.
			snap := s.Snapshot()
			if len(snap.Parts) != 0 || len(snap.Current) != 2 || snap.Current[0].Seq != 2 {
				t.Fatalf("%d part groups and %d current parts, want none and 2 of segment 2", len(snap.Parts), len(snap.Current))
			}
			checkPartDurations(t, PartGroup{Seq: 2, Parts: snap.Current, Duration: 2 * snap.Current[0].Duration}, time.Second)
			hlstest.CheckMedia(t, snap.AppendLowLatency(nil, segURI, partURI, false))
		})
	}
}

// TestPartsShareSegment checks that the parts of packed audio are what they
// would be if each were put together from the frames of its own, that those
// of a cut segment lie within its bytes instead of holding a copy, and that
// a snapshot's parts stay as they are while more audio arrives and its
// segment is cut.
func TestPartsShareSegment(t *testing.T) {
	s := NewSegmenter(lowLatency, 0)
	s.Start("audio/aac")
	md := entry(t, "A - One", "artist", "A", "title", "One")
	const perPart, perSegment = 43, 172
	frames := aacFrames(5 * perSegment)
	want := func(part int) []byte {
		at := stream.Media{Samples: int64(part) * perPart * 1024, Rate: 44100}.Duration()
		b := timestampTag(nil, at)
		if part%4 == 0 {
			b = metadataTag(b, md)
		}
		for i := part * perPart; i < (part+1)*perPart; i++ {
			b = append(b, frames[i]...)
		}
		return b
	}
	check := func(when string, p *Part) {
		t.Helper()
		if n := int(p.Seq)*4 + p.Index; !bytes.Equal(served(p), want(n)) { //nolint:gosec // There are five segments.
			t.Errorf("%s, part %d.%d is not made of its own frames", when, p.Seq, p.Index)
		}
	}
	early := make(map[*Part][]byte)
	var readers sync.WaitGroup
	for _, frame := range frames {
		s.Chunk(frame, true, stream.Media{Samples: 1024, Rate: 44100}, nil, md)
		for _, p := range s.Snapshot().Current {
			if early[p] != nil {
				continue
			}
			check("while its segment is cut", p)
			early[p] = served(p)
			// A slow listener reads while the segment grows.
			readers.Go(func() {
				for range 20 {
					_ = served(p)
					time.Sleep(time.Millisecond)
				}
			})
		}
	}
	readers.Wait()
	for p, before := range early {
		if !bytes.Equal(served(p), before) {
			t.Errorf("part %d.%d changed after it was published", p.Seq, p.Index)
		}
	}
	snap := s.Snapshot()
	if len(snap.Parts) == 0 {
		t.Fatal("no cut segment keeps its parts")
	}
	for _, g := range snap.Parts {
		data := snap.Segment(g.Seq).Data
		for _, p := range g.Parts {
			check("in a cut segment", p)
			if &p.Body[0] != &data[p.at] || cap(p.Body) != len(p.Body) {
				t.Errorf("part %d.%d holds a copy of its segment's bytes", p.Seq, p.Index)
			}
		}
	}
}
