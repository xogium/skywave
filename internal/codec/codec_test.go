// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package codec

import (
	"bytes"
	"slices"
	"testing"
)

// toy parses a format whose header is 0xAA, a length byte of at least 3
// and a key byte; "ID3" tags are recognized as in MP3 streams.
func toy(b []byte) (Header, Status) {
	if len(b) > 0 && b[0] == 'I' {
		return ID3v2(b)
	}
	if len(b) == 0 {
		return Header{}, Short
	}
	if b[0] != 0xAA {
		return Header{}, Invalid
	}
	if len(b) < 3 {
		return Header{}, Short
	}
	if b[1] < 3 {
		return Header{}, Invalid
	}
	return Header{Length: int(b[1]), Samples: 10, SampleRate: 1000, Key: uint32(b[2])}, Valid
}

// frame returns a toy frame of length n with key k.
func frame(n, k byte) []byte {
	f := bytes.Repeat([]byte{0x55}, int(n))
	f[0], f[1], f[2] = 0xAA, n, k
	return f
}

func cat(parts ...[]byte) []byte { return bytes.Join(parts, nil) }

// splitAll feeds stream to a splitter in pieces of at most step bytes,
// as a source connection would, and returns the forwarded bytes and
// each forwarded run's length.
func splitAll(t *testing.T, s *Splitter, stream []byte, step int) (out []byte, runs []int) {
	t.Helper()
	var pending []byte
	for len(stream) > 0 || len(pending) > 0 {
		take := min(step, len(stream))
		pending = append(pending, stream[:take]...)
		stream = stream[take:]
		for {
			skip, n := s.Split(pending)
			if skip < 0 || n < 0 || skip+n > len(pending) {
				t.Fatalf("Split returned skip=%d n=%d for %d bytes", skip, n, len(pending))
			}
			out = append(out, pending[skip:skip+n]...)
			if n > 0 {
				runs = append(runs, n)
			}
			pending = pending[skip+n:]
			if skip == 0 && n == 0 {
				break
			}
		}
		if take == 0 {
			break // End of stream: what is left is an incomplete frame.
		}
	}
	return out, runs
}

func TestSplitWholeFrames(t *testing.T) {
	// The last frame is not forwarded: no header after it shows that it
	// is whole.
	confirmed := cat(frame(5, 1), frame(7, 1), frame(4, 1))
	stream := cat(confirmed, frame(6, 1))
	for step := 1; step <= len(stream); step++ {
		out, _ := splitAll(t, NewSplitter(toy), stream, step)
		if !bytes.Equal(out, confirmed) {
			t.Errorf("step %d: forwarded %x, want every frame but the last", step, out)
		}
	}
}

// TestSplitTruncatedFrame checks that a frame that lost bytes is not
// forwarded joined to the start of the next one, however the stream
// arrives: it is dropped, and the frames after it are forwarded whole.
func TestSplitTruncatedFrame(t *testing.T) {
	good := cat(frame(5, 1), frame(5, 1), frame(5, 1))
	trunc := frame(9, 1)[:4] // A 9-byte frame that lost its last 5.
	next := frame(9, 1)
	stream := cat(good, trunc, next, good, good)
	for _, step := range []int{1, 4, 100} {
		s := NewSplitter(toy)
		out, _ := splitAll(t, s, stream, step)
		if bytes.Contains(out, cat(trunc, next[:5])) {
			t.Errorf("step %d: forwarded the truncated frame joined to the start of the next: %x", step, out)
		}
		if !bytes.HasPrefix(out, good) || !bytes.Contains(out, cat(good, good[:10])) {
			t.Errorf("step %d: forwarded %x, want the good frames around the damage", step, out)
		}
		if s.Lost == 0 {
			t.Errorf("step %d: the damage did not count as a loss of sync", step)
		}
	}
}

func TestSplitDropsIncompleteFinalFrame(t *testing.T) {
	whole := cat(frame(5, 1), frame(5, 1), frame(5, 1))
	out, _ := splitAll(t, NewSplitter(toy), cat(whole, frame(9, 1)[:6]), 4)
	if !bytes.Equal(out, whole) {
		t.Errorf("forwarded %x, want only the whole frames", out)
	}
}

func TestSplitNeedsConfirmation(t *testing.T) {
	// Two frames are not enough to trust the sync word.
	s := NewSplitter(toy)
	if skip, n := s.Split(cat(frame(5, 1), frame(5, 1))); skip != 0 || n != 0 {
		t.Errorf("Split forwarded %d bytes after skipping %d with only two frames", n, skip)
	}
	// A third frame with another key does not confirm it either.
	out, _ := splitAll(t, NewSplitter(toy), cat(frame(5, 1), frame(5, 1), frame(5, 2)), 100)
	if len(out) != 0 {
		t.Errorf("forwarded %x from frames whose keys differ", out)
	}
}

func TestSplitResyncs(t *testing.T) {
	good := cat(frame(5, 1), frame(5, 1), frame(5, 1))
	// A stray 0xAA in the garbage looks like a header but is not
	// followed by frames.
	garbage := []byte{0x01, 0xAA, 0x09, 0x01, 0x02, 0x03}
	stream := cat(garbage, good, garbage, good)
	s := NewSplitter(toy)
	out, _ := splitAll(t, s, stream, 3)
	// The last frame of each run has no header after it to show that it
	// is whole, so it is not forwarded; the first one is dropped with
	// the garbage after it.
	if want := cat(good[:10], good[:10]); !bytes.Equal(out, want) {
		t.Errorf("forwarded %x, want %x: both runs of good frames but their last", out, want)
	}
	if want := int64(2*len(garbage) + 5); s.Garbage != want {
		t.Errorf("Garbage = %d, want %d", s.Garbage, want)
	}
	if s.Lost != 1 {
		t.Errorf("Lost = %d, want 1", s.Lost)
	}
	if s.Unsynced() != 0 {
		t.Errorf("Unsynced = %d after a whole frame, want 0", s.Unsynced())
	}
}

func TestSplitKeyChange(t *testing.T) {
	// A stream may legitimately change parameters; the new ones are
	// trusted once confirmed.
	a := cat(frame(5, 1), frame(5, 1), frame(5, 1))
	b := cat(frame(6, 2), frame(6, 2), frame(6, 2))
	out, runs := splitAll(t, NewSplitter(toy), cat(a, b), 100)
	// The last frame has no header after it, so it is not forwarded.
	if want := cat(a, b[:12]); !bytes.Equal(out, want) {
		t.Errorf("forwarded %x, want both parts but the last frame", out)
	}
	if len(runs) != 2 || runs[0] != len(a) {
		t.Errorf("runs = %v; frames with different keys must not share a run", runs)
	}
}

func TestSplitSkipsID3(t *testing.T) {
	tag := cat([]byte("ID3\x04\x00\x00\x00\x00\x00\x14"), bytes.Repeat([]byte{0xAA, 5, 1}, 7)[:20])
	good := cat(frame(5, 1), frame(5, 1), frame(5, 1))
	for _, step := range []int{1, 4, 100} {
		s := NewSplitter(toy)
		out, _ := splitAll(t, s, cat(tag, good, tag, good), step)
		// A tag after a frame shows that the frame is whole; the last
		// frame has nothing after it.
		if want := cat(good, good[:10]); !bytes.Equal(out, want) {
			t.Errorf("step %d: forwarded %x, want the frames without the tags, but the last", step, out)
		}
		if s.Garbage != 0 || s.Lost != 0 {
			t.Errorf("step %d: Garbage = %d, Lost = %d; a tag is not garbage", step, s.Garbage, s.Lost)
		}
	}
}

func TestUnsyncedCountsGarbage(t *testing.T) {
	s := NewSplitter(toy)
	skip, n := s.Split(bytes.Repeat([]byte{0x01}, 100))
	if skip != 100 || n != 0 || s.Unsynced() != 100 {
		t.Errorf("Split = %d, %d with Unsynced %d; want all 100 bytes dropped as garbage", skip, n, s.Unsynced())
	}
}

// TestSkippedCountsTags checks that Skipped counts the bytes of tags
// dropped since the last frame, in whatever pieces they arrive, and
// starts again from zero at a frame.
func TestSkippedCountsTags(t *testing.T) {
	tag := cat([]byte("ID3\x04\x00\x00\x00\x00\x00\x14"), make([]byte, 20))
	good := cat(frame(5, 1), frame(5, 1), frame(5, 1))
	for _, step := range []int{1, 7, 100} {
		s := NewSplitter(toy)
		splitAll(t, s, cat(tag, tag), step)
		if got := s.Skipped(); got != int64(2*len(tag)) {
			t.Errorf("step %d: Skipped after two tags = %d, want %d", step, got, 2*len(tag))
		}
		splitAll(t, s, good, step)
		if got := s.Skipped(); got != 0 {
			t.Errorf("step %d: Skipped after frames = %d, want 0", step, got)
		}
	}
}

func TestID3v2(t *testing.T) {
	tests := []struct {
		name string
		in   string
		len  int
		st   Status
	}{
		{"v3", "ID3\x03\x00\x00\x00\x00\x01\x00", 10 + 128, Valid},
		{"v4 with footer", "ID3\x04\x00\x10\x00\x00\x00\x05", 10 + 5 + 10, Valid},
		{"v3 ignores the footer flag", "ID3\x03\x00\x10\x00\x00\x00\x05", 10 + 5, Valid},
		{"short", "ID3\x03\x00", 0, Short},
		{"prefix only", "I", 0, Short},
		{"not syncsafe", "ID3\x03\x00\x00\x80\x00\x00\x00", 0, Invalid},
		{"bad version", "ID3\xff\x00\x00\x00\x00\x00\x00", 0, Invalid},
		{"other", "IDX", 0, Invalid},
	}
	for _, tt := range tests {
		h, st := ID3v2([]byte(tt.in))
		if st != tt.st || (st == Valid && (h.Length != tt.len || !h.Skip)) {
			t.Errorf("%s: ID3v2 = %+v, %v; want length %d, %v", tt.name, h, st, tt.len, tt.st)
		}
	}
}

// sure is the toy format, except that a header byte of 0xBB marks a
// unit that proves itself.
func sure(b []byte) (Header, Status) {
	if len(b) > 0 && b[0] == 0xBB {
		if len(b) < 2 {
			return Header{}, Short
		}
		return Header{Length: int(b[1]), Sure: true, Key: 1}, Valid
	}
	return toy(b)
}

func TestSplitTrustsSureUnits(t *testing.T) {
	// One sure unit syncs the splitter at once, and a unit to drop may
	// follow it: here, an ID3v2 tag between it and the frames.
	sureUnit := []byte{0xBB, 4, 'x', 'x'}
	tag := []byte("ID3\x04\x00\x00\x00\x00\x00\x02xx")
	s := NewSplitter(sure)
	skip, n := s.Split(cat([]byte{1, 2}, sureUnit, tag, frame(5, 1)))
	if skip != 2 || n != 4 {
		t.Fatalf("Split = %d, %d; want 2, 4: the garbage dropped and the sure unit forwarded alone", skip, n)
	}
	if got := s.Units(); len(got) != 1 || got[0] != 4 {
		t.Errorf("Units = %v, want [4]", got)
	}
}

func TestSplitUnits(t *testing.T) {
	s := NewSplitter(toy)
	skip, n := s.Split(cat(frame(5, 1), frame(7, 1), frame(6, 1), frame(9, 1)[:4]))
	if skip != 0 || n != 18 {
		t.Fatalf("Split = %d, %d; want 0, 18", skip, n)
	}
	if got := s.Units(); len(got) != 3 || got[0] != 5 || got[1] != 7 || got[2] != 6 {
		t.Errorf("Units = %v, want [5 7 6]", got)
	}
}

func TestSplitMedia(t *testing.T) {
	s := NewSplitter(toy)
	// The last frame waits for a header after it, so the fifth one
	// lets the four before it through.
	stream := cat(frame(5, 1), frame(6, 1), frame(7, 1), frame(5, 1))
	skip, n := s.Split(cat(stream, frame(5, 1)))
	if skip != 0 || n != len(stream) {
		t.Fatalf("Split = %d, %d; want the four frames before the last", skip, n)
	}
	if samples, rate := s.Media(); samples != 40 || rate != 1000 {
		t.Errorf("Media = %d samples at %d Hz, want 40 at 1000", samples, rate)
	}
	if got := s.UnitSamples(); !slices.Equal(got, []int64{10, 10, 10, 10}) {
		t.Errorf("UnitSamples = %v, want 10 for each of the four frames", got)
	}
	// The next run counts only its own frames: the fifth frame, kept by
	// the caller, and one more, which the third lets through.
	skip, n = s.Split(cat(frame(5, 1), frame(5, 1), frame(5, 1)))
	if samples, _ := s.Media(); n != 10 || samples != 20 {
		t.Errorf("after a second run of %d bytes, skipping %d, Media gave %d samples, want 20", n, skip, samples)
	}
	if got := s.UnitSamples(); !slices.Equal(got, []int64{10, 10}) {
		t.Errorf("after a second run, UnitSamples = %v, want only its two frames", got)
	}
}
