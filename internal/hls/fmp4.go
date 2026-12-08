// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package hls

import (
	"encoding/binary"
	"fmt"
	"math"
	"time"

	"github.com/xogium/skywave/internal/codec/flac"
	"github.com/xogium/skywave/internal/codec/opus"
)

// Fragmented MP4 (ISO/IEC 14496-12) for Opus and FLAC, as the
// Encapsulation of Opus in ISO Base Media File Format and the FLAC in
// ISO BMFF mappings describe: one audio track, an initialization
// segment with the decoder configuration and no samples, and media
// segments of one movie fragment each.

// track is the decoder configuration of a stream packaged as fMP4. Two
// streams whose tracks have the same key can share an initialization
// segment.
type track struct {
	// key names the configuration a decoder needs: codec, channels,
	// rate and channel mapping.
	key string
	// codecs is the CODECS attribute value.
	codecs string
	// entry is the sample entry's coding name, and config its
	// configuration box, whole.
	entry  string
	config []byte
	// timescale is the media timescale: the sample rate.
	timescale uint32
	// channels and sampleSize go in the sample entry, as does rate, in
	// 16.16 fixed point.
	channels, sampleSize uint16
	rate                 uint32
	// preSkip is the number of samples the edit list drops from the
	// start, for Opus.
	preSkip uint32
	// roll is set for Opus, whose samples need 80 ms of decoded audio
	// before them to decode exactly: every fragment then maps its
	// samples to a roll recovery group.
	roll bool
}

// opusRoll is the pre-roll Opus needs after a random access, in samples
// at 48 kHz: 80 ms.
const opusRoll = 80 * opus.Rate / 1000

// opusTrack returns the track of an Ogg Opus stream whose identification
// header is h. The configuration box is the header's fields in
// big-endian order, without its magic signature.
func opusTrack(h opus.Head) *track {
	dops := []byte{0, byte(h.Channels)}                           //nolint:gosec // ParseHead read the channel count from one byte.
	dops = binary.BigEndian.AppendUint16(dops, uint16(h.PreSkip)) //nolint:gosec // ParseHead read the pre-skip from 16 bits.
	dops = binary.BigEndian.AppendUint32(dops, h.InputRate)
	dops = binary.BigEndian.AppendUint16(dops, uint16(h.Gain)) //nolint:gosec // The gain is stored as its 16-bit two's complement.
	dops = append(dops, byte(h.Family))                        //nolint:gosec // ParseHead read the family from one byte.
	key := fmt.Sprintf("codec=opus channels=%d family=%d", h.Channels, h.Family)
	if h.Family != 0 {
		dops = append(dops, byte(h.Streams), byte(h.Coupled)) //nolint:gosec // ParseHead read both counts from one byte each.
		dops = append(dops, h.Mapping...)
		key += fmt.Sprintf(" streams=%d coupled=%d mapping=%x", h.Streams, h.Coupled, h.Mapping)
	}
	return &track{
		key:        key,
		codecs:     "Opus",
		entry:      "Opus",
		config:     appendBox(nil, "dOps", dops),
		timescale:  opus.Rate,
		channels:   uint16(h.Streams + h.Coupled), //nolint:gosec // At most 255 + 255.
		sampleSize: 16,
		rate:       opus.Rate << 16,
		preSkip:    uint32(h.PreSkip), //nolint:gosec // ParseHead read the pre-skip from 16 bits.
		roll:       true,
	}
}

// streamInfoLen is the size of a STREAMINFO block's body.
const streamInfoLen = 34

// flacTrack returns the track of a FLAC stream whose STREAMINFO block
// body is info, or nil if info is not one: the configuration box holds
// STREAMINFO alone, marked as the last metadata block.
func flacTrack(info []byte) *track {
	if len(info) < streamInfoLen {
		return nil
	}
	info = info[:streamInfoLen]
	rate, channels, bits := flac.StreamInfoFormat(info)
	if rate <= 0 || channels <= 0 || bits <= 0 {
		return nil
	}
	dfla := []byte{0, 0, 0, 0, 0x80, 0, 0, streamInfoLen}
	dfla = append(dfla, info...)
	return &track{
		key:        fmt.Sprintf("codec=flac sample_rate=%d channels=%d bits_per_sample=%d", rate, channels, bits),
		codecs:     "fLaC",
		entry:      "fLaC",
		config:     appendBox(nil, "dfLa", dfla),
		timescale:  uint32(rate),     //nolint:gosec // STREAMINFO gives the rate in 20 bits.
		channels:   uint16(channels), //nolint:gosec // STREAMINFO gives the channel count in 3 bits.
		sampleSize: uint16(bits),     //nolint:gosec // STREAMINFO gives the sample size in 5 bits.
		rate:       entryRate(rate),
	}
}

// entryRate returns the sample entry's rate, in 16.16 fixed point, for
// a FLAC stream at rate Hz. A rate too high for 16 bits is divided by
// the smallest power of two that brings it within them, or written as
// 65535 when none gives a whole number; the configuration box holds the
// real rate.
func entryRate(rate int) uint32 {
	for r := rate; r > 0; r /= 2 {
		if r <= math.MaxUint16 {
			return uint32(r) << 16
		}
		if r%2 != 0 {
			break
		}
	}
	return math.MaxUint16 << 16
}

// ticksAt returns t in units of a clock at rate Hz, rounded down, and 0
// for a negative t.
func ticksAt(t time.Duration, rate uint32) uint64 {
	t = max(t, 0)
	return uint64(t/time.Second)*uint64(rate) + uint64(t%time.Second)*uint64(rate)/uint64(time.Second)
}

// sample is one Opus packet or FLAC frame: an MP4 sample.
type sample struct {
	data []byte
	// samples is its duration in the track's timescale.
	samples uint32
}

// appendBox appends a box of type typ holding body.
func appendBox(dst []byte, typ string, body []byte) []byte {
	dst = binary.BigEndian.AppendUint32(dst, uint32(8+len(body))) //nolint:gosec // Boxes here are far below 4 GiB.
	dst = append(dst, typ...)
	return append(dst, body...)
}

// startBox appends the header of a box of type typ whose size is not
// known yet and returns where it starts, for endBox.
func startBox(dst []byte, typ string) ([]byte, int) {
	at := len(dst)
	dst = append(dst, 0, 0, 0, 0)
	return append(dst, typ...), at
}

// endBox writes the size of the box that starts at at.
func endBox(dst []byte, at int) []byte {
	binary.BigEndian.PutUint32(dst[at:], uint32(len(dst)-at)) //nolint:gosec // Boxes here are far below 4 GiB.
	return dst
}

// fullBox appends the version and flags of a full box.
func fullBox(dst []byte, version byte, flags uint32) []byte {
	return append(dst, version, byte(flags>>16), byte(flags>>8), byte(flags)) //nolint:gosec // The flags are 24 bits, cut into bytes on purpose.
}

// matrix is the unity transformation matrix of mvhd and tkhd.
var matrix = []byte{
	0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0,
	0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0,
	0, 0, 0, 0, 0, 0, 0, 0, 0x40, 0, 0, 0,
}

// initSegment returns the initialization segment of t: ftyp and a moov
// with one audio track and no samples, extended by movie fragments.
func (t *track) initSegment() []byte {
	// iso6 for tfdt version 1 and default-base-is-moof, iso2 for sample
	// groups, isom for the FLAC mapping.
	b := appendBox(nil, "ftyp", []byte("iso6\x00\x00\x00\x00iso6iso2isom"))
	b, moov := startBox(b, "moov")

	b, mvhd := startBox(b, "mvhd")
	b = fullBox(b, 0, 0)
	b = binary.BigEndian.AppendUint32(b, 0) // Creation time.
	b = binary.BigEndian.AppendUint32(b, 0) // Modification time.
	b = binary.BigEndian.AppendUint32(b, t.timescale)
	b = binary.BigEndian.AppendUint32(b, 0)          // Duration: unknown.
	b = binary.BigEndian.AppendUint32(b, 0x00010000) // Rate 1.0.
	b = binary.BigEndian.AppendUint16(b, 0x0100)     // Volume 1.0.
	b = append(b, make([]byte, 10)...)
	b = append(b, matrix...)
	b = append(b, make([]byte, 24)...)      // Pre-defined.
	b = binary.BigEndian.AppendUint32(b, 2) // Next track ID.
	b = endBox(b, mvhd)

	b, trak := startBox(b, "trak")
	b, tkhd := startBox(b, "tkhd")
	b = fullBox(b, 0, 3)                    // Enabled, in the movie.
	b = append(b, make([]byte, 8)...)       // Creation and modification times.
	b = binary.BigEndian.AppendUint32(b, 1) // Track ID.
	b = append(b, make([]byte, 4)...)
	b = binary.BigEndian.AppendUint32(b, 0) // Duration.
	b = append(b, make([]byte, 8)...)
	b = append(b, 0, 0, 0, 0)                    // Layer and alternate group.
	b = binary.BigEndian.AppendUint16(b, 0x0100) // Volume 1.0.
	b = append(b, 0, 0)
	b = append(b, matrix...)
	b = append(b, make([]byte, 8)...) // Width and height.
	b = endBox(b, tkhd)
	if t.roll {
		// The Opus mapping requires an edit list, which drops the
		// pre-skip; its duration is unknown in a live stream.
		var edts, elst int
		b, edts = startBox(b, "edts")
		b, elst = startBox(b, "elst")
		b = fullBox(b, 0, 0)
		b = binary.BigEndian.AppendUint32(b, 1)
		b = binary.BigEndian.AppendUint32(b, 0) // Segment duration.
		b = binary.BigEndian.AppendUint32(b, t.preSkip)
		b = binary.BigEndian.AppendUint32(b, 0x00010000) // Media rate 1.
		b = endBox(b, elst)
		b = endBox(b, edts)
	}
	b, mdia := startBox(b, "mdia")
	b, mdhd := startBox(b, "mdhd")
	b = fullBox(b, 0, 0)
	b = append(b, make([]byte, 8)...)
	b = binary.BigEndian.AppendUint32(b, t.timescale)
	b = binary.BigEndian.AppendUint32(b, 0)
	b = binary.BigEndian.AppendUint16(b, 0x55C4) // Language: und.
	b = append(b, 0, 0)
	b = endBox(b, mdhd)
	b, hdlr := startBox(b, "hdlr")
	b = fullBox(b, 0, 0)
	b = append(b, 0, 0, 0, 0)
	b = append(b, "soun"...)
	b = append(b, make([]byte, 12)...)
	b = append(b, "Skywave\x00"...)
	b = endBox(b, hdlr)
	b, minf := startBox(b, "minf")
	b = appendBox(b, "smhd", make([]byte, 8))
	b, dinf := startBox(b, "dinf")
	b, dref := startBox(b, "dref")
	b = fullBox(b, 0, 0)
	b = binary.BigEndian.AppendUint32(b, 1)
	b = appendBox(b, "url ", []byte{0, 0, 0, 1}) // Self-contained.
	b = endBox(b, dref)
	b = endBox(b, dinf)
	b, stbl := startBox(b, "stbl")
	b, stsd := startBox(b, "stsd")
	b = fullBox(b, 0, 0)
	b = binary.BigEndian.AppendUint32(b, 1)
	b, entry := startBox(b, t.entry)
	b = append(b, make([]byte, 6)...)
	b = binary.BigEndian.AppendUint16(b, 1) // Data reference index.
	b = append(b, make([]byte, 8)...)
	b = binary.BigEndian.AppendUint16(b, t.channels)
	b = binary.BigEndian.AppendUint16(b, t.sampleSize)
	b = append(b, 0, 0, 0, 0)
	b = binary.BigEndian.AppendUint32(b, t.rate)
	b = append(b, t.config...)
	b = endBox(b, entry)
	b = endBox(b, stsd)
	for _, empty := range []string{"stts", "stsc", "stco"} {
		b = appendBox(b, empty, make([]byte, 8))
	}
	b = appendBox(b, "stsz", make([]byte, 12))
	b = endBox(b, stbl)
	b = endBox(b, minf)
	b = endBox(b, mdia)
	b = endBox(b, trak)

	b, mvex := startBox(b, "mvex")
	b, trex := startBox(b, "trex")
	b = fullBox(b, 0, 0)
	b = binary.BigEndian.AppendUint32(b, 1) // Track ID.
	b = binary.BigEndian.AppendUint32(b, 1) // Sample description index.
	b = append(b, make([]byte, 12)...)      // Duration, size and flags: every sample is a sync sample.
	b = endBox(b, trex)
	b = endBox(b, mvex)
	return endBox(b, moov)
}

// rollDistance returns the roll recovery distance of an Opus track whose
// packets last samples each: minus the number of packets that cover 80
// ms.
func rollDistance(samples uint32) int16 {
	if samples == 0 {
		return -1
	}
	n := (opusRoll + samples - 1) / samples
	return -int16(min(n, math.MaxInt16))
}

// appendFragment appends a media segment of samples to dst: one movie
// fragment numbered seq, whose first sample decodes at decodeTime in
// the track's timescale, and its media data.
func (t *track) appendFragment(dst []byte, seq uint32, decodeTime uint64, samples []sample) []byte {
	b, moof := startBox(dst, "moof")
	b = appendBox(b, "mfhd", binary.BigEndian.AppendUint32([]byte{0, 0, 0, 0}, seq))
	b, traf := startBox(b, "traf")
	// default-base-is-moof: data offsets count from the moof's start.
	b = appendBox(b, "tfhd", []byte{0, 0x02, 0, 0, 0, 0, 0, 1})
	b, tfdt := startBox(b, "tfdt")
	b = fullBox(b, 1, 0)
	b = binary.BigEndian.AppendUint64(b, decodeTime)
	b = endBox(b, tfdt)
	b, trun := startBox(b, "trun")
	// Data offset, sample durations and sample sizes.
	b = fullBox(b, 0, 0x000301)
	b = binary.BigEndian.AppendUint32(b, uint32(len(samples))) //nolint:gosec // A segment holds far fewer.
	offsetAt := len(b)
	b = append(b, 0, 0, 0, 0)
	for _, s := range samples {
		b = binary.BigEndian.AppendUint32(b, s.samples)
		b = binary.BigEndian.AppendUint32(b, uint32(len(s.data))) //nolint:gosec // A packet or frame is far below 4 GiB.
	}
	b = endBox(b, trun)
	if t.roll && len(samples) > 0 {
		// Every sample belongs to the fragment's own roll recovery
		// group, the first in its sgpd: index 0x10001.
		var sgpd, sbgp int
		b, sgpd = startBox(b, "sgpd")
		b = fullBox(b, 1, 0)
		b = append(b, "roll"...)
		b = binary.BigEndian.AppendUint32(b, 2) // Default length.
		b = binary.BigEndian.AppendUint32(b, 1)
		b = binary.BigEndian.AppendUint16(b, uint16(rollDistance(samples[0].samples))) //nolint:gosec // The two's complement of a negative distance.
		b = endBox(b, sgpd)
		b, sbgp = startBox(b, "sbgp")
		b = fullBox(b, 0, 0)
		b = append(b, "roll"...)
		b = binary.BigEndian.AppendUint32(b, 1)
		b = binary.BigEndian.AppendUint32(b, uint32(len(samples))) //nolint:gosec // A segment holds far fewer.
		b = binary.BigEndian.AppendUint32(b, 0x10001)
		b = endBox(b, sbgp)
	}
	b = endBox(b, traf)
	b = endBox(b, moof)
	binary.BigEndian.PutUint32(b[offsetAt:], uint32(len(b)-moof+8)) //nolint:gosec // The moof is small.
	size := 8
	for _, s := range samples {
		size += len(s.data)
	}
	b = binary.BigEndian.AppendUint32(b, uint32(size))
	b = append(b, "mdat"...)
	for _, s := range samples {
		b = append(b, s.data...)
	}
	return b
}
