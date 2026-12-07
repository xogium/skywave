// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package formats maps the content type a source declares to the framer
// for its format.
package formats

import (
	"mime"
	"strings"

	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/adts"
	"github.com/xogium/skywave/internal/codec/flac"
	"github.com/xogium/skywave/internal/codec/mp3"
	"github.com/xogium/skywave/internal/codec/ogg"
)

// Format is an audio format Skywave can split into frames.
type Format struct {
	// Name is the format's short name, used in logs.
	Name string
	// Parse parses one frame header of the format.
	Parse codec.ParseFunc
	// Describe, when set, returns the codec key fields of frames whose
	// header Key is the given one, for formats without a Tracker.
	Describe func(key uint32) string
	// MaxUnit is the size of the format's largest unit in bytes, or 0
	// when its units are small.
	MaxUnit int
	// New, when set, returns the parse function and Tracker for one
	// stream of the format, which the stream uses instead of Parse;
	// formats whose frames all stand alone have none.
	New func() (codec.ParseFunc, codec.Tracker)
}

// ByContentType returns the format for a Content-Type header value, and
// false if Skywave cannot split that format into frames. Parameters such
// as charset are ignored, and the comparison ignores case.
func ByContentType(contentType string) (Format, bool) {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		// A malformed parameter list does not change the media type.
		before, _, _ := strings.Cut(contentType, ";")
		mediaType = strings.ToLower(strings.TrimSpace(before))
	}
	switch mediaType {
	case "audio/mpeg", "audio/mp3":
		return Format{Name: "mpeg", Parse: mp3.Parse, Describe: mp3.DescribeKey}, true
	case "audio/aac", "audio/aacp", "audio/x-aac":
		return Format{Name: "aac", Parse: adts.Parse, Describe: adts.DescribeKey}, true
	case "application/ogg", "audio/ogg", "audio/opus", "audio/vorbis":
		return Format{Name: "ogg", Parse: ogg.ParseFunc, MaxUnit: ogg.MaxPageLen, New: func() (codec.ParseFunc, codec.Tracker) {
			return ogg.ParseFunc, ogg.NewTracker()
		}}, true
	case "audio/flac", "audio/x-flac":
		return Format{Name: "flac", Parse: flac.Parse, MaxUnit: flac.MaxFrame, New: func() (codec.ParseFunc, codec.Tracker) {
			s := flac.NewStream()
			return s.Parse, s
		}}, true
	}
	return Format{}, false
}
