// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package oggtest builds Ogg pages for tests, following RFC 3533.
package oggtest

import (
	"bytes"
	"encoding/binary"
)

// Header type flags of a page.
const (
	Continued = 0x01
	BOS       = 0x02
	EOS       = 0x04
)

// Page returns an Ogg page of the logical stream serial with the given
// flags, granule position, sequence number and packets. The last packet
// is left open, continuing on the next page, when open is set; a packet
// that is a multiple of 255 bytes long gets its terminating zero lacing
// value otherwise. It panics if the packets do not fit in one page.
func Page(serial, seq uint32, flags byte, granule int64, open bool, packets ...[]byte) []byte {
	var lacing, body []byte
	for i, p := range packets {
		n := len(p)
		for n >= 255 {
			lacing = append(lacing, 255)
			n -= 255
		}
		if !open || i < len(packets)-1 {
			lacing = append(lacing, byte(n)) //nolint:gosec // n is below 255 here.
		} else if n > 0 {
			panic("oggtest: an open packet must be a multiple of 255 bytes")
		}
		body = append(body, p...)
	}
	if len(lacing) > 255 {
		panic("oggtest: the packets do not fit in one page")
	}
	b := []byte("OggS")
	b = append(b, 0, flags)
	b = binary.LittleEndian.AppendUint64(b, uint64(granule)) //nolint:gosec // The granule position is stored as its two's complement.
	b = binary.LittleEndian.AppendUint32(b, serial)
	b = binary.LittleEndian.AppendUint32(b, seq)
	b = append(b, 0, 0, 0, 0, byte(len(lacing))) //nolint:gosec // At most 255, checked above.
	b = append(b, lacing...)
	b = append(b, body...)
	binary.LittleEndian.PutUint32(b[22:], CRC(b))
	return b
}

// CRC returns the Ogg CRC of b, which must have its CRC field zeroed:
// polynomial 0x04C11DB7, unreflected, starting at 0, with no final XOR.
// It works bit by bit, unlike package ogg's table, so each checks the
// other.
func CRC(b []byte) uint32 {
	var c uint32
	for _, v := range b {
		c ^= uint32(v) << 24
		for range 8 {
			if c&0x80000000 != 0 {
				c = c<<1 ^ 0x04C11DB7
			} else {
				c <<= 1
			}
		}
	}
	return c
}

// Repair gives every whole page of stream its right checksum, so that a
// fuzzer's changes reach the code behind the check.
func Repair(stream []byte) {
	const headerLen, crcOffset = 27, 22
	for at := 0; at+headerLen <= len(stream); {
		b := stream[at:]
		if !bytes.HasPrefix(b, []byte("OggS")) {
			at++
			continue
		}
		n := headerLen + int(b[headerLen-1])
		if n > len(b) {
			return
		}
		for _, v := range b[headerLen:n] {
			n += int(v)
		}
		if n > len(b) {
			return
		}
		clear(b[crcOffset : crcOffset+4])
		binary.LittleEndian.PutUint32(b[crcOffset:], CRC(b[:n]))
		at += n
	}
}

// OpusSecond returns the packets of one second of Opus, 50 of 20 ms, the
// first of which holds v so that one second can be told from another.
func OpusSecond(v byte) [][]byte {
	packets := make([][]byte, 50)
	for i := range packets {
		packets[i] = []byte{0xF8, 0}
	}
	packets[0] = []byte{0xF8, v}
	return packets
}
