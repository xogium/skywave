// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package flac

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/codectest"
	"github.com/xogium/skywave/internal/codec/flac/flactest"
)

func TestCRCs(t *testing.T) {
	// Published check values for "123456789": CRC-8 with polynomial 0x07
	// is 0xF4, and CRC-16 with polynomial 0x8005, unreflected and starting
	// at 0, is 0xFEE8.
	check := []byte("123456789")
	if got := crc8(check); got != 0xF4 {
		t.Errorf("crc8 = %#x, want 0xf4", got)
	}
	if got := flactest.CRC8(check); got != 0xF4 {
		t.Errorf("flactest.CRC8 = %#x, want 0xf4", got)
	}
	if got := crc16(check); got != 0xFEE8 {
		t.Errorf("crc16 = %#x, want 0xfee8", got)
	}
	if got := flactest.CRC16(check); got != 0xFEE8 {
		t.Errorf("flactest.CRC16 = %#x, want 0xfee8", got)
	}
}

func TestParseMetadata(t *testing.T) {
	for _, tt := range []struct {
		name string
		b    []byte
		want codec.Header
		st   codec.Status
	}{
		{"the marker", []byte("fLaC"), codec.Header{Length: 4, Sure: true}, codec.Valid},
		{"part of the marker", []byte("fLa"), codec.Header{}, codec.Short},
		{"a wrong marker", []byte("fLaX"), codec.Header{}, codec.Invalid},
		{"STREAMINFO", flactest.StreamInfo(false), codec.Header{Length: 38}, codec.Valid},
		{"a STREAMINFO of the wrong size", flactest.Block(0, false, make([]byte, 30)), codec.Header{}, codec.Invalid},
		{"a comment block", flactest.Block(4, false, []byte("comments")), codec.Header{Length: 12, Skip: true}, codec.Valid},
		{"a picture larger than any frame", flactest.Block(6, true, make([]byte, 300000)), codec.Header{Length: 300004, Skip: true}, codec.Valid},
		{"a block header cut short", []byte{4, 0}, codec.Header{}, codec.Short},
		{"an unknown block type", flactest.Block(9, false, nil), codec.Header{}, codec.Invalid},
		{"an ID3v2 tag", []byte("ID3\x04\x00\x00\x00\x00\x00\x02xx"), codec.Header{Length: 12, Skip: true}, codec.Valid},
	} {
		h, st := Parse(tt.b)
		if h != tt.want || st != tt.st {
			t.Errorf("%s: Parse = %+v, %v; want %+v, %v", tt.name, h, st, tt.want, tt.st)
		}
	}
}

func TestParseFrame(t *testing.T) {
	f := flactest.Frame(0, 300, 0x11)
	next := flactest.Frame(1, 300, 0x22)
	h, st := Parse(append(bytes.Clone(f), next...))
	want := codec.Header{Length: len(f), Sure: true, Samples: 4096, SampleRate: 44100, Channels: 2}
	if h != want || st != codec.Valid {
		t.Fatalf("Parse = %+v, %v; want %+v, Valid", h, st, want)
	}
	// Without the next frame's header, the end is unknown.
	for _, cut := range []int{2, 5, len(f), len(f) + 3} {
		if _, st := Parse(append(bytes.Clone(f), next...)[:cut]); st != codec.Short {
			t.Errorf("Parse of %d bytes = %v, want Short", cut, st)
		}
	}
	// A damaged frame has no end whose CRC-16 matches.
	damaged := append(bytes.Clone(f), next...)
	damaged[100] ^= 0x40
	if _, st := Parse(append(damaged, bytes.Repeat([]byte{0}, MaxFrame)...)); st != codec.Invalid {
		t.Errorf("a damaged frame parsed as %v, want Invalid", st)
	}
	// A damaged header fails its CRC-8.
	bad := append(bytes.Clone(f), next...)
	bad[2] = 0xCA
	if _, st := Parse(bad); st != codec.Invalid {
		t.Errorf("a header with a wrong CRC-8 parsed as %v, want Invalid", st)
	}
}

func TestParseHeaderFields(t *testing.T) {
	// headerWith returns a frame header with the given second to fourth
	// bytes, coded number and trailing fields, with its CRC-8.
	headerWith := func(b1, b2, b3 byte, rest ...byte) []byte {
		h := append([]byte{0xFF, b1, b2, b3}, rest...)
		return append(h, flactest.CRC8(h))
	}
	for _, tt := range []struct {
		name                    string
		h                       []byte
		samples, rate, channels int
		st                      codec.Status
	}{
		{"block size 192, 8 kHz, mono", headerWith(0xF8, 0x14, 0x08, 0), 192, 8000, 1, codec.Valid},
		{"block size from 8 bits, rate in kHz", headerWith(0xF8, 0x6C, 0x18, 0, 99, 22), 100, 22000, 2, codec.Valid},
		{"block size from 16 bits, rate in Hz", headerWith(0xF9, 0x7D, 0x58, 0xC2, 0x80, 0x01, 0x00, 0xAC, 0x44), 257, 44100, 6, codec.Valid},
		{"rate in tens of Hz, mid/side", headerWith(0xF8, 0x5E, 0xA8, 0, 0x12, 0x5C), 4608, 47000, 2, codec.Valid},
		{"block size code 0 is reserved", headerWith(0xF8, 0x09, 0x08, 0), 0, 0, 0, codec.Invalid},
		{"rate code 15 is invalid", headerWith(0xF8, 0x1F, 0x08, 0), 0, 0, 0, codec.Invalid},
		{"channel assignment 11 is reserved", headerWith(0xF8, 0x19, 0xB8, 0), 0, 0, 0, codec.Invalid},
		{"sample size code 3 is reserved", headerWith(0xF8, 0x19, 0x06, 0), 0, 0, 0, codec.Invalid},
		{"the reserved bit is set", headerWith(0xF8, 0x19, 0x09, 0), 0, 0, 0, codec.Invalid},
		{"a coded number with a bad continuation", headerWith(0xF8, 0x19, 0x08, 0xC2, 0x00), 0, 0, 0, codec.Invalid},
		{"a coded number starting with 0xFF", headerWith(0xF8, 0x19, 0x08, 0xFF), 0, 0, 0, codec.Invalid},
	} {
		h, st := parseHeader(tt.h)
		if st != tt.st || st == codec.Valid && (h.samples != tt.samples || h.sampleRate != tt.rate || h.channels != tt.channels || h.length != len(tt.h)) {
			t.Errorf("%s: parseHeader = %+v, %v", tt.name, h, st)
		}
	}
}

// stream returns a native FLAC stream: marker, STREAMINFO, a comment,
// a picture, then n frames.
func stream(n int) ([]byte, [][]byte) {
	b := []byte("fLaC")
	b = append(b, flactest.StreamInfo(false)...)
	b = append(b, flactest.Block(4, false, []byte("comment"))...)
	b = append(b, flactest.Block(6, true, bytes.Repeat([]byte{0xFF, 0xF8}, 500))...)
	var frames [][]byte
	for i := range n {
		f := flactest.Frame(byte(i), 200+i*7, byte(i))
		frames = append(frames, f)
		b = append(b, f...)
	}
	return b, frames
}

func TestStream(t *testing.T) {
	b, frames := stream(5)
	s := NewStream()
	sp := codec.NewSplitter(s.Parse)
	var roles []codec.Role
	var kept []byte
	for {
		skip, n := sp.Split(b)
		if skip == 0 && n == 0 {
			break
		}
		run := b[skip : skip+n]
		for _, l := range sp.Units() {
			unit := bytes.Clone(run[:l])
			run = run[l:]
			role, err := s.Next(unit)
			if err != nil {
				t.Fatal(err)
			}
			roles = append(roles, role)
			kept = append(kept, unit...)
		}
		b = b[skip+n:]
	}
	// The marker and STREAMINFO, marked as the last block, then every
	// frame but the last, whose end no next header confirms.
	want := append([]byte("fLaC"), flactest.StreamInfo(true)...)
	want = append(want, bytes.Join(frames[:4], nil)...)
	if !bytes.Equal(kept, want) {
		t.Errorf("kept %d bytes, want %d: the setup with STREAMINFO last, then the frames", len(kept), len(want))
	}
	wantRoles := []codec.Role{codec.SetupOnce, codec.SetupOnce, codec.Join, codec.Join, codec.Join, codec.Join}
	if len(roles) != len(wantRoles) {
		t.Fatalf("roles = %v, want %v", roles, wantRoles)
	}
	for i := range roles {
		if roles[i] != wantRoles[i] {
			t.Fatalf("roles = %v, want %v", roles, wantRoles)
		}
	}
	// After a frame, bytes that look like metadata are not taken for it.
	if _, st := s.Parse(flactest.Block(4, false, []byte("x"))); st != codec.Invalid {
		t.Errorf("a metadata block after the frames parsed as %v, want Invalid", st)
	}
	if _, err := s.Next([]byte{4, 0, 0, 0}); err == nil {
		t.Error("Next accepted a metadata block that is not STREAMINFO")
	}
}

// TestStreamAnother checks that a stream which begins right after the last
// frame of another is found whole, with its own key, whatever metadata it
// has, and that nothing of either is taken for garbage.
func TestStreamAnother(t *testing.T) {
	first, frames := stream(3)
	second := append([]byte("fLaC"), flactest.StreamInfo48(false)...)
	second = append(second, flactest.Block(6, true, make([]byte, 200000))...)
	want := append([]byte("fLaC"), flactest.StreamInfo(true)...)
	want = append(append(want, bytes.Join(frames, nil)...), "fLaC"...)
	want = append(want, flactest.StreamInfo48(true)...)
	for i := range 3 {
		f := flactest.Frame48(byte(i), 100, 1)
		second = append(second, f...)
		if i < 2 {
			want = append(want, f...)
		}
	}
	all := append(first, second...)
	for _, step := range []int{1, 7, 4096, len(all)} {
		s := NewStream()
		sp := codec.NewSplitter(s.Parse)
		var kept, buf []byte
		var keys []string
		for at := 0; at < len(all); at += step {
			buf = append(buf, all[at:min(at+step, len(all))]...)
			for {
				skip, n := sp.Split(buf)
				if skip == 0 && n == 0 {
					break
				}
				run := buf[skip : skip+n]
				for _, l := range sp.Units() {
					unit := bytes.Clone(run[:l])
					run = run[l:]
					role, err := s.Next(unit)
					if err != nil {
						t.Fatal(err)
					}
					kept = append(kept, unit...)
					if role == codec.Join && (len(keys) == 0 || keys[len(keys)-1] != s.Key()) {
						keys = append(keys, s.Key())
					}
				}
				buf = buf[skip+n:]
			}
		}
		if !bytes.Equal(kept, want) || sp.Garbage != 0 || sp.Lost != 0 {
			t.Errorf("in steps of %d: kept %d bytes, want %d; %d bytes of garbage, lost track %d times", step, len(kept), len(want), sp.Garbage, sp.Lost)
		}
		if len(keys) != 2 || !strings.Contains(keys[0], "sample_rate=44100") || !strings.Contains(keys[1], "sample_rate=48000") {
			t.Errorf("in steps of %d: the keys were %q", step, keys)
		}
	}
}

// TestStreamWithoutMarker checks that a stream whose marker was damaged
// still gives its STREAMINFO.
func TestStreamWithoutMarker(t *testing.T) {
	b := append([]byte("LaC"), flactest.StreamInfo(true)...)
	for i := range 5 {
		b = append(b, flactest.Frame(byte(i), 100, 1)...)
	}
	s := NewStream()
	skip, n := codec.NewSplitter(s.Parse).Split(b)
	if n == 0 || !IsStreamInfo(b[skip:skip+38]) {
		t.Errorf("Split found %d bytes after %d, want STREAMINFO after what is left of the marker", n, skip)
	}
}

// TestStreamMarkerAlone checks that the marker in the middle of a stream
// begins another only with a STREAMINFO after it.
func TestStreamMarkerAlone(t *testing.T) {
	s := NewStream()
	for _, unit := range [][]byte{[]byte("fLaC"), flactest.StreamInfo(true), flactest.Frame(0, 8, 0)} {
		if _, err := s.Next(unit); err != nil {
			t.Fatal(err)
		}
	}
	if _, st := s.Parse([]byte("fLaC\x04\x00\x00\x08comments")); st != codec.Invalid {
		t.Errorf("a marker without STREAMINFO parsed as %v, want Invalid", st)
	}
	if _, st := s.Parse([]byte("fLaC\x00\x00")); st != codec.Short {
		t.Errorf("a marker with half a block header parsed as %v, want Short", st)
	}
	if h, st := s.Parse(append([]byte("fLaC"), flactest.StreamInfo(true)...)); st != codec.Valid || h.Length != 4 {
		t.Errorf("a marker with STREAMINFO parsed as %+v, %v", h, st)
	}
}

func TestSplit(t *testing.T) {
	b, _ := stream(6)
	b = append(append([]byte("junk"), b...), "trailing"...)
	for _, step := range []int{1, 13, 512, len(b)} {
		codectest.CheckSplit(t, NewStream().Parse, b, step)
	}
}

func FuzzParse(f *testing.F) {
	b, _ := stream(3)
	f.Add(b)
	f.Add(append(flactest.Frame(0, 10, 0), flactest.Frame(1, 10, 0)...))
	f.Fuzz(func(t *testing.T, b []byte) {
		// A unit's length may come from its header before the rest has
		// arrived, but a frame's end is found by scanning, so a frame is
		// always all there.
		h, st := Parse(b)
		if st == codec.Valid && (h.Length <= 0 || b[0] == 0xFF && h.Length > len(b)) {
			t.Fatalf("Parse = %+v for %d bytes", h, len(b))
		}
	})
}

func TestFrameSamples(t *testing.T) {
	if n, ok := FrameSamples(flactest.Frame(3, 10, 0)); n != 4096 || !ok {
		t.Errorf("FrameSamples of a 4096-sample frame = %d, %v", n, ok)
	}
	bad := flactest.Frame(3, 10, 0)
	bad[5] ^= 1 // The header's CRC-8.
	for name, b := range map[string][]byte{"bad CRC-8": bad, "short": {0xFF, 0xF8, 0xC9}, "not a frame": []byte("fLaC")} {
		if n, ok := FrameSamples(b); ok {
			t.Errorf("%s: FrameSamples = %d, true", name, n)
		}
	}
}

func FuzzFrameSamples(f *testing.F) {
	f.Add(flactest.Frame(0, 10, 0))
	f.Fuzz(func(t *testing.T, b []byte) {
		if n, ok := FrameSamples(b); ok && (n <= 0 || n > 65536) {
			t.Fatalf("FrameSamples = %d for %x", n, b)
		}
	})
}

func FuzzSplit(f *testing.F) {
	b, _ := stream(4)
	f.Add(b, uint8(7))
	f.Fuzz(func(t *testing.T, stream []byte, step uint8) {
		codectest.CheckSplit(t, NewStream().Parse, stream, int(step)+1)
	})
}

// FuzzStream follows streams with both Parse and Next, whose states
// depend on each other, and checks that what is dropped and what is found
// add up.
func FuzzStream(f *testing.F) {
	b, _ := stream(3)
	f.Add(append(bytes.Clone(b), b...), uint8(200))
	f.Add(append(bytes.Clone(b), "fLaC\x00\x00\x00\x22"...), uint8(3))
	f.Fuzz(func(t *testing.T, all []byte, step uint8) {
		s := NewStream()
		sp := codec.NewSplitter(s.Parse)
		var buf []byte
		for len(all) > 0 {
			n := min(int(step)+1, len(all))
			buf, all = append(buf, all[:n]...), all[n:]
			for {
				skip, n := sp.Split(buf)
				if skip == 0 && n == 0 {
					break
				}
				sum := 0
				for _, l := range sp.Units() {
					if n == 0 {
						break
					}
					if _, err := s.Next(bytes.Clone(buf[skip+sum : skip+sum+l])); err != nil {
						t.Fatal(err)
					}
					sum += l
				}
				if sum != n {
					t.Fatalf("the units of a run of %d bytes add up to %d", n, sum)
				}
				buf = buf[skip+n:]
			}
		}
	})
}

func TestStreamKey(t *testing.T) {
	info := flactest.StreamInfo(true)
	// The largest frame size, 24 bits at 7 in the body.
	info[4+7], info[4+8], info[4+9] = 0, 0x20, 0
	s := NewStream()
	for _, unit := range [][]byte{[]byte("fLaC"), info} {
		if _, err := s.Next(unit); err != nil {
			t.Fatal(err)
		}
	}
	if k := s.Key(); k != "" {
		t.Errorf("before the first frame the key is %q, want none", k)
	}
	if _, err := s.Next(flactest.Frame(0, 8, 0)); err != nil {
		t.Fatal(err)
	}
	want := "codec=flac sample_rate=44100 channels=2 bits_per_sample=16 max_block_size=4096 max_frame_size=8192 blocking=fixed"
	if k := s.Key(); k != want {
		t.Errorf("key %q, want %q", k, want)
	}

	// A stream with variable blocking says so.
	s = NewStream()
	frame := flactest.Frame(0, 8, 0)
	frame[1] |= 1
	for _, unit := range [][]byte{[]byte("fLaC"), flactest.StreamInfo(true), frame} {
		if _, err := s.Next(unit); err != nil {
			t.Fatal(err)
		}
	}
	if k := s.Key(); !strings.HasSuffix(k, " blocking=variable") {
		t.Errorf("a stream with variable blocking has the key %q", k)
	}
}

func TestStreamMedia(t *testing.T) {
	s := NewStream()
	if _, rate := s.TakeMedia(); rate != 0 {
		t.Errorf("before any frame, TakeMedia gave a rate of %d", rate)
	}
	for _, unit := range [][]byte{[]byte("fLaC"), flactest.StreamInfo(true), flactest.Frame(0, 8, 0), flactest.Frame(1, 8, 0)} {
		if _, err := s.Next(unit); err != nil {
			t.Fatal(err)
		}
	}
	if samples, rate := s.TakeMedia(); samples != 2*4096 || rate != 44100 {
		t.Errorf("two frames gave %d samples at %d Hz, want 8192 at 44100", samples, rate)
	}
	if samples, _ := s.TakeMedia(); samples != 0 {
		t.Errorf("a second TakeMedia gave %d samples, want none", samples)
	}
	// A frame whose header leaves the sample rate to STREAMINFO: rate
	// code 0.
	f := flactest.Frame(2, 8, 0)
	f[2] &^= 0x0F
	f[5] = flactest.CRC8(f[:5])
	if _, err := s.Next(f); err != nil {
		t.Fatal(err)
	}
	if samples, rate := s.TakeMedia(); samples != 4096 || rate != 44100 {
		t.Errorf("a frame without a rate gave %d samples at %d Hz, want 4096 at STREAMINFO's 44100", samples, rate)
	}
}

// fakeHeaders returns n bytes of valid frame headers, one after another,
// with nothing between them: a stream that is not FLAC but where every
// few bytes could start or end a frame.
func fakeHeaders(n int) []byte {
	var out []byte
	for len(out) < n {
		h := []byte{0xFF, 0xF8, 0xF9, 0x70, 0}
		out = append(append(out, h...), crc8(h))
	}
	return out
}

// TestHeaderFlood checks that data holding a valid frame header every
// six bytes costs little to reject: each frame looks past at most
// maxCandidates headers, and carries its CRC forward instead of
// computing it again for each.
func TestHeaderFlood(t *testing.T) {
	b := fakeHeaders(140 << 10)
	if _, st := Parse(b); st != codec.Invalid {
		t.Errorf("Parse of a header flood = %v, want Invalid", st)
	}
	s := codec.NewSplitter(Parse)
	start := time.Now()
	skip, n := s.Split(b)
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("splitting 140 KiB of headers took %v", took)
	}
	if n != 0 || skip < len(b)-MaxFrame {
		t.Errorf("Split of a header flood = %d, %d", skip, n)
	}
}

func TestCRC16Step(t *testing.T) {
	b := fakeHeaders(4096)
	var c uint16
	for i, v := range b {
		c = crc16Step(c, v)
		if want := crc16(b[:i+1]); c != want {
			t.Fatalf("after %d bytes the carried CRC is %#x, want %#x", i+1, c, want)
		}
	}
}

// bigFrame returns a frame whose header allows the largest frames, 65536
// samples of 8 channels of 32 bits, with payloadLen zero bytes.
func bigFrame(num byte, payloadLen int) []byte {
	// Sync and fixed blocking; block size code 7, with the size less
	// one in 16 bits after the frame number; rate code 9 (44.1 kHz); 8
	// independent channels, 32 bits; the frame number.
	h := []byte{0xFF, 0xF8, 0x79, 0x7E, num & 0x7F, 0xFF, 0xFF}
	h = append(h, flactest.CRC8(h))
	h = append(h, make([]byte, payloadLen)...)
	c := flactest.CRC16(h)
	return append(h, byte(c>>8), byte(c&0xFF))
}

// TestStreamTrickle checks that a frame given one more byte at a time is
// not scanned again from its start each time, which would take seconds
// for a frame of 100 KB, and that the result is the one the whole frame
// gives.
func TestStreamTrickle(t *testing.T) {
	b := append(bigFrame(1, 100_000), bigFrame(2, 10)...)
	want, wantSt := Parse(b)
	if wantSt != codec.Valid {
		t.Fatalf("Parse of the whole frame = %v", wantSt)
	}
	s := NewStream()
	start := time.Now()
	for n := 1; n < len(b); n++ {
		h, st := s.Parse(b[:n])
		if st == codec.Short {
			continue
		}
		if st != wantSt || h != want {
			t.Fatalf("after %d of %d bytes, Parse = %+v, %v, want %+v, %v", n, len(b), h, st, want, wantSt)
		}
		break
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("parsing a 100 KB frame given a byte at a time took %v", took)
	}
	// The next frame, with the same data after it, starts its own scan.
	if h, st := s.Parse(b[want.Length:]); st != codec.Short {
		t.Errorf("the last frame, with no header after it, parsed as %+v, %v, want Short", h, st)
	}
}

// subframe is one CONSTANT subframe, or another type, for a test frame.
type subframe struct {
	// kind is the 6-bit subframe type, 0 for CONSTANT.
	kind int
	// value is a CONSTANT subframe's value, in width bits, after wasted
	// bits per sample.
	value, width int
	// wasted is the number of wasted bits per sample, 0 for none.
	wasted int
}

// silenceFrame returns a whole frame of 4096 samples at 44.1 kHz with
// channel assignment assign and sample size code size, whose subframes
// are subs, following RFC 9639 section 9.
func silenceFrame(assign, size byte, subs ...subframe) []byte {
	h := []byte{0xFF, 0xF8, 0xC9, assign<<4 | size<<1, 0}
	h = append(h, flactest.CRC8(h))
	var w codectest.BitWriter
	for _, s := range subs {
		w.WriteInt(0, 1)
		w.WriteInt(s.kind, 6)
		if s.wasted > 0 {
			w.WriteInt(1, 1)
			w.WriteInt(1, s.wasted) // wasted-1 zeros, then a one.
		} else {
			w.WriteInt(0, 1)
		}
		if s.kind == 0 {
			w.WriteInt(s.value, s.width)
		} else {
			w.WriteInt(0x5A5A, 16) // Some data, not parsed.
		}
	}
	if pad := -w.Len() & 7; pad > 0 {
		w.WriteInt(0, pad)
	}
	f := append(h, w.Bytes()...)
	c := flactest.CRC16(f)
	return append(f, byte(c>>8), byte(c&0xFF))
}

func TestSilentFrame(t *testing.T) {
	const (
		bits16 = 4 // Sample size codes.
		bits24 = 6
		bits32 = 7
		fromSI = 0
	)
	zero := func(width int) subframe { return subframe{width: width} }
	tests := []struct {
		name       string
		frame      []byte
		streamBits int
		want       bool
	}{
		{"independent stereo, both zero", silenceFrame(1, bits16, zero(16), zero(16)), 0, true},
		{"mono", silenceFrame(0, bits24, zero(24)), 0, true},
		{"eight channels", silenceFrame(7, bits16, zero(16), zero(16), zero(16), zero(16), zero(16), zero(16), zero(16), zero(16)), 0, true},
		{"left and side, the side channel a bit wider", silenceFrame(8, bits16, zero(16), zero(17)), 0, true},
		{"side and right, wasted bits after the wider side", silenceFrame(9, bits16, zero(17), subframe{width: 14, wasted: 2}), 0, true},
		{"mid and side, wasted bits after the wider side", silenceFrame(10, bits24, zero(24), subframe{width: 24, wasted: 1}), 0, true},
		{"32-bit left and side, the side 33 bits", silenceFrame(8, bits32, zero(32), zero(33)), 0, true},
		{"sample size from STREAMINFO", silenceFrame(1, fromSI, zero(24), zero(24)), 24, true},
		{"sample size from STREAMINFO, unknown", silenceFrame(1, fromSI, zero(24), zero(24)), 0, false},
		{"a constant that is not zero", silenceFrame(1, bits16, zero(16), subframe{value: 1, width: 16}), 0, false},
		{"the side channel's top bit set", silenceFrame(8, bits16, zero(16), subframe{value: 1 << 16, width: 17}), 0, false},
		{"a verbatim subframe", silenceFrame(1, bits16, zero(16), subframe{kind: 1}), 0, false},
		{"a fixed predictor subframe", silenceFrame(0, bits16, subframe{kind: 8}), 0, false},
		{"an LPC subframe", silenceFrame(0, bits16, subframe{kind: 32}), 0, false},
		{"wasted bits as wide as the sample", silenceFrame(0, bits16, subframe{width: 0, wasted: 16}), 0, false},
		{"second channel missing", silenceFrame(1, bits16, zero(16))[:7], 0, false},
		{"header CRC wrong", func() []byte {
			f := silenceFrame(1, bits16, zero(16), zero(16))
			f[5] ^= 1
			return f
		}(), 0, false},
		{"sample size from STREAMINFO beyond 32 bits", silenceFrame(1, fromSI, zero(33), zero(33)), 33, false},
		{"not a frame", make([]byte, 12), 0, false},
		{"empty", nil, 16, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := SilentFrame(tt.frame, tt.streamBits); got != tt.want {
				t.Errorf("SilentFrame = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestStreamSilent(t *testing.T) {
	s := NewStream()
	si := flactest.StreamInfo(true)
	silent := silenceFrame(8, 0, subframe{width: 16}, subframe{width: 17})
	loud := flactest.Frame(1, 40, 0x55)
	steps := []struct {
		unit []byte
		want bool
	}{
		{[]byte("fLaC"), false},
		{si, false},
		{silent, true},
		{loud, false},
		{silent, true},
	}
	for i, st := range steps {
		if _, err := s.Next(bytes.Clone(st.unit)); err != nil {
			t.Fatalf("step %d: Next: %v", i, err)
		}
		if got := s.Silent(); got != st.want {
			t.Errorf("step %d: Silent = %v, want %v", i, got, st.want)
		}
	}
}

func FuzzSilentFrame(f *testing.F) {
	f.Add(silenceFrame(8, 4, subframe{width: 16}, subframe{width: 17}), uint8(0))
	f.Add(silenceFrame(1, 0, subframe{width: 22, wasted: 2}, subframe{width: 24}), uint8(24))
	f.Add(flactest.Frame(0, 20, 0), uint8(16))
	f.Fuzz(func(t *testing.T, frame []byte, bits uint8) {
		if SilentFrame(frame, int(bits)) {
			if _, ok := FrameSamples(frame); !ok {
				t.Errorf("SilentFrame reported silence for %x, whose header is not valid", frame)
			}
		}
	})
}

func TestWiden(t *testing.T) {
	info := flactest.StreamInfo(true)
	info[12], info[13] = 0x20, 0 // Frames of at most 8192 bytes.
	before := bytes.Clone(info)
	sizes := func(b []byte) (block, frame int) {
		return int(b[6])<<8 | int(b[7]), int(b[11])<<16 | int(b[12])<<8 | int(b[13])
	}
	block, frame := sizes(info)
	for _, tt := range []struct {
		key                string
		wantBlock, wantFrm int
	}{
		{"codec=flac max_block_size=65535 max_frame_size=16777215", 65535, 16777215},
		{"codec=flac max_block_size=1 max_frame_size=1", block, frame},
		{"codec=flac max_block_size=70000 max_frame_size=0", block, 0},
		{"codec=flac", block, frame},
	} {
		got := Widen(info, tt.key)
		if b, f := sizes(got); b != tt.wantBlock || f != tt.wantFrm {
			t.Errorf("Widen for %q gives blocks of %d and frames of %d, want %d and %d", tt.key, b, f, tt.wantBlock, tt.wantFrm)
		}
	}
	info[12] = 0
	if _, f := sizes(Widen(info, "codec=flac max_frame_size=9000")); f != 0 {
		t.Errorf("Widen turned an unknown frame size into %d", f)
	}
	info[12] = 0x20
	if !bytes.Equal(info, before) {
		t.Error("Widen changed the unit it was given")
	}
	for _, unit := range [][]byte{[]byte("fLaC"), flactest.Frame(0, 20, 1)} {
		if got := Widen(unit, "max_block_size=65535"); !bytes.Equal(got, unit) {
			t.Errorf("Widen changed a unit that is not STREAMINFO to %x", got)
		}
	}
}
