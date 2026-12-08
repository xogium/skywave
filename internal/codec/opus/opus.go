// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package opus reads what a server needs from Opus streams: the
// duration of a packet, from its TOC byte as RFC 6716 section 3.1
// describes, and the identification header of an Ogg Opus stream, as
// RFC 7845 section 5.1 lays it out. Nothing here decodes audio.
package opus

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// Rate is the rate of every Opus duration and granule position.
const Rate = 48000

// maxPacketSamples is the longest a packet may last: 120 ms.
const maxPacketSamples = 120 * Rate / 1000

// frameSamples is the duration of one frame, in samples at 48 kHz, for
// each of the 32 configurations of the TOC byte (RFC 6716 table 2):
// SILK at 10, 20, 40 and 60 ms for three bandwidths, hybrid at 10 and 20
// ms for two, then CELT at 2.5, 5, 10 and 20 ms for four.
var frameSamples = [32]int{
	480, 960, 1920, 2880, 480, 960, 1920, 2880, 480, 960, 1920, 2880,
	480, 960, 480, 960,
	120, 240, 480, 960, 120, 240, 480, 960, 120, 240, 480, 960, 120, 240, 480, 960,
}

// PacketSamples returns how many samples at 48 kHz the Opus packet p
// decodes to, from its TOC byte and, for a packet of code 3, its frame
// count byte. A multistream packet, as Ogg Opus carries for more than
// two channels, lasts as long as its first stream's packet, which comes
// first. It reports false for a packet that is empty, too short for its
// code, or longer than 120 ms.
func PacketSamples(p []byte) (int, bool) {
	if len(p) == 0 {
		return 0, false
	}
	toc := p[0]
	frame := frameSamples[toc>>3]
	var frames int
	switch toc & 3 {
	case 0:
		frames = 1
	case 1, 2:
		frames = 2
	default:
		if len(p) < 2 {
			return 0, false
		}
		frames = int(p[1] & 0x3F)
	}
	n := frames * frame
	if n == 0 || n > maxPacketSamples {
		return 0, false
	}
	return n, true
}

// Head is an Ogg Opus identification header.
type Head struct {
	// Channels is the output channel count.
	Channels int
	// PreSkip is how many samples at 48 kHz to drop from the start of
	// the decoded stream.
	PreSkip int
	// InputRate is the original sample rate, for information only.
	InputRate uint32
	// Gain is the output gain in Q7.8 dB.
	Gain int16
	// Family is the channel mapping family.
	Family int
	// Streams and Coupled are the stream and coupled stream counts, and
	// Mapping the channel mapping table, for a family other than 0. For
	// family 0 they are those it implies: one stream, coupled when
	// there are two channels, no table.
	Streams, Coupled int
	Mapping          []byte
}

// Errors of ParseHead.
var (
	errNotHead   = errors.New("the packet is not an Opus identification header")
	errVersion   = errors.New("the Opus identification header has a version Skywave does not know")
	errChannels  = errors.New("the Opus identification header gives no channels")
	errTruncated = errors.New("the Opus identification header ends before its channel mapping table")
)

// headLen is the size of an identification header without a channel
// mapping table.
const headLen = 19

// ParseHead parses the identification header packet p of an Ogg Opus
// stream. Its multi-byte fields are little-endian.
func ParseHead(p []byte) (Head, error) {
	if len(p) < headLen || string(p[:8]) != "OpusHead" {
		return Head{}, errNotHead
	}
	// A version's high four bits change only for incompatible headers.
	if p[8]>>4 != 0 {
		return Head{}, errVersion
	}
	h := Head{
		Channels:  int(p[9]),
		PreSkip:   int(binary.LittleEndian.Uint16(p[10:])),
		InputRate: binary.LittleEndian.Uint32(p[12:]),
		Gain:      int16(binary.LittleEndian.Uint16(p[16:])), //nolint:gosec // The output gain is a signed 16-bit field.
		Family:    int(p[18]),
	}
	if h.Channels == 0 {
		return Head{}, errChannels
	}
	if h.Family == 0 {
		if h.Channels > 2 {
			return Head{}, fmt.Errorf("the Opus identification header gives %d channels for mapping family 0, which allows at most 2", h.Channels)
		}
		h.Streams, h.Coupled = 1, h.Channels-1
		return h, nil
	}
	if len(p) < headLen+2+h.Channels {
		return Head{}, errTruncated
	}
	h.Streams, h.Coupled = int(p[19]), int(p[20])
	if h.Streams == 0 || h.Coupled > h.Streams {
		return Head{}, fmt.Errorf("the Opus identification header gives %d streams of which %d coupled, which is not a valid mapping", h.Streams, h.Coupled)
	}
	h.Mapping = p[21 : 21+h.Channels : 21+h.Channels]
	return h, nil
}
