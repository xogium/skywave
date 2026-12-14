// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package ogg parses Ogg pages, as defined in RFC 3533, and the packets
// they carry. It does no I/O and keeps no state.
package ogg

import (
	"encoding/binary"
	"iter"

	"github.com/xogium/skywave/internal/codec"
)

// Page header layout, from RFC 3533 section 6.
const (
	// headerLen is the size of the fixed part of a page header; the
	// segment table follows it.
	headerLen = 27
	// MaxPageLen is the largest page possible: a full segment table of
	// 255 segments of 255 bytes each.
	MaxPageLen = headerLen + 255 + 255*255
	// crcOffset is where the page's CRC is stored.
	crcOffset = 22
)

// Header type flags.
const (
	flagContinued = 0x01
	flagBOS       = 0x02
	flagEOS       = 0x04
	flagsKnown    = flagContinued | flagBOS | flagEOS
)

var capture = [4]byte{'O', 'g', 'g', 'S'}

// Page describes an Ogg page.
type Page struct {
	// Length is the size of the whole page in bytes.
	Length int
	// Granule is the page's granule position, whose meaning depends on
	// the codec; -1 means no packet ends on the page.
	Granule int64
	// Serial is the serial number of the logical stream the page
	// belongs to.
	Serial uint32
	// Sequence is the page's sequence number within its logical stream.
	Sequence uint32

	flags    byte
	segments []byte // The lacing values, aliasing the parsed bytes.
}

// Continued reports whether the page's first packet began on an earlier
// page.
func (p Page) Continued() bool { return p.flags&flagContinued != 0 }

// BOS reports whether the page is the first of its logical stream.
func (p Page) BOS() bool { return p.flags&flagBOS != 0 }

// EOS reports whether the page is the last of its logical stream.
func (p Page) EOS() bool { return p.flags&flagEOS != 0 }

// Parse parses the Ogg page at the start of b and checks its CRC. It
// returns Short when b ends before the page does, and Invalid when b does
// not start with a whole, intact page.
func Parse(b []byte) (Page, codec.Status) {
	for i := range capture {
		if i >= len(b) {
			return Page{}, codec.Short
		}
		if b[i] != capture[i] {
			return Page{}, codec.Invalid
		}
	}
	if len(b) < headerLen {
		return Page{}, codec.Short
	}
	if b[4] != 0 || b[5]&^flagsKnown != 0 {
		return Page{}, codec.Invalid
	}
	n := int(b[26])
	if len(b) < headerLen+n {
		return Page{}, codec.Short
	}
	segments := b[headerLen : headerLen+n]
	length := headerLen + n
	for _, v := range segments {
		length += int(v)
	}
	if len(b) < length {
		return Page{}, codec.Short
	}
	if crc(b[:length]) != binary.LittleEndian.Uint32(b[crcOffset:]) {
		return Page{}, codec.Invalid
	}
	return Page{
		Length:   length,
		Granule:  int64(binary.LittleEndian.Uint64(b[6:])), //nolint:gosec // The granule position is a signed 64-bit field; -1 is meaningful.
		Serial:   binary.LittleEndian.Uint32(b[14:]),
		Sequence: binary.LittleEndian.Uint32(b[18:]),
		flags:    b[5],
		segments: segments,
	}, codec.Valid
}

// ParseFunc parses the page at the start of b for a codec.Splitter.
// Pages carry their own lengths and CRCs, so every page has the same
// Key: a change of logical stream is not a loss of sync. A page whose
// CRC matches proves itself, so it is marked Sure.
func ParseFunc(b []byte) (codec.Header, codec.Status) {
	p, st := Parse(b)
	if st != codec.Valid {
		return codec.Header{}, st
	}
	return codec.Header{Length: p.Length, Sure: true}, codec.Valid
}

// Fragment is the part of one packet that a page carries.
type Fragment struct {
	// Data is the packet's bytes on this page.
	Data []byte
	// Starts reports whether the packet begins on this page; Ends,
	// whether it ends on this page.
	Starts, Ends bool
}

// Fragments returns the packet fragments of the page p, which parsed
// page, in order. A packet whose last lacing value is 255 continues on
// the next page.
func (p Page) Fragments(page []byte) iter.Seq[Fragment] {
	return func(yield func(Fragment) bool) {
		at := headerLen + len(p.segments)
		start := at
		starts := !p.Continued()
		for i, v := range p.segments {
			at += int(v)
			if v == 255 && i < len(p.segments)-1 {
				continue
			}
			f := Fragment{Data: page[start:at:at], Starts: starts, Ends: v < 255}
			if !yield(f) {
				return
			}
			start, starts = at, true
		}
	}
}

// crcTable is the table for the CRC of RFC 3533: polynomial 0x04C11DB7,
// not reflected, starting at 0, with no final XOR.
var crcTable = func() (t [256]uint32) {
	for i := range t {
		r := uint32(i) << 24
		for range 8 {
			if r&0x80000000 != 0 {
				r = r<<1 ^ 0x04C11DB7
			} else {
				r <<= 1
			}
		}
		t[i] = r
	}
	return t
}()

// SetSerial changes the serial number of page, a whole page that Parse
// accepts, to serial, and updates its CRC.
func SetSerial(page []byte, serial uint32) {
	binary.LittleEndian.PutUint32(page[14:], serial)
	binary.LittleEndian.PutUint32(page[crcOffset:], crc(page))
}

// SetEOS marks page, a whole page that Parse accepts, as the last of its
// logical stream, and updates its CRC. Some players, such as Apple's, miss
// the end of a link whose last page holds no packets, as Tracker.End's
// do, and stop there; so where the last page of audio is still at hand,
// it should end the link.
func SetEOS(page []byte) {
	page[5] |= flagEOS
	binary.LittleEndian.PutUint32(page[crcOffset:], crc(page))
}

// Serials returns the serial numbers of the whole pages at the start of
// b, in order, with repeats, stopping at the first byte that does not
// start one.
func Serials(b []byte) []uint32 {
	var serials []uint32
	for len(b) > 0 {
		p, st := Parse(b)
		if st != codec.Valid {
			break
		}
		serials = append(serials, p.Serial)
		b = b[p.Length:]
	}
	return serials
}

// crc returns the CRC of page, computed with the CRC field as zero.
func crc(page []byte) uint32 {
	var c uint32
	for i, v := range page {
		if i >= crcOffset && i < crcOffset+4 {
			v = 0
		}
		c = c<<8 ^ crcTable[byte(c>>24)^v]
	}
	return c
}
