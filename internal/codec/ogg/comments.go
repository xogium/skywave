// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package ogg

import (
	"bytes"
	"encoding/binary"
	"strings"
)

// flacVorbisComment is the FLAC metadata block type of a Vorbis comment.
const flacVorbisComment = 4

// commentBody returns the Vorbis comment structure inside packet, a
// header packet of a logical stream of codec, and whether packet is the
// stream's comment header: for Opus, an OpusTags packet (RFC 7845); for
// Vorbis, the comment header of the Vorbis I specification; for FLAC, a
// VORBIS_COMMENT metadata block (RFC 9639); for Speex, the second header
// packet, which is the structure itself.
func commentBody(codec string, index int, packet []byte) ([]byte, bool) {
	switch codec {
	case "opus":
		return bytes.CutPrefix(packet, []byte("OpusTags"))
	case "vorbis":
		return bytes.CutPrefix(packet, []byte("\x03vorbis"))
	case "flac":
		if index == 0 || len(packet) < 4 || packet[0]&0x7F != flacVorbisComment {
			return nil, false
		}
		return packet[4:], true
	case "speex":
		return packet, index == 1
	}
	return nil, false
}

// Title returns the title a Vorbis comment structure gives, as
// "Artist - Title" when it has both an ARTIST and a TITLE field, or
// whichever of the two it has, using the first value of each. It
// reports false when the structure has neither or is malformed.
func Title(body []byte) (string, bool) {
	_, rest, ok := lengthPrefixed(body) // The vendor string.
	if !ok || len(rest) < 4 {
		return "", false
	}
	n := binary.LittleEndian.Uint32(rest)
	rest = rest[4:]
	var artist, title string
	for range n {
		var field []byte
		field, rest, ok = lengthPrefixed(rest)
		if !ok {
			return "", false
		}
		name, value, found := strings.Cut(string(field), "=")
		switch {
		case !found:
		case artist == "" && strings.EqualFold(name, "ARTIST"):
			artist = value
		case title == "" && strings.EqualFold(name, "TITLE"):
			title = value
		}
	}
	switch {
	case artist != "" && title != "":
		return artist + " - " + title, true
	case title != "":
		return title, true
	case artist != "":
		return artist, true
	}
	return "", false
}

// lengthPrefixed splits b into a field of a 32-bit little-endian length
// and its contents, and the bytes after it.
func lengthPrefixed(b []byte) (field, rest []byte, ok bool) {
	if len(b) < 4 {
		return nil, nil, false
	}
	n := binary.LittleEndian.Uint32(b)
	if int64(n) > int64(len(b)-4) {
		return nil, nil, false
	}
	return b[4 : 4+n], b[4+n:], true
}
