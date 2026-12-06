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
	"github.com/xogium/skywave/internal/codec/mp3"
)

// Format is an audio format Skywave can split into frames.
type Format struct {
	// Name is the format's short name, used in logs.
	Name string
	// Parse parses one frame header of the format.
	Parse codec.ParseFunc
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
		return Format{Name: "mpeg", Parse: mp3.Parse}, true
	case "audio/aac", "audio/aacp", "audio/x-aac":
		return Format{Name: "aac", Parse: adts.Parse}, true
	}
	return Format{}, false
}
