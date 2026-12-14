// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package hls

import (
	"fmt"

	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/formats"
)

// packaging is how a format's frames become segments: packed audio,
// split into frames by parse, or fragmented MP4, whose samples
// newPacketizer's packetizer finds.
type packaging struct {
	// ext is the segment URL's extension and contentType the segment's
	// Content-Type.
	ext, contentType string
	parse            codec.ParseFunc
	// codecs returns the CODECS attribute value for a stream whose first
	// frame is frame.
	codecs        func(frame []byte) string
	newPacketizer func() packetizer
}

// Extension and Content-Type of fMP4 media segments and of
// initialization segments.
const (
	fmp4Ext         = "m4s"
	fmp4ContentType = "audio/mp4"
	InitExt         = "mp4"
	InitContentType = fmp4ContentType
)

// packagingFor returns the packaging of streams of contentType, or nil
// when Skywave cannot package them for HLS.
func packagingFor(contentType string) *packaging {
	f, ok := formats.ByContentType(contentType)
	if !ok {
		return nil
	}
	switch f.Name {
	case "mpeg":
		// RFC 6381 names MPEG-1 and MPEG-2 audio by the MP4 object type
		// 0x40 and audio object type 34, as players expect for MP3.
		return &packaging{ext: "mp3", contentType: "audio/mpeg", parse: f.Parse, codecs: func([]byte) string { return "mp4a.40.34" }}
	case "aac":
		return &packaging{ext: "aac", contentType: "audio/aac", parse: f.Parse, codecs: aacCodecs}
	case "ogg":
		return &packaging{ext: fmp4Ext, contentType: fmp4ContentType, newPacketizer: func() packetizer { return &oggPacketizer{} }}
	case "flac":
		return &packaging{ext: fmp4Ext, contentType: fmp4ContentType, newPacketizer: func() packetizer { return &flacPacketizer{} }}
	}
	return nil
}

// aacCodecs returns the CODECS value for ADTS frames like frame: the
// audio object type is the ADTS profile plus one.
func aacCodecs(frame []byte) string {
	if len(frame) < 3 {
		return "mp4a.40.2"
	}
	return fmt.Sprintf("mp4a.40.%d", frame[2]>>6+1)
}
