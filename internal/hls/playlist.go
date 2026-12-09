// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package hls

import (
	"strconv"
	"time"
)

// DateFormat is the layout of EXT-X-PROGRAM-DATE-TIME: RFC 3339 with
// milliseconds, in UTC.
const DateFormat = "2006-01-02T15:04:05.000Z07:00"

// PlaylistType is the Content-Type of playlists (RFC 8216 section 4).
const PlaylistType = "application/vnd.apple.mpegurl"

// Bandwidth returns the peak bit rate of the listed segments, in bits
// per second, rounded up, as EXT-X-STREAM-INF's BANDWIDTH gives it, or 0
// when none is listed.
func (s *Snapshot) Bandwidth() int64 {
	var peak int64
	for _, seg := range s.Listed() {
		if seg.Duration <= 0 {
			continue
		}
		bits := int64(len(seg.Data)) * 8
		bps := (bits*int64(time.Second) + int64(seg.Duration) - 1) / int64(seg.Duration)
		peak = max(peak, bps)
	}
	return peak
}

// AppendMultivariant appends to dst a multivariant playlist whose one
// variant stream is the media playlist at variant, a URI that is
// written as given.
func (s *Snapshot) AppendMultivariant(dst []byte, variant string) []byte {
	dst = append(dst, "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH="...)
	dst = strconv.AppendInt(dst, s.Bandwidth(), 10)
	if s.Codecs != "" {
		dst = append(dst, ",CODECS=\""...)
		dst = append(dst, s.Codecs...)
		dst = append(dst, '"')
	}
	dst = append(dst, '\n')
	dst = append(dst, variant...)
	return append(dst, '\n')
}

// AppendMedia appends to dst the media playlist of the listed segments,
// each with its date, its song as EXTINF's title, and at the URI that uri appends for its sequence
// number and extension, as for their initialization segments, which
// EXT-X-MAP names before the first segment that uses each.
func (s *Snapshot) AppendMedia(dst []byte, uri func(dst []byte, seq uint64, ext string) []byte) []byte {
	listed := s.Listed()
	// EXT-X-MAP in a playlist of media segments needs version 6 (RFC 8216
	// section 4.3.2.5).
	version := byte('3')
	for _, seg := range listed {
		if seg.Init != nil {
			version = '6'
			break
		}
	}
	dst = append(dst, "#EXTM3U\n#EXT-X-VERSION:"...)
	dst = append(dst, version)
	dst = append(dst, "\n#EXT-X-TARGETDURATION:"...)
	dst = strconv.AppendInt(dst, int64(s.Target), 10)
	dst = append(dst, '\n')
	if len(listed) > 0 {
		dst = append(dst, "#EXT-X-MEDIA-SEQUENCE:"...)
		dst = strconv.AppendUint(dst, listed[0].Seq, 10)
		dst = append(dst, '\n')
		if d := listed[0].discSeq; d > 0 {
			dst = append(dst, "#EXT-X-DISCONTINUITY-SEQUENCE:"...)
			dst = strconv.AppendUint(dst, d, 10)
			dst = append(dst, '\n')
		}
	}
	for i, seg := range listed {
		// The first segment's discontinuity is counted in the
		// discontinuity sequence instead: nothing listed precedes it.
		if seg.Discontinuity && i > 0 {
			dst = append(dst, "#EXT-X-DISCONTINUITY\n"...)
		}
		if seg.Init != nil && (i == 0 || listed[i-1].Init != seg.Init) {
			dst = append(dst, "#EXT-X-MAP:URI=\""...)
			dst = uri(dst, seg.Init.Seq, InitExt)
			dst = append(dst, "\"\n"...)
		}
		if !seg.Date.IsZero() {
			dst = append(dst, "#EXT-X-PROGRAM-DATE-TIME:"...)
			dst = seg.Date.UTC().Round(time.Millisecond).AppendFormat(dst, DateFormat)
			dst = append(dst, '\n')
		}
		dst = append(dst, "#EXTINF:"...)
		dst = strconv.AppendFloat(dst, seg.Duration.Seconds(), 'f', 3, 64)
		dst = append(dst, ',')
		// Metadata is cleaned of control characters, so a song never
		// breaks the line.
		dst = append(dst, seg.Song...)
		dst = append(dst, '\n')
		dst = uri(dst, seg.Seq, s.Ext)
		dst = append(dst, '\n')
	}
	return dst
}
