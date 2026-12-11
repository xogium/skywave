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

// Syntactic element IDs of a raw data block, ISO/IEC 14496-3 table
// 4.85.
const (
	idSCE = 0 // Single channel element.
	idCPE = 1 // Channel pair element.
	idCCE = 2 // Coupling channel element.
	idLFE = 3 // Low frequency effects channel element.
	idDSE = 4 // Data stream element.
	idPCE = 5 // Program config element.
	idFIL = 6 // Fill element.
	idEND = 7
)

// eightShort is the window sequence of eight short windows.
const eightShort = 2

// Silent reports whether frame, a whole ADTS frame, codes digital
// silence: every channel of every raw data block codes all its scale
// factor bands with the zero codebook, ZERO_HCB, so every spectral
// coefficient is zero and a decoder outputs nothing but zeros, apart
// from what the previous frame left in its overlap, and from spectral
// band replication, which rebuilds high frequencies from the low ones
// that are zero. It follows the syntax of ISO/IEC 14496-3 section
// 4.4.2 only as far as that takes: a frame with coupling channels, a
// program config element, prediction, pulse, TNS or gain control data,
// or several raw data blocks with a CRC, reports false, as does one it
// cannot parse.
func Silent(frame []byte) bool {
	h, st := Parse(frame)
	if st != codec.Valid || h.Length > len(frame) {
		return false
	}
	at, blocks := headerLen, int(frame[6]&3)+1
	if frame[1]&1 == 0 {
		if blocks > 1 {
			return false // Positions of each block precede them.
		}
		at = headerLenCRC
	}
	r := codec.NewBits(frame[at:h.Length])
	channels := 0
	for range blocks {
		n, ok := silentBlock(r)
		if !ok {
			return false
		}
		channels += n
		r.Align()
	}
	return channels > 0 && !r.Over
}

// silentBlock reads one raw data block and reports how many channels it
// holds and whether all of them are silent, as Silent describes.
func silentBlock(r *codec.Bits) (channels int, silent bool) {
	for !r.Over {
		switch r.Read(3) {
		case idSCE, idLFE:
			r.Skip(4) // element_instance_tag.
			if !silentChannel(r, nil) {
				return 0, false
			}
			channels++
		case idCPE:
			r.Skip(4)
			var shared *icsInfo
			if r.Read(1) == 1 { // common_window.
				info, ok := readICSInfo(r)
				if !ok {
					return 0, false
				}
				switch r.Read(2) { // ms_mask_present.
				case 1:
					r.Skip(info.groups * info.maxSFB)
				case 3:
					return 0, false
				}
				shared = &info
			}
			// Each call reads the next channel of the pair.
			for range 2 {
				if !silentChannel(r, shared) {
					return 0, false
				}
			}
			channels += 2
		case idDSE:
			r.Skip(4)
			align := r.Read(1) == 1
			n := r.ReadInt(8)
			if n == 255 {
				n += r.ReadInt(8)
			}
			if align {
				r.Align()
			}
			r.Skip(8 * n)
		case idFIL:
			n := r.ReadInt(4)
			if n == 15 {
				n += r.ReadInt(8) - 1
			}
			r.Skip(8 * n)
		case idEND:
			return channels, !r.Over
		default: // CCE, PCE.
			return 0, false
		}
	}
	return 0, false
}

// icsInfo is what ics_info says that the rest of a channel's syntax
// depends on.
type icsInfo struct {
	short          bool
	maxSFB, groups int
}

// readICSInfo reads ics_info, and reports false for prediction data,
// which Silent does not follow.
func readICSInfo(r *codec.Bits) (icsInfo, bool) {
	r.Skip(1) // ics_reserved_bit.
	info := icsInfo{short: r.Read(2) == eightShort, groups: 1}
	r.Skip(1) // window_shape.
	if info.short {
		info.maxSFB = r.ReadInt(4)
		grouping := r.Read(7)
		for i := range 7 {
			if grouping>>i&1 == 0 {
				info.groups++
			}
		}
		return info, true
	}
	info.maxSFB = r.ReadInt(6)
	return info, r.Read(1) == 0 // predictor_data_present.
}

// silentChannel reads an individual_channel_stream up to its spectral
// data and reports whether every band uses the zero codebook. info is
// the channel pair's shared ics_info, or nil when the channel has its
// own.
func silentChannel(r *codec.Bits, info *icsInfo) bool {
	r.Skip(8) // global_gain.
	if info == nil {
		own, ok := readICSInfo(r)
		if !ok {
			return false
		}
		info = &own
	}
	lenBits := 5
	if info.short {
		lenBits = 3
	}
	esc := 1<<lenBits - 1
	for range info.groups {
		for k := 0; k < info.maxSFB; {
			if r.Read(4) != 0 { // sect_cb: not ZERO_HCB.
				return false
			}
			n := 0
			for {
				inc := r.ReadInt(lenBits)
				n += inc
				if inc != esc || r.Over {
					break
				}
			}
			if n == 0 || r.Over {
				return false
			}
			k += n
			if k > info.maxSFB {
				return false
			}
		}
	}
	// With every band zero there are no scale factors and no spectral
	// data; pulse_data_present, tns_data_present and
	// gain_control_data_present must be off.
	return r.Read(3) == 0 && !r.Over
}
