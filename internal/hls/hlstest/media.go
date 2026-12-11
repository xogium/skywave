// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package hlstest

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"
	"unicode/utf8"
)

// Timestamp returns the 90 kHz timestamp at the start of a packed audio
// segment, failing t unless the segment starts with an ID3 tag holding
// the PRIV frame of RFC 8216 section 3.4. It returns the timestamp and
// the audio after the tag.
func Timestamp(t testing.TB, seg []byte) (uint64, []byte) {
	t.Helper()
	const owner = "com.apple.streaming.transportStreamTimestamp\x00"
	if len(seg) < 10 || string(seg[:3]) != "ID3" {
		t.Fatalf("the segment does not start with an ID3 tag")
	}
	size := syncsafe(seg[6:10])
	if 10+size > len(seg) {
		t.Fatalf("the segment's ID3 tag claims %d bytes but the segment has %d", size, len(seg))
	}
	body := seg[10 : 10+size]
	for len(body) >= 10 {
		id, n := string(body[:4]), syncsafe(body[4:8])
		if 10+n > len(body) {
			break
		}
		data := body[10 : 10+n]
		if id == "PRIV" && strings.HasPrefix(string(data), owner) && len(data) == len(owner)+8 {
			ts := binary.BigEndian.Uint64(data[len(owner):])
			if ts >= 1<<33 {
				t.Fatalf("the timestamp %d does not fit in 33 bits", ts)
			}
			return ts, seg[10+size:]
		}
		body = body[10+n:]
	}
	t.Fatalf("the segment's ID3 tag has no transportStreamTimestamp PRIV frame")
	return 0, nil
}

// DecodeTime returns the decode time of the first sample of an fMP4
// media segment, from the tfdt box of its movie fragment, failing t
// unless the segment is one movie fragment followed by its media data.
func DecodeTime(t testing.TB, seg []byte) uint64 {
	t.Helper()
	moof := child(t, seg, "moof")
	if moof == nil || child(t, seg, "mdat") == nil {
		t.Fatalf("the segment is not a moof box and an mdat box")
	}
	traf := child(t, moof, "traf")
	tfdt := child(t, traf, "tfdt")
	switch {
	case len(tfdt) == 12 && tfdt[0] == 1:
		return binary.BigEndian.Uint64(tfdt[4:])
	case len(tfdt) == 8 && tfdt[0] == 0:
		return uint64(binary.BigEndian.Uint32(tfdt[4:]))
	}
	t.Fatalf("the segment's traf has no valid tfdt box")
	return 0
}

// child returns the body of the first box of type typ among the boxes
// that make up b, or nil, failing t if a box's size is out of range.
func child(t testing.TB, b []byte, typ string) []byte {
	t.Helper()
	for len(b) >= 8 {
		size := int(binary.BigEndian.Uint32(b))
		if size < 8 || size > len(b) {
			t.Fatalf("a %q box claims %d bytes, but %d remain", b[4:8], size, len(b))
		}
		if string(b[4:8]) == typ {
			return b[8:size]
		}
		b = b[size:]
	}
	return nil
}

// syncsafe decodes a four-byte ID3v2 syncsafe integer.
func syncsafe(b []byte) int {
	return int(b[0])<<21 | int(b[1])<<14 | int(b[2])<<7 | int(b[3])
}

// Metadata reads the ID3v2.4 tag at the start of rest, what Timestamp
// leaves of a packed audio segment, and returns its frames and what
// follows it. Without a tag there, it returns no frames and rest.
func Metadata(t testing.TB, rest []byte) (map[string]string, []byte) {
	t.Helper()
	if len(rest) < 10 || string(rest[:3]) != "ID3" {
		return nil, rest
	}
	size := syncsafe(rest[6:10])
	if rest[3] != 4 || 10+size > len(rest) {
		t.Fatalf("the metadata tag is not ID3v2.4 or claims %d bytes but %d remain", size, len(rest)-10)
	}
	return Frames(t, rest[:10+size]), rest[10+size:]
}

// EmsgMetadata returns the frames of the ID3 tag in the emsg box before
// an fMP4 segment's movie fragment, checking that the box follows AOM's
// carriage of ID3 in CMAF and is timed at the segment's decode time, or
// nil when the segment has none.
func EmsgMetadata(t testing.TB, seg []byte) map[string]string {
	t.Helper()
	emsg := child(t, seg, "emsg")
	if emsg == nil {
		return nil
	}
	if len(seg) < 8 || string(seg[4:8]) != "emsg" {
		t.Fatalf("the emsg box is not the segment's first box")
	}
	const scheme = "https://aomedia.org/emsg/ID3\x00\x00"
	if len(emsg) < 24+len(scheme) || emsg[0] != 1 || string(emsg[24:24+len(scheme)]) != scheme {
		t.Fatalf("the emsg box is not version 1 with the ID3 scheme and an empty value: %x", emsg)
	}
	if at := binary.BigEndian.Uint64(emsg[8:]); at != DecodeTime(t, seg[binary.BigEndian.Uint32(seg):]) {
		t.Fatalf("the emsg box is timed at %d, not at the segment's decode time", at)
	}
	return Frames(t, emsg[24+len(scheme):])
}

// Frames returns the text frames of an ID3v2.4 tag, whole, by their ID,
// as UTF-8 text without the terminating zero byte, and WXXX frames as
// their URL, failing t unless each is well formed.
func Frames(t testing.TB, tag []byte) map[string]string {
	t.Helper()
	if len(tag) < 10 || string(tag[:3]) != "ID3" || tag[3] != 4 || syncsafe(tag[6:10]) != len(tag)-10 {
		t.Fatalf("not a whole ID3v2.4 tag: %x", tag)
	}
	frames := make(map[string]string)
	for body := tag[10:]; len(body) > 0; {
		if len(body) < 10 {
			t.Fatalf("the ID3 tag ends inside a frame header")
		}
		id, n := string(body[:4]), syncsafe(body[4:8])
		if 10+n > len(body) || n < 1 {
			t.Fatalf("the ID3 frame %s claims %d bytes but %d remain", id, n, len(body)-10)
		}
		data := body[10 : 10+n]
		body = body[10+n:]
		if data[0] != 3 {
			t.Fatalf("the ID3 frame %s is not in UTF-8", id)
		}
		var v []byte
		switch {
		case id == "WXXX":
			_, url, ok := bytes.Cut(data[1:], []byte{0})
			if !ok {
				t.Fatalf("the WXXX frame has no description")
			}
			v = url
		case id[0] == 'T':
			text, ok := bytes.CutSuffix(data[1:], []byte{0})
			if !ok || bytes.IndexByte(text, 0) >= 0 {
				t.Fatalf("the ID3 frame %s does not hold one null-terminated string", id)
			}
			v = text
		default:
			continue
		}
		if !utf8.Valid(v) {
			t.Fatalf("the ID3 frame %s is not valid UTF-8", id)
		}
		frames[id] = string(v)
	}
	return frames
}
