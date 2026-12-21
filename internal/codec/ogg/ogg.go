// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package ogg parses Ogg pages, as defined in RFC 3533, and the packets
// they carry. It does no I/O and keeps no state.
package ogg

import (
	"bytes"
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
	p, st := parseHeader(b)
	if st == codec.Valid && !p.intact(b) {
		return Page{}, codec.Invalid
	}
	return p, st
}

// parseHeader does what Parse does, but does not check the CRC.
func parseHeader(b []byte) (Page, codec.Status) {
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
	return Page{
		Length:   length,
		Granule:  int64(binary.LittleEndian.Uint64(b[6:])), //nolint:gosec // The granule position is a signed 64-bit field; -1 is meaningful.
		Serial:   binary.LittleEndian.Uint32(b[14:]),
		Sequence: binary.LittleEndian.Uint32(b[18:]),
		flags:    b[5],
		segments: segments,
	}, codec.Valid
}

// intact reports whether the CRC of p, whose header starts b, matches.
func (p Page) intact(b []byte) bool {
	return crc(b[:p.Length]) == binary.LittleEndian.Uint32(b[crcOffset:])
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

// Limits on the work that fake page headers can cause: see NewParser.
const (
	// checkedPerByte is how many bytes of pages whose CRC does not match
	// are checked for each byte of the stream. A damaged stream has at
	// most one such page for each real one, so it needs about one.
	checkedPerByte = 16
	// maxCheckCredit is how many may be checked at once.
	maxCheckCredit = 1 << 20
)

// NewParser returns a ParseFunc for one stream, which limits how much
// time a stream made of fake page headers takes. While a splitter
// searches for a page it tries every byte, a header takes as few as 27,
// and only the CRC of the up to 65307 bytes that it claims shows that it
// is fake. Once such pages have used up what the stream's length
// allows, further ones are taken for fake unchecked until enough of the
// stream has gone by.
func NewParser() codec.ParseFunc {
	credit := maxCheckCredit
	return func(b []byte) (codec.Header, codec.Status) {
		p, st := parseHeader(b)
		if st == codec.Valid {
			switch {
			case credit <= 0:
				st = codec.Invalid
			case !p.intact(b):
				credit -= p.Length
				st = codec.Invalid
			}
		}
		switch st {
		case codec.Short:
			return codec.Header{}, st
		case codec.Invalid: // The splitter moves on by one byte.
			credit = min(credit+checkedPerByte, maxCheckCredit)
			return codec.Header{}, st
		}
		credit = min(credit+checkedPerByte*p.Length, maxCheckCredit)
		return codec.Header{Length: p.Length, Sure: true}, st
	}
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

// flacBlockAt is where the largest block size stands in the first packet
// of a FLAC stream in Ogg: after the 9 bytes of the mapping header,
// "fLaC", the 4 bytes of the block header and the smallest block size.
const flacBlockAt = 9 + 4 + 4 + 2

// LargestFLACBlock returns the largest block size, in samples, that the
// identification headers of the FLAC streams among the whole pages at the
// start of b give, or 0 when there is none.
func LargestFLACBlock(b []byte) int {
	largest := 0
	for len(b) > 0 {
		p, st := Parse(b)
		if st != codec.Valid {
			break
		}
		if p.BOS() {
			for f := range p.Fragments(b[:p.Length]) {
				if d := f.Data; bytes.HasPrefix(d, []byte("\x7fFLAC")) && len(d) >= flacBlockAt+2 {
					largest = max(largest, int(binary.BigEndian.Uint16(d[flacBlockAt:])))
				}
				break
			}
		}
		b = b[p.Length:]
	}
	return largest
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
