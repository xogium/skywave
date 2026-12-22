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
	// Silent, when set, reports whether a whole frame of the format is
	// digital silence, for formats without a Tracker; a Tracker that is
	// a codec.Silencer tells it for its units.
	Silent func(frame []byte) bool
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
	case "audio/mpeg", "audio/mp3", "audio/x-mpeg", "audio/x-mp3", "audio/mpeg3":
		return Format{Name: "mpeg", Parse: mp3.Parse, Describe: mp3.DescribeKey, Silent: mp3.Silent}, true
	case "audio/aac", "audio/aacp", "audio/x-aac":
		return Format{Name: "aac", Parse: adts.Parse, Describe: adts.DescribeKey, Silent: adts.Silent}, true
	case "application/ogg", "application/x-ogg", "audio/ogg", "audio/x-ogg", "audio/opus", "audio/vorbis", "audio/speex":
		return Format{Name: "ogg", Parse: ogg.ParseFunc, MaxUnit: ogg.MaxPageLen, New: func() (codec.ParseFunc, codec.Tracker) {
			return ogg.NewParser(), ogg.NewTracker()
		}}, true
	case "audio/flac", "audio/x-flac":
		return Format{Name: "flac", Parse: flac.Parse, MaxUnit: flac.MaxFrame, New: func() (codec.ParseFunc, codec.Tracker) {
			s := flac.NewStream()
			return s.Parse, s
		}}, true
	}
	return Format{}, false
}

// Streamable reports whether a source may stream with the Content-Type
// header value contentType, which listeners then receive: an audio or
// video type, Ogg, or application/octet-stream. Any other type, such as
// text/html or image/svg+xml, could make a browser that opens the
// stream run it as a page of the server's own origin, so it is refused.
// The value must be a well-formed media type; parameters are allowed.
func Streamable(contentType string) bool {
	if strings.ContainsFunc(contentType, func(r rune) bool { return (r < 0x20 && r != '\t') || r == 0x7f }) {
		return false // It could not be sent on as a header.
	}
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return false
	}
	main, sub, ok := strings.Cut(mediaType, "/")
	if !ok || main == "" || sub == "" {
		return false
	}
	if main == "audio" || main == "video" {
		return true
	}
	switch mediaType {
	case "application/ogg", "application/x-ogg", "application/octet-stream":
		return true
	}
	return false
}
