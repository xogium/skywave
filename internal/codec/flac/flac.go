// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package flac parses native FLAC streams, as defined in RFC 9639: the
// fLaC marker, metadata blocks and frames. It does no I/O.
package flac

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/xogium/skywave/internal/codec"
)

// MaxFrame is the size of the largest frame Skywave accepts. RFC 9639
// allows frames of several megabytes, but streams use far smaller ones:
// 16384 samples of 24-bit stereo, stored uncompressed, fit.
const MaxFrame = 128 << 10

// Metadata block types, from RFC 9639 section 8.
const (
	blockStreamInfo = 0
	blockPicture    = 6
	// streamInfoLen is the length of a STREAMINFO block's body.
	streamInfoLen = 34
	// lastBlock is the flag marking the last metadata block.
	lastBlock = 0x80
)

var marker = []byte("fLaC")

// Parse parses the unit at the start of b: the fLaC marker, a metadata
// block, or a frame. Only STREAMINFO among the metadata blocks is kept;
// the others, such as pictures and seek tables, mean nothing to a live
// listener and are marked to be dropped. A frame's header does not give
// its length, so its end is where the next frame's header, or the start of
// another stream, is and its own CRC-16 matches: Parse returns Short until
// b holds it, and Invalid when there is none within the most the frame
// could take.
// It is a codec.ParseFunc.
func Parse(b []byte) (codec.Header, codec.Status) {
	if len(b) == 0 {
		return codec.Header{}, codec.Short
	}
	switch {
	case b[0] == 'I':
		return codec.ID3v2(b)
	case b[0] == 'f':
		for i, c := range marker {
			if i >= len(b) {
				return codec.Header{}, codec.Short
			}
			if b[i] != c {
				return codec.Header{}, codec.Invalid
			}
		}
		return codec.Header{Length: len(marker), Sure: true}, codec.Valid
	case b[0] == 0xFF:
		return frame(b, nil)
	case b[0]&^lastBlock <= blockPicture:
		return metadataBlock(b)
	}
	return codec.Header{}, codec.Invalid
}

// newStream reports whether b starts with the fLaC marker and the header
// of the STREAMINFO block that must follow it, which begin another
// stream: Short when b ends before it can tell. In the middle of a stream
// both are asked for, since the marker's four bytes alone could turn up
// by chance in audio data that was damaged.
func newStream(b []byte) codec.Status {
	const length = 8
	for i, c := range [length]byte{'f', 'L', 'a', 'C', blockStreamInfo, 0, 0, streamInfoLen} {
		if i >= len(b) {
			return codec.Short
		}
		v := b[i]
		if i == len(marker) {
			v &^= lastBlock
		}
		if v != c {
			return codec.Invalid
		}
	}
	return codec.Valid
}

// metadataBlock parses the metadata block at the start of b.
func metadataBlock(b []byte) (codec.Header, codec.Status) {
	if len(b) < 4 {
		return codec.Header{}, codec.Short
	}
	kind := b[0] &^ lastBlock
	n := int(b[1])<<16 | int(b[2])<<8 | int(b[3])
	if kind == blockStreamInfo {
		if n != streamInfoLen {
			return codec.Header{}, codec.Invalid
		}
		return codec.Header{Length: 4 + n}, codec.Valid
	}
	return codec.Header{Length: 4 + n, Skip: true}, codec.Valid
}

// IsStreamInfo reports whether unit, a whole unit Parse found, is the
// STREAMINFO block.
func IsStreamInfo(unit []byte) bool {
	return len(unit) == 4+streamInfoLen && unit[0]&^lastBlock == blockStreamInfo
}

// IsMarker reports whether unit is the fLaC marker.
func IsMarker(unit []byte) bool { return string(unit) == string(marker) }

// FrameSamples returns how many samples per channel the frame whose
// header starts frame holds, from its header alone, whose CRC-8 it
// checks. It reports false when frame does not start with a whole,
// valid frame header. Unlike Parse, it does not need the next frame to
// tell where this one ends, so it suits a frame that is already known
// to be whole, such as one packet of FLAC in Ogg.
func FrameSamples(frame []byte) (int, bool) {
	h, st := parseHeader(frame)
	if st != codec.Valid || h.samples <= 0 {
		return 0, false
	}
	return h.samples, true
}

// frameHeader holds what a frame header says.
type frameHeader struct {
	length     int // Of the header, CRC-8 included.
	blocking   byte
	samples    int
	sampleRate int
	channels   int
	// assign is the channel assignment code: below 8 independent
	// channels, 8 left and side, 9 side and right, 10 mid and side.
	assign byte
	// bits is the sample size, or 0 when STREAMINFO gives it.
	bits int
}

// Sample rates by code; 0 means STREAMINFO gives it, and codes 12 to 14
// are followed by the rate.
var sampleRates = [12]int{0, 88200, 176400, 192000, 8000, 16000, 22050, 24000, 32000, 44100, 48000, 96000}

// Sample sizes by code; 0 means STREAMINFO gives it, and -1 is reserved.
var sampleSizes = [8]int{0, 8, 12, -1, 16, 20, 24, 32}

// parseHeader parses a frame header at the start of b and checks its
// CRC-8. It returns Short if b ends before the header does.
func parseHeader(b []byte) (frameHeader, codec.Status) {
	if len(b) < 4 {
		if len(b) >= 2 && (b[0] != 0xFF || b[1]&0xFE != 0xF8) {
			return frameHeader{}, codec.Invalid
		}
		return frameHeader{}, codec.Short
	}
	if b[0] != 0xFF || b[1]&0xFE != 0xF8 || b[3]&1 != 0 {
		return frameHeader{}, codec.Invalid
	}
	h := frameHeader{blocking: b[1] & 1, assign: b[3] >> 4}
	sizeCode, rateCode := b[2]>>4, b[2]&0xF
	assign, sizeBits := h.assign, b[3]>>1&7
	if sizeCode == 0 || rateCode == 15 || assign > 10 || sampleSizes[sizeBits] < 0 {
		return frameHeader{}, codec.Invalid
	}
	switch {
	case assign < 8:
		h.channels = int(assign) + 1
	default:
		h.channels = 2
	}
	h.bits = sampleSizes[sizeBits]
	at := 4
	// The coded frame or sample number: a UTF-8-like sequence of 1 to 7
	// bytes.
	n, st := codedNumberLen(b[at:])
	if st != codec.Valid {
		return frameHeader{}, st
	}
	at += n
	switch {
	case sizeCode == 1:
		h.samples = 192
	case sizeCode <= 5:
		h.samples = 576 << (sizeCode - 2)
	case sizeCode == 6:
		if len(b) < at+1 {
			return frameHeader{}, codec.Short
		}
		h.samples = int(b[at]) + 1
		at++
	case sizeCode == 7:
		if len(b) < at+2 {
			return frameHeader{}, codec.Short
		}
		h.samples = (int(b[at])<<8 | int(b[at+1])) + 1
		at += 2
	default:
		h.samples = 256 << (sizeCode - 8)
	}
	switch rateCode {
	case 12:
		if len(b) < at+1 {
			return frameHeader{}, codec.Short
		}
		h.sampleRate = int(b[at]) * 1000
		at++
	case 13, 14:
		if len(b) < at+2 {
			return frameHeader{}, codec.Short
		}
		h.sampleRate = int(b[at])<<8 | int(b[at+1])
		if rateCode == 14 {
			h.sampleRate *= 10
		}
		at += 2
	default:
		h.sampleRate = sampleRates[rateCode]
	}
	if len(b) < at+1 {
		return frameHeader{}, codec.Short
	}
	if crc8(b[:at]) != b[at] {
		return frameHeader{}, codec.Invalid
	}
	h.length = at + 1
	return h, codec.Valid
}

// codedNumberLen returns the length of the coded number at the start of
// b, as RFC 9639 section 9.1.5 encodes it.
func codedNumberLen(b []byte) (int, codec.Status) {
	if len(b) == 0 {
		return 0, codec.Short
	}
	n := 0
	switch c := b[0]; {
	case c < 0x80:
		return 1, codec.Valid
	case c < 0xC0:
		return 0, codec.Invalid
	case c < 0xE0:
		n = 2
	case c < 0xF0:
		n = 3
	case c < 0xF8:
		n = 4
	case c < 0xFC:
		n = 5
	case c < 0xFE:
		n = 6
	case c == 0xFE:
		n = 7
	default:
		return 0, codec.Invalid
	}
	for i := 1; i < n; i++ {
		if i >= len(b) {
			return 0, codec.Short
		}
		if b[i]&0xC0 != 0x80 {
			return 0, codec.Invalid
		}
	}
	return n, codec.Valid
}

// maxLength returns the most bytes a frame with header h can take:
// every channel stored uncompressed at the widest sample size, one bit
// wider for a side channel, plus subframe headers, padding and the
// CRC-16.
func maxLength(h frameHeader) int {
	bits := h.bits
	if bits == 0 {
		bits = 32
	}
	return h.length + h.channels*(h.samples*(bits+1)/8+8) + 2
}

// maxCandidates is how many valid frame headers frame looks past for
// the end of one frame before deciding it is not one. In audio data a
// sync code, blocking bit and header CRC-8 that pass by chance turn up
// about once in eight megabytes; data with a valid header every few
// bytes is not FLAC, and looking past every one of them could take a
// mount's CPU.
const maxCandidates = 16

// maxHeader is the longest frame header: 4 bytes, a coded number of up
// to 7, a block size and a sample rate of up to 2 each, and the CRC-8.
const maxHeader = 16

// scan is where a frame's search for its end stopped when the data ran
// out, so that the next call, given the same frame with more data after
// it, goes on from there instead of from its first byte: data arriving
// a few bytes at a time would otherwise cost time growing with the
// square of the frame's length.
type scan struct {
	// head is the frame's header, which tells one frame from the next,
	// since it holds the frame's number or first sample's number.
	head    [maxHeader]byte
	headLen int
	// end is the next possible end to look at, summed how many bytes
	// the CRC-16 c covers, and candidates the possible ends seen.
	end, summed, candidates int
	c                       uint16
}

// resumes reports whether sc was left by the frame whose header is h at
// the start of b, with b now longer than when it stopped.
func (sc *scan) resumes(b []byte, h frameHeader) bool {
	return sc.headLen == h.length && string(sc.head[:sc.headLen]) == string(b[:h.length]) && sc.end+2 <= len(b)
}

// frame parses the frame at the start of b. When sc is not nil, it
// starts from where sc says the same frame's previous call stopped, and
// records where this one stops if it returns Short.
func frame(b []byte, sc *scan) (codec.Header, codec.Status) {
	h, st := parseHeader(b)
	if st != codec.Valid {
		return codec.Header{}, st
	}
	limit := maxLength(h)
	if limit > MaxFrame {
		limit = MaxFrame
	}
	// The smallest frame is its header, one subframe header per channel
	// and the CRC-16. The CRC is carried forward from one possible end
	// to the next rather than computed again from the start.
	var c uint16
	end, summed, candidates := h.length+h.channels+2, 0, 0
	if sc != nil && sc.resumes(b, h) {
		end, summed, candidates, c = sc.end, sc.summed, sc.candidates, sc.c
	}
	short := func() (codec.Header, codec.Status) {
		if sc != nil {
			*sc = scan{headLen: h.length, end: end, summed: summed, candidates: candidates, c: c}
			copy(sc.head[:], b[:h.length])
		}
		return codec.Header{}, codec.Short
	}
	for ; end <= limit; end++ {
		if end+2 > len(b) {
			return short()
		}
		var st codec.Status
		switch {
		case b[end] == 0xFF && b[end+1]&0xFE == 0xF8 && b[end+1]&1 == h.blocking:
			_, st = parseHeader(b[end:])
		case b[end] == marker[0]:
			st = newStream(b[end:])
		}
		if st == codec.Short {
			return short()
		} else if st != codec.Valid {
			continue
		}
		if candidates++; candidates > maxCandidates {
			return codec.Header{}, codec.Invalid
		}
		for ; summed < end-2; summed++ {
			c = crc16Step(c, b[summed])
		}
		if c != uint16(b[end-2])<<8|uint16(b[end-1]) {
			continue
		}
		// A frame whose header CRC-8 and frame CRC-16 match, followed by
		// another valid header or stream, proves itself.
		return codec.Header{
			Length:     end,
			Sure:       true,
			Samples:    h.samples,
			SampleRate: h.sampleRate,
			Channels:   h.channels,
		}, codec.Valid
	}
	return codec.Header{}, codec.Invalid
}

// crc8 is the frame header CRC of RFC 9639: polynomial 0x07, starting
// at 0.
func crc8(b []byte) byte {
	var c byte
	for _, v := range b {
		c ^= v
		for range 8 {
			if c&0x80 != 0 {
				c = c<<1 ^ 0x07
			} else {
				c <<= 1
			}
		}
	}
	return c
}

// crc16Table is the table of the frame CRC of RFC 9639: polynomial
// 0x8005, not reflected, starting at 0.
var crc16Table = func() (t [256]uint16) {
	for i := range t {
		c := uint16(i) << 8
		for range 8 {
			if c&0x8000 != 0 {
				c = c<<1 ^ 0x8005
			} else {
				c <<= 1
			}
		}
		t[i] = c
	}
	return t
}()

func crc16(b []byte) uint16 {
	var c uint16
	for _, v := range b {
		c = crc16Step(c, v)
	}
	return c
}

// crc16Step returns the frame CRC c carried over one more byte, v.
func crc16Step(c uint16, v byte) uint16 { return c<<8 ^ crc16Table[byte(c>>8)^v] }

// Stream follows one native FLAC stream. It is both the stream's parse
// function and its codec.Tracker: the marker and STREAMINFO are setup
// data, and every frame is a join point, since FLAC frames decode on
// their own. Once a frame has passed through Next, Parse no longer accepts
// metadata blocks, which only come before the frames: a stray byte in
// corrupt data could otherwise pass for a block header and make the stream
// skip far ahead. It accepts the marker with a STREAMINFO after it, which
// begins another stream, as when files are sent one after another, and
// then that stream's metadata blocks up to its first frame.
type Stream struct {
	// begun is set once a frame has passed through Next, and headers
	// while Parse is between a stream's marker and its first frame. Parse
	// keeps that itself, since a Splitter parses a whole run, in which
	// another stream may begin, before its units pass through Next.
	begun, headers bool
	// frames is set once the present stream's first frame has passed
	// through Next. info holds the key fields its STREAMINFO gave, and
	// key is the stream's key once that frame has added its blocking
	// strategy.
	frames bool
	info   string
	key    string
	// rate is STREAMINFO's sample rate, for frames whose header leaves
	// it out; samples and sampleRate are the audio of the frames since
	// TakeMedia was last called.
	rate       int
	samples    int64
	sampleRate int
	// bits is STREAMINFO's sample size, for frames whose header leaves
	// it out, and silent is set when the last unit given to Next was a
	// frame of digital silence.
	bits   int
	silent bool
	// scan is where the last frame that ran past the data stopped.
	scan scan
}

// Key returns, as a codec key, what a stream that follows this one for
// the same listeners must share with it. A listener cannot be sent a
// second STREAMINFO, so its decoder keeps the first one's: the sample
// rate, channel count and bits per sample must be the same, the largest
// block and frame sizes, which the decoder may have sized its buffers
// by, no larger (a frame size of 0 means unknown and is not compared),
// and the blocking strategy, fixed or variable, the same, since RFC 9639
// does not let it change within a stream. It is "" until the first
// frame has been seen, and that of the stream before until the first
// frame of another has.
func (s *Stream) Key() string { return s.key }

// TakeMedia returns the audio of the frames given to Next since the last
// call, from their headers, or from STREAMINFO for a sample rate a
// header leaves out. It is a codec.Timer.
func (s *Stream) TakeMedia() (samples int64, rate int) {
	samples, rate = s.samples, s.sampleRate
	s.samples = 0
	if rate == 0 {
		return 0, 0
	}
	return samples, rate
}

// NewStream returns a Stream at the start of a stream.
func NewStream() *Stream { return &Stream{} }

// Parse parses the unit at the start of b, as the package's Parse does,
// except that after the first frame only frames and the start of another
// stream are accepted.
func (s *Stream) Parse(b []byte) (codec.Header, codec.Status) {
	switch {
	case len(b) == 0:
		return codec.Header{}, codec.Short
	case b[0] == 0xFF:
		h, st := frame(b, &s.scan)
		if st == codec.Valid {
			s.headers = false
		}
		return h, st
	case b[0] == marker[0]:
		if s.begun {
			if st := newStream(b); st != codec.Valid {
				return codec.Header{}, st
			}
		}
		h, st := Parse(b)
		if st == codec.Valid {
			s.headers = true
		}
		return h, st
	case !s.begun || s.headers:
		h, st := Parse(b)
		if st == codec.Invalid {
			// Damaged: what follows is searched for frames alone.
			s.headers = false
		}
		return h, st
	}
	return codec.Header{}, codec.Invalid
}

// Next returns the role of unit. It marks STREAMINFO as the last
// metadata block in unit, which the caller owns, because the other
// blocks are dropped and a decoder must find the first frame right
// after it.
func (s *Stream) Next(unit []byte) (codec.Role, error) {
	switch {
	case IsMarker(unit):
		s.frames, s.info = false, ""
		s.silent = false
		return codec.SetupOnce, nil
	case IsStreamInfo(unit):
		unit[0] |= lastBlock
		if len(unit) >= 4+14 {
			s.info = streamInfoKey(unit[4:])
			s.rate, _, s.bits = StreamInfoFormat(unit[4:])
		}
		s.silent = false
		return codec.SetupOnce, nil
	case len(unit) > 0 && unit[0] == 0xFF:
		if !s.frames && s.info != "" && len(unit) >= 2 {
			// The frame header's blocking strategy bit.
			blocking := "fixed"
			if unit[1]&1 != 0 {
				blocking = "variable"
			}
			s.key = s.info + " blocking=" + blocking
		}
		s.begun, s.frames = true, true
		s.silent = SilentFrame(unit, s.bits)
		if h, st := parseHeader(unit); st == codec.Valid {
			rate := h.sampleRate
			if rate == 0 {
				rate = s.rate
			}
			if rate != s.sampleRate {
				// Media of one call is counted at one rate.
				s.samples = 0
			}
			s.samples += int64(h.samples)
			s.sampleRate = rate
		}
		return codec.Join, nil
	}
	return 0, errors.New("a unit given to the FLAC tracker is not the marker, STREAMINFO or a frame")
}

// Silent reports whether the last unit given to Next was a frame of
// digital silence, as SilentFrame describes. It is a codec.Silencer.
func (s *Stream) Silent() bool { return s.silent }

// SilentFrame reports whether frame, a whole FLAC frame, codes digital
// silence: every subframe is a CONSTANT subframe whose value is zero, as
// RFC 9639 section 9.2 lays them out, which in every channel assignment
// makes every sample of every channel zero. streamBits is STREAMINFO's
// bits per sample, for a frame header that leaves it out, or 0. A frame
// it cannot parse reports false.
func SilentFrame(frame []byte, streamBits int) bool {
	h, st := parseHeader(frame)
	if st != codec.Valid {
		return false
	}
	bits := h.bits
	if bits == 0 {
		bits = streamBits
	}
	if bits <= 0 || bits > 32 {
		return false
	}
	r := codec.NewBits(frame[h.length:])
	for ch := range h.channels {
		n := bits
		// The side channel is one bit wider.
		if h.assign == 8 && ch == 1 || h.assign == 9 && ch == 0 || h.assign == 10 && ch == 1 {
			n++
		}
		// A zero padding bit, then the subframe type, 0 for CONSTANT.
		if r.Read(1+6) != 0 {
			return false
		}
		if r.Read(1) == 1 {
			// Wasted bits per sample: one more than the count of zeros
			// before the next one bit, all fewer than the sample size.
			wasted := 1
			for r.Read(1) == 0 && !r.Over {
				if wasted++; wasted >= n {
					return false
				}
			}
			n -= wasted
		}
		if r.Read(n) != 0 || r.Over {
			return false
		}
	}
	return true
}

// StreamInfoFormat returns the sample rate, channel count and bits per
// sample from the body of a FLAC STREAMINFO block, which should hold at
// least 14 bytes, a shorter one reading as zeros: after the block and frame sizes, the sample rate in
// 20 bits, the channel count less one in 3, and the bits per sample less
// one in 5, as RFC 9639 lays it out.
func StreamInfoFormat(body []byte) (rate, channels, bits int) {
	var b [14]byte
	copy(b[:], body)
	rate = int(b[10])<<12 | int(b[11])<<4 | int(b[12])>>4
	channels = int(b[12]>>1&7) + 1
	bits = (int(b[12]&1)<<4 | int(b[13])>>4) + 1
	return rate, channels, bits
}

// Widen returns unit with the largest block and frame sizes that key, the
// key of the running stream it is for, gives, when unit is a STREAMINFO
// block that gives smaller ones, and unit itself otherwise. A stream
// with smaller blocks may continue one with larger ones, and another
// with the larger ones may follow it: a listener that joins in between
// must be told of those, or its decoder may refuse every frame that is
// larger than STREAMINFO said.
func Widen(unit []byte, key string) []byte {
	if !IsStreamInfo(unit) {
		return unit
	}
	const blockAt, frameAt = 4 + 2, 4 + 7
	out := unit
	if n, ok := codec.Maximum(key, "max_block_size"); ok && n <= 0xFFFF && n > int(unit[blockAt])<<8|int(unit[blockAt+1]) {
		out = bytes.Clone(out)
		out[blockAt], out[blockAt+1] = byte(n>>8), byte(n) //nolint:gosec // n is at most 0xFFFF.
	}
	// 0 means unknown, which allows for every size.
	size := int(unit[frameAt])<<16 | int(unit[frameAt+1])<<8 | int(unit[frameAt+2])
	if n, ok := codec.Maximum(key, "max_frame_size"); ok && n <= 0xFFFFFF && size != 0 && (n == 0 || n > size) {
		out = bytes.Clone(out)
		out[frameAt], out[frameAt+1], out[frameAt+2] = byte(n>>16), byte(n>>8), byte(n) //nolint:gosec // n is at most 0xFFFFFF.
	}
	return out
}

// streamInfoKey returns the key fields of a STREAMINFO body of at least
// 14 bytes: its format, then the largest block size, in samples, and
// the largest frame size, in bytes, which RFC 9639 places at offsets 2
// and 7.
func streamInfoKey(body []byte) string {
	var b [14]byte
	copy(b[:], body)
	rate, channels, bits := StreamInfoFormat(b[:])
	maxBlock := int(b[2])<<8 | int(b[3])
	maxFrame := int(b[7])<<16 | int(b[8])<<8 | int(b[9])
	return fmt.Sprintf("codec=flac sample_rate=%d channels=%d bits_per_sample=%d max_block_size=%d max_frame_size=%d", rate, channels, bits, maxBlock, maxFrame)
}
