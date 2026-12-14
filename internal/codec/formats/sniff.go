// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package formats

import (
	"bytes"

	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/adts"
	"github.com/xogium/skywave/internal/codec/mp3"
)

// Content types that Sniff returns.
const (
	SniffedOgg  = "application/ogg"
	SniffedFLAC = "audio/flac"
	SniffedMP3  = "audio/mpeg"
	SniffedAAC  = "audio/aac"
)

// sniffers are the formats Sniff looks for by their frame headers, in
// the order it tries them. An MPEG audio header never has layer bits 00
// and an ADTS header always has, so at most one of them matches.
var sniffers = []struct {
	contentType string
	parse       codec.ParseFunc
}{
	{SniffedMP3, mp3.Parse},
	{SniffedAAC, adts.Parse},
}

// Sniff returns the content type of the stream that starts with b, for
// sources that do not declare one. An Ogg stream starts with "OggS" and
// a native FLAC stream with "fLaC". An MP3 or AAC (ADTS) stream is
// recognized by codec.ConfirmFrames frame headers in a row with the same
// stream parameters, after any ID3v2 tags, starting anywhere in b, so
// that a stream joined after its start is still recognized.
//
// The status is codec.Valid when the type is known, and codec.Short when
// b is too short to tell: the caller reads more and calls Sniff again
// with all of it, and gives up once it has read as much as it allows.
// Sniff never returns codec.Invalid, because more data can always
// still hold a run of frames.
func Sniff(b []byte) (string, codec.Status) {
	switch {
	case bytes.HasPrefix(b, []byte("OggS")):
		return SniffedOgg, codec.Valid
	case bytes.HasPrefix(b, []byte("fLaC")):
		return SniffedFLAC, codec.Valid
	}
	for start := range b {
		for _, s := range sniffers {
			if confirmed(b[start:], s.parse) {
				return s.contentType, codec.Valid
			}
		}
	}
	return "", codec.Short
}

// maxDropped is how many units to drop, such as ID3v2 tags, confirmed
// passes over. Streams have one or two. A longer run of tags is still
// recognized, from a tag nearer its end, but costs no more than its
// length: a tag may be as short as 10 bytes, so without a limit a run of
// them would be followed to its end from each one.
const maxDropped = 4

// confirmed reports whether b starts with codec.ConfirmFrames frames of
// parse's format in a row with the same Key, ID3v2 tags and other units
// to drop allowed between them, at most maxDropped in all.
func confirmed(b []byte, parse codec.ParseFunc) bool {
	frames, dropped := 0, 0
	var key uint32
	for pos := 0; pos < len(b); {
		h, st := parse(b[pos:])
		if st != codec.Valid || h.Length <= 0 {
			return false
		}
		pos += h.Length
		if h.Skip {
			if dropped++; dropped > maxDropped {
				return false
			}
			continue
		}
		if frames > 0 && h.Key != key {
			return false
		}
		key = h.Key
		frames++
		// The last frame need not have arrived whole: its header says
		// what it is, and the splitter waits for the rest.
		if frames == codec.ConfirmFrames {
			return true
		}
	}
	return false
}
