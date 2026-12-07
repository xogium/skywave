// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package adts parses ADTS frame headers, the framing of AAC audio
// streams defined in ISO/IEC 13818-7 and ISO/IEC 14496-3. Streams served
// as audio/aac or audio/aacp use these frames.
package adts

import (
	"fmt"

	"github.com/xogium/skywave/internal/codec"
)

// Header sizes: the fixed and variable parts take 7 bytes, and a CRC
// adds 2 when protection is present.
const (
	headerLen    = 7
	headerLenCRC = 9
)

// samplesPerBlock is the number of samples per channel in one raw data
// block of AAC.
const samplesPerBlock = 1024

// sampleRates holds Hz by sampling frequency index; indexes 13 to 15 are
// reserved or escape values ADTS cannot use.
var sampleRates = [13]int{96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000, 7350}

// channelCounts holds channels by channel configuration; configuration
// 0 means a program config element in the payload says, which the
// header alone cannot tell.
var channelCounts = [8]int{0, 1, 2, 3, 4, 5, 6, 8}

// Parse parses the ADTS frame header at the start of b, or an ID3v2 tag,
// which it marks to be dropped. It is a codec.ParseFunc.
func Parse(b []byte) (codec.Header, codec.Status) {
	if len(b) > 0 && b[0] == 'I' {
		return codec.ID3v2(b)
	}
	if len(b) < 2 {
		if len(b) == 1 && b[0] != 0xFF {
			return codec.Header{}, codec.Invalid
		}
		return codec.Header{}, codec.Short
	}
	// Twelve sync bits, then the MPEG version bit and two layer bits,
	// which are always zero.
	if b[0] != 0xFF || b[1]&0xF6 != 0xF0 {
		return codec.Header{}, codec.Invalid
	}
	if len(b) < headerLen {
		return codec.Header{}, codec.Short
	}
	protected := b[1]&1 == 0
	profile := b[2] >> 6
	rateIndex := int(b[2]>>2) & 0xF
	channelConfig := int(b[2]&1)<<2 | int(b[3]>>6)
	length := int(b[3]&3)<<11 | int(b[4])<<3 | int(b[5]>>5)
	blocks := int(b[6]&3) + 1
	minLen := headerLen
	if protected {
		minLen = headerLenCRC
	}
	if rateIndex >= len(sampleRates) || length < minLen {
		return codec.Header{}, codec.Invalid
	}
	// The key holds the MPEG version bit, profile, sample rate and channel
	// configuration, which stay the same for the whole stream.
	key := uint32(b[1]>>3&1)<<12 | uint32(profile)<<8 | uint32(b[2]>>2&0xF)<<4 | uint32(b[2]&1)<<2 | uint32(b[3]>>6)
	return codec.Header{
		Length:     length,
		Samples:    samplesPerBlock * blocks,
		SampleRate: sampleRates[rateIndex],
		Channels:   channelCounts[channelConfig],
		Key:        key,
	}, codec.Valid
}

// DescribeKey returns the codec key fields of the frames whose header
// Key is key: the MPEG version, the profile, the sample rate and the
// channel configuration, which a listener's decoder keeps from one frame
// to the next.
func DescribeKey(key uint32) string {
	version := "4"
	if key>>12&1 == 1 {
		version = "2"
	}
	profiles := [4]string{"Main", "LC", "SSR", "LTP"}
	rate := 0
	if i := int(key >> 4 & 0xF); i < len(sampleRates) {
		rate = sampleRates[i]
	}
	return fmt.Sprintf("codec=aac mpeg_version=%s profile=%s sample_rate=%d channel_configuration=%d", version, profiles[key>>8&3], rate, key&7)
}
