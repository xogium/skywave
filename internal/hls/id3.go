// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package hls

import (
	"encoding/binary"
	"time"
)

// timestampOwner is the owner identifier of the ID3 PRIV frame that
// carries a packed audio segment's timestamp, as RFC 8216 section 3.4
// names it, with its terminating zero byte.
const timestampOwner = "com.apple.streaming.transportStreamTimestamp\x00"

// timestampTagLen is the length of the tag timestampTag returns: a
// 10-byte tag header, a 10-byte frame header, the owner and 8 bytes of
// timestamp.
const timestampTagLen = 10 + 10 + len(timestampOwner) + 8

// clockRate is the rate of MPEG-2 transport stream timestamps, which the
// PRIV frame carries.
const clockRate = 90000

// timestampTag appends to dst an ID3v2.4 tag holding one PRIV frame with
// the timestamp t, in 90 kHz units as a 33-bit number, which a packed
// audio segment must start with (RFC 8216 section 3.4).
func timestampTag(dst []byte, t time.Duration) []byte {
	const frameLen = len(timestampOwner) + 8
	dst = append(dst, 'I', 'D', '3', 4, 0, 0)
	dst = appendSyncsafe(dst, 10+frameLen)
	dst = append(dst, 'P', 'R', 'I', 'V')
	dst = appendSyncsafe(dst, frameLen)
	dst = append(dst, 0, 0)
	dst = append(dst, timestampOwner...)
	return binary.BigEndian.AppendUint64(dst, ticks(t)&(1<<33-1))
}

// ticks returns t in 90 kHz units, rounded down, and 0 for a negative t.
func ticks(t time.Duration) uint64 {
	t = max(t, 0)
	sec := uint64(t / time.Second)
	rest := uint64(t % time.Second)
	return sec*clockRate + rest*clockRate/uint64(time.Second)
}

// appendSyncsafe appends n, which must be below 2^28, as an ID3v2
// syncsafe integer: four bytes of seven bits each.
func appendSyncsafe(dst []byte, n int) []byte {
	return append(dst, byte(n>>21&0x7f), byte(n>>14&0x7f), byte(n>>7&0x7f), byte(n&0x7f))
}
