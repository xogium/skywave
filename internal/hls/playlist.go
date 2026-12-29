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
		bits := int64(seg.Size) * 8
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

// URIFunc appends to dst the URI of the segment numbered seq, of
// extension ext, or of the initialization segment it names.
type URIFunc func(dst []byte, seq uint64, ext string) []byte

// PartURIFunc appends to dst the URI of part index of segment seq.
type PartURIFunc func(dst []byte, seq uint64, index int, ext string) []byte

// AppendMedia appends to dst the media playlist of the listed segments,
// each with its date, its song as EXTINF's title, and at the URI that
// uri appends for its sequence number and extension, as for their
// initialization segments, which EXT-X-MAP names before the first
// segment that uses each.
func (s *Snapshot) AppendMedia(dst []byte, uri URIFunc) []byte {
	return s.appendMedia(dst, uri, nil, false)
}

// AppendLowLatency appends to dst the media playlist that AppendMedia
// does, and, when partial segments are cut, what low-latency HLS adds
// (draft-pantos-hls-rfc8216bis): EXT-X-SERVER-CONTROL saying that
// playlist reloads may block, EXT-X-PART-INF, the parts of the segments
// that end within three target durations of the playlist's end and of
// the segment being cut, each at the URI part appends, and a preload
// hint for the next part. With delta, a rewind playlist leaves out the
// segments before its skip boundary, for a player that has them from an
// earlier load (section 6.2.5.1).
func (s *Snapshot) AppendLowLatency(dst []byte, uri URIFunc, part PartURIFunc, delta bool) []byte {
	if s.PartTarget <= 0 {
		part = nil
	}
	return s.appendMedia(dst, uri, part, delta)
}

// appendSeconds appends d in seconds with three decimals.
func appendSeconds(dst []byte, d time.Duration) []byte {
	return strconv.AppendFloat(dst, d.Seconds(), 'f', 3, 64)
}

// appendParts appends an EXT-X-PART tag for each of parts.
func appendParts(dst []byte, parts []*Part, part PartURIFunc) []byte {
	for _, p := range parts {
		dst = append(dst, "#EXT-X-PART:DURATION="...)
		dst = appendSeconds(dst, p.Duration)
		dst = append(dst, ",URI=\""...)
		dst = part(dst, p.Seq, p.Index, p.Ext)
		// A player can start at any part. An MP3 frame may need data from
		// the frames before it, which costs a player that starts there the
		// first moment of sound, as at any other place in an MP3 stream.
		dst = append(dst, "\",INDEPENDENT=YES\n"...)
	}
	return dst
}

// skipTargets is how many target durations before the playlist's end the
// skip boundary is, the least the draft allows (section 4.4.3.8).
const skipTargets = 6

// skippable returns how many of listed a delta update leaves out: those
// that more than the skip boundary of whole segments follow. The parts
// of the segment being cut do not count toward it: AVPlayer gives the
// playlist up, with "EXT-X-SKIP too close to live edge", when it takes
// them to reach the boundary.
func (s *Snapshot) skippable(listed []*Segment) int {
	boundary := skipTargets * time.Duration(s.Target) * time.Second
	var after time.Duration
	for i := len(listed) - 1; i >= 0; i-- {
		if after > boundary {
			return i + 1
		}
		after += listed[i].Duration
	}
	return 0
}

// appendMedia appends the media playlist, with low-latency HLS when
// part is not nil, and as a delta update when delta is set and the
// snapshot offers those.
func (s *Snapshot) appendMedia(dst []byte, uri URIFunc, part PartURIFunc, delta bool) []byte {
	listed := s.Listed()
	current := s.Current
	if part == nil {
		current = nil
	}
	// EXT-X-MAP in a playlist of media segments needs version 6 (RFC 8216
	// section 4.3.2.5).
	version := byte('3')
	for _, seg := range listed {
		if seg.Init != nil {
			version = '6'
			break
		}
	}
	if len(current) > 0 && s.CurrentInit != nil {
		version = '6'
	}
	var tail time.Duration
	for _, p := range current {
		tail += p.Duration
	}
	skipped := 0
	if s.skip && delta {
		if skipped = s.skippable(listed); skipped > 0 {
			version = '9' // Which EXT-X-SKIP needs (section 8).
		}
	}
	dst = append(dst, "#EXTM3U\n#EXT-X-VERSION:"...)
	dst = append(dst, version)
	dst = append(dst, "\n#EXT-X-TARGETDURATION:"...)
	dst = strconv.AppendInt(dst, int64(s.Target), 10)
	dst = append(dst, '\n')
	// The parts of a segment are listed while it ends within three
	// target durations of the playlist's end (section 6.2.2): after[i]
	// is how much audio the playlist lists after listed[i].
	var after []time.Duration
	if part != nil || s.skip {
		dst = append(dst, "#EXT-X-SERVER-CONTROL:"...)
		if s.skip {
			dst = append(dst, "CAN-SKIP-UNTIL="...)
			dst = appendSeconds(dst, skipTargets*time.Duration(s.Target)*time.Second)
			if part != nil {
				dst = append(dst, ',')
			}
		}
		if part != nil {
			// Players wait three parts behind the live edge, as the
			// draft recommends (section 4.4.3.8).
			dst = append(dst, "CAN-BLOCK-RELOAD=YES,PART-HOLD-BACK="...)
			dst = appendSeconds(dst, 3*s.PartTarget)
		}
		dst = append(dst, '\n')
	}
	if part != nil {
		dst = append(dst, "#EXT-X-PART-INF:PART-TARGET="...)
		dst = appendSeconds(dst, s.PartTarget)
		dst = append(dst, '\n')
		after = make([]time.Duration, len(listed))
		sum := tail
		for i := len(listed) - 1; i >= 0; i-- {
			after[i] = sum
			sum += listed[i].Duration
		}
	}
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
	if skipped > 0 {
		dst = append(dst, "#EXT-X-SKIP:SKIPPED-SEGMENTS="...)
		dst = strconv.AppendInt(dst, int64(skipped), 10)
		dst = append(dst, '\n')
	}
	for i, seg := range listed {
		if i < skipped {
			continue
		}
		// The first segment's discontinuity is counted in the
		// discontinuity sequence instead: nothing listed precedes it.
		if seg.Discontinuity && i > 0 {
			dst = append(dst, "#EXT-X-DISCONTINUITY\n"...)
		}
		if seg.Init != nil && (i == skipped || listed[i-1].Init != seg.Init) {
			dst = append(dst, "#EXT-X-MAP:URI=\""...)
			dst = uri(dst, seg.Init.Seq, InitExt)
			dst = append(dst, "\"\n"...)
		}
		if !seg.Date.IsZero() {
			dst = append(dst, "#EXT-X-PROGRAM-DATE-TIME:"...)
			dst = seg.Date.UTC().Round(time.Millisecond).AppendFormat(dst, DateFormat)
			dst = append(dst, '\n')
		}
		if part != nil && after[i] < 3*time.Duration(s.Target)*time.Second {
			if g := s.group(seg.Seq); g != nil {
				dst = appendParts(dst, g.Parts, part)
			}
		}
		dst = append(dst, "#EXTINF:"...)
		dst = appendSeconds(dst, seg.Duration)
		dst = append(dst, ',')
		// Metadata is cleaned of control characters, so a song never
		// breaks the line.
		dst = append(dst, seg.Song...)
		dst = append(dst, '\n')
		dst = uri(dst, seg.Seq, seg.Ext)
		dst = append(dst, '\n')
	}
	if part == nil {
		return dst
	}
	// The segment being cut: the tags that apply to it come before its
	// first part (section 4.4.4.9).
	if len(current) > 0 {
		var last *Segment
		if len(listed) > 0 {
			last = listed[len(listed)-1]
		}
		if s.CurrentDisc && last != nil {
			dst = append(dst, "#EXT-X-DISCONTINUITY\n"...)
		}
		if s.CurrentInit != nil && (last == nil || last.Init != s.CurrentInit) {
			dst = append(dst, "#EXT-X-MAP:URI=\""...)
			dst = uri(dst, s.CurrentInit.Seq, InitExt)
			dst = append(dst, "\"\n"...)
		}
		if !s.CurrentDate.IsZero() {
			dst = append(dst, "#EXT-X-PROGRAM-DATE-TIME:"...)
			dst = s.CurrentDate.UTC().Round(time.Millisecond).AppendFormat(dst, DateFormat)
			dst = append(dst, '\n')
		}
		dst = appendParts(dst, current, part)
	}
	if s.Running && !s.standing {
		dst = append(dst, "#EXT-X-PRELOAD-HINT:TYPE=PART,URI=\""...)
		dst = part(dst, s.Next, len(current), s.Ext)
		dst = append(dst, "\"\n"...)
	}
	return dst
}
