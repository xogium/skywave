// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package hls

import (
	"encoding/binary"
	"time"

	"github.com/xogium/skywave/internal/meta"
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

// textFrames are the ID3 text frames a segment's metadata tag holds,
// with the field each comes from, as RSAS's segments carry them.
var textFrames = []struct{ id, field string }{
	{"TIT2", meta.FieldTitle},
	{"TPE1", meta.FieldArtist},
	{"TALB", "album"},
	{"TDRC", "year"},
}

// metadataTag appends to dst an ID3v2.4 tag that holds md: a UTF-8 text
// frame for each of textFrames whose field is set, TIT2 holding the
// song when there is no title field, and the artwork URL as a WXXX
// frame. It appends nothing when md has none of them.
func metadataTag(dst []byte, md *meta.Block) []byte {
	if md == nil {
		return dst
	}
	start := len(dst)
	dst = append(dst, 'I', 'D', '3', 4, 0, 0, 0, 0, 0, 0)
	for _, f := range textFrames {
		v := field(md, f.field)
		if f.id == "TIT2" && v == "" {
			v = md.Title()
		}
		if v == "" || (f.id == "TDRC" && !isID3Time(v)) {
			continue
		}
		dst = appendFrame(dst, f.id, []byte{3}, v, []byte{0})
	}
	if u := field(md, meta.FieldArtworkURL); u != "" {
		// UTF-8 with an empty description, then the URL, which ID3
		// stores in ISO-8859-1: bytes outside ASCII are escaped.
		dst = appendFrame(dst, "WXXX", []byte{3, 0}, latin1URL(u), nil)
	}
	if len(dst) == start+10 {
		return dst[:start]
	}
	// Fields are at most meta.MaxValue bytes each, so the tag stays far
	// below the 2^28 bytes a syncsafe size holds.
	copy(dst[start+6:start+10], appendSyncsafe(nil, len(dst)-start-10))
	return dst
}

// appendFrame appends an ID3v2.4 frame id whose body is head, v and
// tail.
func appendFrame(dst []byte, id string, head []byte, v string, tail []byte) []byte {
	dst = append(dst, id...)
	dst = appendSyncsafe(dst, len(head)+len(v)+len(tail))
	dst = append(dst, 0, 0)
	dst = append(dst, head...)
	dst = append(dst, v...)
	return append(dst, tail...)
}

// field returns the value of md's field name, or "".
func field(md *meta.Block, name string) string {
	for _, f := range md.Fields() {
		if f.Name == name {
			return f.Value
		}
	}
	return ""
}

// isID3Time reports whether v is a timestamp as ID3v2.4 TDRC holds it:
// yyyy, yyyy-MM, yyyy-MM-dd, yyyy-MM-ddTHH, yyyy-MM-ddTHH:mm or
// yyyy-MM-ddTHH:mm:ss.
func isID3Time(v string) bool {
	const layout = "dddd-dd-ddTdd:dd:dd"
	if len(v) > len(layout) {
		return false
	}
	switch len(v) {
	case 4, 7, 10, 13, 16, 19:
	default:
		return false
	}
	for i := range len(v) {
		c, want := v[i], layout[i]
		if want == 'd' {
			if c < '0' || c > '9' {
				return false
			}
		} else if c != want {
			return false
		}
	}
	return true
}

// latin1URL returns u with every byte outside printable ASCII escaped as
// %XX, so that it can be stored in ISO-8859-1.
func latin1URL(u string) string {
	const hex = "0123456789ABCDEF"
	var b []byte
	for i := range len(u) {
		c := u[i]
		if c > ' ' && c < 0x7F {
			if b != nil {
				b = append(b, c)
			}
			continue
		}
		if b == nil {
			b = append([]byte(nil), u[:i]...)
		}
		b = append(b, '%', hex[c>>4], hex[c&15])
	}
	if b == nil {
		return u
	}
	return string(b)
}

// emsgID3Scheme is the scheme of an emsg box that carries an ID3 tag,
// as AOM's "Carriage of ID3 Timed Metadata in CMAF" names it.
const emsgID3Scheme = "https://aomedia.org/emsg/ID3"

// appendEmsg appends to dst a version 1 emsg box carrying the ID3 tag
// tag at presentation time at, in timescale units, with event id id
// and an unknown duration.
func appendEmsg(dst []byte, timescale uint32, at uint64, id uint32, tag []byte) []byte {
	b, emsg := startBox(dst, "emsg")
	b = fullBox(b, 1, 0)
	b = binary.BigEndian.AppendUint32(b, timescale)
	b = binary.BigEndian.AppendUint64(b, at)
	b = binary.BigEndian.AppendUint32(b, 0xFFFFFFFF)
	b = binary.BigEndian.AppendUint32(b, id)
	b = append(b, emsgID3Scheme...)
	b = append(b, 0, 0) // The scheme's end, then an empty value.
	b = append(b, tag...)
	return endBox(b, emsg)
}
