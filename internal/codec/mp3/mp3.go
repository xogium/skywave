// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package mp3 parses MPEG audio frame headers, layers I, II and III, as
// defined in ISO/IEC 11172-3 (MPEG-1) and ISO/IEC 13818-3 (MPEG-2 low
// sample rates), and the MPEG 2.5 extension to lower rates still.
// Streams served as audio/mpeg use these frames; most are layer III,
// that is MP3.
package mp3

import (
	"fmt"

	"github.com/xogium/skywave/internal/codec"
)

// headerLen is the size of a frame header.
const headerLen = 4

// Versions, as coded in the header's two version bits.
const (
	version25 = 0
	version2  = 2
	version1  = 3
)

// Layers, as coded in the header's two layer bits.
const (
	layer3 = 1
	layer2 = 2
	layer1 = 3
)

// bitrates holds kbit/s by [MPEG-1 or not][layer code][bitrate index].
// Index 0 is the free format, whose frame size the header does not give,
// and index 15 is invalid; both are rejected.
var bitrates = [2][4][15]int{
	{ // MPEG-2 and 2.5.
		{},
		{0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160},      // Layer III.
		{0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160},      // Layer II.
		{0, 32, 48, 56, 64, 80, 96, 112, 128, 144, 160, 176, 192, 224, 256}, // Layer I.
	},
	{ // MPEG-1.
		{},
		{0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320},     // Layer III.
		{0, 32, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 384},    // Layer II.
		{0, 32, 64, 96, 128, 160, 192, 224, 256, 288, 320, 352, 384, 416, 448}, // Layer I.
	},
}

// sampleRates holds Hz by [version code][sample rate index].
var sampleRates = [4][3]int{
	version25: {11025, 12000, 8000},
	version2:  {22050, 24000, 16000},
	version1:  {44100, 48000, 32000},
}

// Parse parses the MPEG audio frame header at the start of b, or an
// ID3v2 tag, which it marks to be dropped. It is a codec.ParseFunc.
func Parse(b []byte) (codec.Header, codec.Status) {
	if len(b) > 0 && b[0] == 'I' {
		return codec.ID3v2(b)
	}
	if len(b) < headerLen {
		if len(b) > 0 && b[0] != 0xFF || len(b) > 1 && b[1]&0xE0 != 0xE0 {
			return codec.Header{}, codec.Invalid
		}
		return codec.Header{}, codec.Short
	}
	if b[0] != 0xFF || b[1]&0xE0 != 0xE0 {
		return codec.Header{}, codec.Invalid
	}
	version := int(b[1]>>3) & 3
	layer := int(b[1]>>1) & 3
	bitrateIndex := int(b[2] >> 4)
	rateIndex := int(b[2]>>2) & 3
	padding := int(b[2]>>1) & 1
	mono := b[3]>>6 == 3
	emphasis := b[3] & 3
	if version == 1 || layer == 0 || bitrateIndex == 0 || bitrateIndex == 15 || rateIndex == 3 || emphasis == 2 {
		return codec.Header{}, codec.Invalid
	}
	mpeg1 := 0
	if version == version1 {
		mpeg1 = 1
	}
	bitrate := bitrates[mpeg1][layer][bitrateIndex] * 1000
	rate := sampleRates[version][rateIndex]

	var length, samples int
	switch layer {
	case layer1:
		length, samples = (12*bitrate/rate+padding)*4, 384
	case layer2:
		length, samples = 144*bitrate/rate+padding, 1152
	default:
		if mpeg1 == 1 {
			length, samples = 144*bitrate/rate+padding, 1152
		} else {
			length, samples = 72*bitrate/rate+padding, 576
		}
	}
	channels := 2
	if mono {
		channels = 1
	}
	// The key keeps version, layer, sample rate and whether the stream is
	// mono; the bitrate, padding and stereo mode may change per frame.
	key := uint32(version)<<8 | uint32(layer)<<6 | uint32(rateIndex)<<4 | uint32(channels)
	return codec.Header{Length: length, Samples: samples, SampleRate: rate, Channels: channels, Key: key}, codec.Valid
}

// DescribeKey returns the codec key fields of the frames whose header
// Key is key: the MPEG version, the layer, the sample rate and the
// channel count, which a listener's decoder keeps from one frame to the
// next.
func DescribeKey(key uint32) string {
	version := key >> 8 & 3
	names := [4]string{version25: "2.5", 1: "reserved", version2: "2", version1: "1"}
	layer := 4 - key>>6&3
	rate := sampleRates[version][key>>4&3]
	return fmt.Sprintf("codec=mpeg mpeg_version=%s layer=%d sample_rate=%d channels=%d", names[version], layer, rate, key&0xF)
}

// Silent reports whether frame, a whole MPEG audio frame, is layer III
// and codes digital silence: no granule of any channel holds scale
// factors or Huffman data, which part2_3_length says, so every
// frequency line is zero and a decoder outputs nothing but zeros, apart
// from what the previous frame left in its overlap. Layers I and II,
// and frames too short for their side information, report false. The
// side information follows the header and its optional CRC: in MPEG-1
// (ISO/IEC 11172-3) 9 bits of main_data_begin, private bits, 4 bits of
// scfsi per channel, then 59 bits per granule and channel, two
// granules; in MPEG-2 and 2.5 (ISO/IEC 13818-3) 8 bits of
// main_data_begin, private bits, then 63 bits per channel, one granule.
// Each granule and channel's bits start with its 12-bit part2_3_length.
func Silent(frame []byte) bool {
	h, st := Parse(frame)
	if st != codec.Valid || h.Length > len(frame) || int(frame[1]>>1)&3 != layer3 {
		return false
	}
	at := headerLen
	if frame[1]&1 == 0 {
		at += 2 // The CRC.
	}
	// The bits before the first granule's, the bits of each granule and
	// channel, and the granules.
	start, block, granules := 8+2, 63, 1
	if h.Channels == 1 {
		start = 8 + 1
	}
	if int(frame[1]>>3)&3 == version1 {
		start, block, granules = 9+3+4*2, 59, 2
		if h.Channels == 1 {
			start = 9 + 5 + 4
		}
	}
	r := codec.NewBits(frame[at:])
	r.Skip(start)
	for range granules * h.Channels {
		if r.Read(12) != 0 {
			return false
		}
		r.Skip(block - 12)
	}
	return !r.Over
}

// Standalone reports whether frame, a whole MPEG audio layer III frame,
// holds all of its own audio data, rather than starting in the frames
// before it: whether its side information's main_data_begin is zero. The
// field is 9 bits in MPEG-1 (ISO/IEC 11172-3) and 8 in MPEG-2 and 2.5
// (ISO/IEC 13818-3). Other layers, whose frames never share data, report
// false.
func Standalone(frame []byte) bool {
	h, st := Parse(frame)
	if st != codec.Valid || h.Skip || h.Length > len(frame) || int(frame[1]>>1)&3 != layer3 {
		return false
	}
	at := headerLen
	if frame[1]&1 == 0 {
		at += 2 // The CRC.
	}
	bits := 8
	if int(frame[1]>>3)&3 == version1 {
		bits = 9
	}
	r := codec.NewBits(frame[at:])
	return r.Read(bits) == 0 && !r.Over
}
