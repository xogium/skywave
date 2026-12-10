// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package hlstest checks playlists and segments against the rules of
// RFC 8216 in tests.
package hlstest

import (
	"bytes"
	"encoding/binary"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"
)

// Segment is one segment a media playlist lists.
type Segment struct {
	URI      string
	Duration float64
	// Seq is its media sequence number and DiscSeq its discontinuity
	// sequence number.
	Seq, DiscSeq uint64
	// Discontinuity is set when an EXT-X-DISCONTINUITY tag precedes it.
	Discontinuity bool
	// Map is the URI of its fMP4 initialization segment, from the
	// EXT-X-MAP before it, or empty.
	Map string
	// Date is its EXT-X-PROGRAM-DATE-TIME, or zero.
	Date time.Time
	// Title is the title after EXTINF's comma, or "".
	Title string
}

// Media is a parsed media playlist.
type Media struct {
	Version  int
	Target   int
	Segments []Segment
	// For low-latency HLS: CanBlock and PartHoldBack come from
	// EXT-X-SERVER-CONTROL, PartTarget from EXT-X-PART-INF, Parts are
	// the EXT-X-PART tags in order, including those of the segment being
	// cut after the last segment, and Hint is the URI of the
	// EXT-X-PRELOAD-HINT of TYPE=PART, or empty.
	CanBlock     bool
	PartHoldBack float64
	PartTarget   float64
	Parts        []Part
	Hint         string
}

// Part is one EXT-X-PART tag.
type Part struct {
	URI      string
	Duration float64
	// Seq is its parent segment's media sequence number, and Index its
	// place among that segment's parts.
	Seq   uint64
	Index int
	// Independent is set by INDEPENDENT=YES.
	Independent bool
}

// Variant is the one variant stream of a multivariant playlist.
type Variant struct {
	URI       string
	Bandwidth int64
	Codecs    string
}

// lines splits a playlist into lines, failing t unless it starts with
// #EXTM3U, every line ends with a line feed, and no line is blank or
// holds a carriage return or byte-order mark (RFC 8216 section 4.1).
func lines(t testing.TB, body []byte) []string {
	t.Helper()
	if !bytes.HasPrefix(body, []byte("#EXTM3U\n")) {
		t.Fatalf("the playlist does not start with #EXTM3U and a line feed:\n%s", body)
	}
	if !bytes.HasSuffix(body, []byte("\n")) {
		t.Fatalf("the playlist does not end with a line feed:\n%s", body)
	}
	all := strings.Split(strings.TrimSuffix(string(body), "\n"), "\n")
	for i, l := range all {
		if l == "" || strings.ContainsAny(l, "\r\uFEFF") {
			t.Fatalf("line %d of the playlist is blank or holds a carriage return or BOM:\n%s", i+1, body)
		}
	}
	return all[1:]
}

// tagValue returns the value of tag in line, and whether line is that
// tag.
func tagValue(line, tag string) (string, bool) {
	return strings.CutPrefix(line, tag+":")
}

// unsigned parses a decimal-integer (RFC 8216 section 4.2) that fits in
// bits bits, failing t.
func unsigned(t testing.TB, tag, v string, bits int) uint64 {
	t.Helper()
	n, err := strconv.ParseUint(v, 10, bits)
	if err != nil || strings.HasPrefix(v, "+") {
		t.Fatalf("%s has the value %q, which is not a decimal-integer", tag, v)
	}
	return n
}

// CheckMedia parses a media playlist and fails t if it breaks a rule of
// RFC 8216 that a live audio playlist must follow: the tags it needs,
// each once and before the first segment, EXTINF durations that round
// to at most the target duration, decimal floating-point durations from
// version 3, and URIs on the line after each EXTINF. With EXT-X-MAP, it
// also needs version 6, an EXT-X-MAP before the first segment, and, as
// Skywave writes them, EXT-X-DISCONTINUITY before any later EXT-X-MAP
// that changes the initialization segment. With EXT-X-PROGRAM-DATE-TIME,
// it needs a date in RFC 3339 with milliseconds on every segment, as
// Skywave writes them: a date that never goes back, and that advances
// by each segment's duration, within the 1000 ppm that slewing allows
// and the rounding of both tags, except across a discontinuity.
func CheckMedia(t testing.TB, body []byte) Media {
	t.Helper()
	var (
		m            Media
		seen         = map[string]bool{}
		seq, discSeq uint64
		pendingDisc  bool
		mapURI       string
		mapChanged   bool
		pendingInf   = -1.0
		pendingTitle string
		pendingDate  time.Time
		inSegments   bool
		haveTarget   bool
		// parts are those of the segment the next URI is, and
		// partsSum their duration.
		parts    []Part
		partsSum float64
	)
	once := func(tag string) {
		if seen[tag] {
			t.Fatalf("%s appears more than once:\n%s", tag, body)
		}
		if inSegments {
			t.Fatalf("%s appears after the first segment:\n%s", tag, body)
		}
		seen[tag] = true
	}
	for _, l := range lines(t, body) {
		switch {
		case strings.HasPrefix(l, "#EXT-X-VERSION:"):
			once("EXT-X-VERSION")
			v, _ := tagValue(l, "#EXT-X-VERSION")
			m.Version = int(unsigned(t, "EXT-X-VERSION", v, 31)) //nolint:gosec // Parsed to fit in 31 bits.
		case strings.HasPrefix(l, "#EXT-X-TARGETDURATION:"):
			once("EXT-X-TARGETDURATION")
			v, _ := tagValue(l, "#EXT-X-TARGETDURATION")
			m.Target = int(unsigned(t, "EXT-X-TARGETDURATION", v, 31)) //nolint:gosec // Parsed to fit in 31 bits.
			haveTarget = true
		case strings.HasPrefix(l, "#EXT-X-MEDIA-SEQUENCE:"):
			once("EXT-X-MEDIA-SEQUENCE")
			v, _ := tagValue(l, "#EXT-X-MEDIA-SEQUENCE")
			seq = unsigned(t, "EXT-X-MEDIA-SEQUENCE", v, 64)
		case strings.HasPrefix(l, "#EXT-X-DISCONTINUITY-SEQUENCE:"):
			once("EXT-X-DISCONTINUITY-SEQUENCE")
			v, _ := tagValue(l, "#EXT-X-DISCONTINUITY-SEQUENCE")
			discSeq = unsigned(t, "EXT-X-DISCONTINUITY-SEQUENCE", v, 64)
		case l == "#EXT-X-DISCONTINUITY":
			inSegments = true
			pendingDisc = true
			if len(parts) > 0 {
				t.Fatalf("EXT-X-DISCONTINUITY follows a part of the segment it would apply to:\n%s", body)
			}
		case strings.HasPrefix(l, "#EXT-X-MAP:"):
			if len(parts) > 0 {
				t.Fatalf("EXT-X-MAP follows a part of the segment it would apply to:\n%s", body)
			}
			v, _ := tagValue(l, "#EXT-X-MAP")
			uri, ok := strings.CutPrefix(v, `URI="`)
			uri, ok2 := strings.CutSuffix(uri, `"`)
			if !ok || !ok2 || uri == "" || strings.Contains(uri, `"`) {
				t.Fatalf("EXT-X-MAP %q does not hold exactly a quoted URI", v)
			}
			if uri != mapURI {
				mapChanged = mapURI != ""
				mapURI = uri
			}
		case strings.HasPrefix(l, "#EXT-X-PROGRAM-DATE-TIME:"):
			inSegments = true
			v, _ := tagValue(l, "#EXT-X-PROGRAM-DATE-TIME")
			d, err := time.Parse(time.RFC3339Nano, v)
			if err != nil || len(v) < len("2006-01-02T15:04:05.000Z") || v[19] != '.' {
				t.Fatalf("EXT-X-PROGRAM-DATE-TIME %q is not a date in RFC 3339 with milliseconds", v)
			}
			if !pendingDate.IsZero() || len(parts) > 0 {
				t.Fatalf("two EXT-X-PROGRAM-DATE-TIME tags apply to one segment, or one follows its first part:\n%s", body)
			}
			pendingDate = d
		case strings.HasPrefix(l, "#EXT-X-SERVER-CONTROL:"):
			once("EXT-X-SERVER-CONTROL")
			v, _ := tagValue(l, "#EXT-X-SERVER-CONTROL")
			for _, a := range splitAttributes(v) {
				name, value, _ := strings.Cut(a, "=")
				switch name {
				case "CAN-BLOCK-RELOAD":
					if value != "YES" {
						t.Fatalf("CAN-BLOCK-RELOAD is %q, not YES", value)
					}
					m.CanBlock = true
				case "PART-HOLD-BACK":
					m.PartHoldBack = decimal(t, "PART-HOLD-BACK", value)
				default:
					t.Fatalf("EXT-X-SERVER-CONTROL has the unexpected attribute %q", a)
				}
			}
		case strings.HasPrefix(l, "#EXT-X-PART-INF:"):
			once("EXT-X-PART-INF")
			v, _ := tagValue(l, "#EXT-X-PART-INF")
			target, ok := strings.CutPrefix(v, "PART-TARGET=")
			if !ok {
				t.Fatalf("EXT-X-PART-INF %q has no PART-TARGET alone", v)
			}
			m.PartTarget = decimal(t, "PART-TARGET", target)
		case strings.HasPrefix(l, "#EXT-X-PART:"):
			inSegments = true
			if pendingInf >= 0 {
				t.Fatalf("EXT-X-PART between EXTINF and its URI:\n%s", body)
			}
			v, _ := tagValue(l, "#EXT-X-PART")
			p := Part{Seq: seq, Index: len(parts)}
			for _, a := range splitAttributes(v) {
				name, value, _ := strings.Cut(a, "=")
				switch name {
				case "DURATION":
					p.Duration = decimal(t, "DURATION", value)
				case "URI":
					p.URI = quoted(t, "URI", value)
				case "INDEPENDENT":
					p.Independent = value == "YES"
				default:
					t.Fatalf("EXT-X-PART has the unexpected attribute %q", a)
				}
			}
			if p.URI == "" || p.Duration <= 0 {
				t.Fatalf("EXT-X-PART %q lacks a URI or a duration", v)
			}
			parts = append(parts, p)
			partsSum += p.Duration
			m.Parts = append(m.Parts, p)
		case strings.HasPrefix(l, "#EXT-X-PRELOAD-HINT:"):
			// It may follow the segments, unlike the tags once checks.
			if m.Hint != "" {
				t.Fatalf("EXT-X-PRELOAD-HINT of TYPE=PART appears more than once:\n%s", body)
			}
			v, _ := tagValue(l, "#EXT-X-PRELOAD-HINT")
			for _, a := range splitAttributes(v) {
				name, value, _ := strings.Cut(a, "=")
				switch name {
				case "TYPE":
					if value != "PART" {
						t.Fatalf("EXT-X-PRELOAD-HINT has TYPE %q, not PART", value)
					}
				case "URI":
					m.Hint = quoted(t, "URI", value)
				default:
					t.Fatalf("EXT-X-PRELOAD-HINT has the unexpected attribute %q", a)
				}
			}
		case strings.HasPrefix(l, "#EXTINF:"):
			inSegments = true
			if pendingInf >= 0 {
				t.Fatalf("two EXTINF tags without a URI between them:\n%s", body)
			}
			v, _ := tagValue(l, "#EXTINF")
			d, title, ok := strings.Cut(v, ",")
			if !ok {
				t.Fatalf("EXTINF %q has no comma after its duration", v)
			}
			if !utf8.ValidString(title) || strings.ContainsFunc(title, unicode.IsControl) {
				t.Fatalf("EXTINF %q has a title that is not clean UTF-8", v)
			}
			pendingTitle = title
			f, err := strconv.ParseFloat(d, 64)
			if err != nil || f <= 0 || strings.ContainsAny(d, "eE+-") {
				t.Fatalf("EXTINF %q does not hold a positive decimal duration", v)
			}
			pendingInf = f
		case strings.HasPrefix(l, "#EXT"):
			t.Fatalf("unexpected tag %q in a live audio media playlist", l)
		case strings.HasPrefix(l, "#"):
			// A comment.
		default:
			if pendingInf < 0 {
				t.Fatalf("URI %q is not preceded by EXTINF", l)
			}
			if pendingDisc {
				discSeq++
			}
			if mapChanged && !pendingDisc {
				t.Fatalf("EXT-X-MAP changes to %q before segment %q without an EXT-X-DISCONTINUITY:\n%s", mapURI, l, body)
			}
			if len(parts) > 0 && math.Abs(partsSum-pendingInf) > 0.001*float64(len(parts)+1) {
				t.Fatalf("the parts of segment %q last %.3f s in all, but its EXTINF says %.3f:\n%s", l, partsSum, pendingInf, body)
			}
			m.Segments = append(m.Segments, Segment{URI: l, Duration: pendingInf, Seq: seq, DiscSeq: discSeq, Discontinuity: pendingDisc, Map: mapURI, Date: pendingDate, Title: pendingTitle})
			seq++
			pendingInf, pendingDisc, mapChanged, pendingDate = -1, false, false, time.Time{}
			parts, partsSum = nil, 0
		}
	}
	if !haveTarget {
		t.Fatalf("the playlist has no EXT-X-TARGETDURATION:\n%s", body)
	}
	// Tags before the parts of the segment being cut apply to it.
	if pendingInf >= 0 || ((pendingDisc || !pendingDate.IsZero()) && len(parts) == 0) {
		t.Fatalf("the playlist ends with a tag that applies to no segment:\n%s", body)
	}
	checkParts(t, m, body)
	if seen["EXT-X-ENDLIST"] {
		t.Fatalf("a live playlist has EXT-X-ENDLIST")
	}
	for i, s := range m.Segments {
		if (s.Map == "") != (m.Segments[0].Map == "") {
			t.Fatalf("segment %d has EXT-X-MAP %q, but the first has %q", i, s.Map, m.Segments[0].Map)
		}
		if s.Map != "" && m.Version < 6 {
			t.Fatalf("EXT-X-MAP needs EXT-X-VERSION 6 or more, but the playlist has %d", m.Version)
		}
		if r := int(math.Round(s.Duration)); r > m.Target {
			t.Fatalf("segment %s lasts %.3f s, which rounds to more than the target duration %d", s.URI, s.Duration, m.Target)
		}
		if m.Version < 3 && s.Duration != math.Trunc(s.Duration) {
			t.Fatalf("EXTINF %.3f is not an integer, which needs EXT-X-VERSION 3", s.Duration)
		}
		if s.Date.IsZero() != m.Segments[0].Date.IsZero() {
			t.Fatalf("segment %s has EXT-X-PROGRAM-DATE-TIME %v, but the first has %v", s.URI, s.Date, m.Segments[0].Date)
		}
		if i > 0 && !s.Date.IsZero() {
			checkDates(t, m.Segments[i-1], s)
		}
	}
	return m
}

// checkParts fails t if the low-latency tags of m break a rule of
// draft-pantos-hls-rfc8216bis: EXT-X-PART-INF wherever there are parts,
// with PART-HOLD-BACK at least three part targets in
// EXT-X-SERVER-CONTROL; parts no longer than the part target, and no
// shorter than 85% of it unless independent or last of their segment.
func checkParts(t testing.TB, m Media, body []byte) {
	t.Helper()
	if len(m.Parts) == 0 && m.Hint == "" {
		return
	}
	if m.PartTarget <= 0 {
		t.Fatalf("the playlist has parts without EXT-X-PART-INF:\n%s", body)
	}
	if m.PartHoldBack < 3*m.PartTarget {
		t.Fatalf("PART-HOLD-BACK %.3f is less than three part targets of %.3f:\n%s", m.PartHoldBack, m.PartTarget, body)
	}
	for i, p := range m.Parts {
		last := i == len(m.Parts)-1 || m.Parts[i+1].Seq != p.Seq
		if p.Duration > m.PartTarget+0.0005 {
			t.Fatalf("part %s lasts %.3f s, more than the part target %.3f", p.URI, p.Duration, m.PartTarget)
		}
		if p.Duration < 0.85*m.PartTarget && !p.Independent && !last {
			t.Fatalf("part %s lasts %.3f s, less than 85%% of the part target %.3f", p.URI, p.Duration, m.PartTarget)
		}
	}
}

// decimal parses a positive decimal-floating-point value, failing t.
func decimal(t testing.TB, name, v string) float64 {
	t.Helper()
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || f <= 0 || strings.ContainsAny(v, "eE+-") {
		t.Fatalf("%s has the value %q, which is not a positive decimal", name, v)
	}
	return f
}

// quoted returns the quoted-string v without its quotes, failing t.
func quoted(t testing.TB, name, v string) string {
	t.Helper()
	inner, ok := strings.CutPrefix(v, `"`)
	inner, ok2 := strings.CutSuffix(inner, `"`)
	if !ok || !ok2 || inner == "" || strings.Contains(inner, `"`) {
		t.Fatalf("%s %q is not a quoted string", name, v)
	}
	return inner
}

// dateRounding is how far a date difference may stray from EXTINF
// through rounding: each date to the millisecond and EXTINF to three
// decimals.
const dateRounding = 2 * time.Millisecond

// checkDates fails t unless seg's date follows prev's by prev's
// duration, within 1000 ppm of it, or comes no earlier than prev's end
// after a discontinuity.
func checkDates(t testing.TB, prev, seg Segment) {
	t.Helper()
	dur := time.Duration(math.Round(prev.Duration * float64(time.Second)))
	step := seg.Date.Sub(prev.Date)
	if seg.Discontinuity {
		if step < dur-dateRounding {
			t.Fatalf("segment %s, after a discontinuity, is dated %v, before the end of %s at %v", seg.URI, seg.Date, prev.URI, prev.Date.Add(dur))
		}
		return
	}
	if off := (step - dur).Abs(); off > dur/1000+dateRounding {
		t.Fatalf("segment %s is dated %v after %s, which lasts %v: off by more than 1000 ppm", seg.URI, step, prev.URI, dur)
	}
}

// CheckReload fails t if next, a later load of the same media playlist
// as prev, breaks RFC 8216 section 6.2.1: a URI both list must have the
// same media and discontinuity sequence numbers in both, and the media
// sequence must not go back.
func CheckReload(t testing.TB, prev, next Media) {
	t.Helper()
	if prev.Target != next.Target {
		t.Errorf("the target duration changed from %d to %d", prev.Target, next.Target)
	}
	at := map[string]Segment{}
	for _, s := range prev.Segments {
		at[s.URI] = s
	}
	for _, s := range next.Segments {
		if p, ok := at[s.URI]; ok && (p.Seq != s.Seq || p.DiscSeq != s.DiscSeq) {
			t.Errorf("segment %s was %d/%d and is now %d/%d (media/discontinuity sequence)", s.URI, p.Seq, p.DiscSeq, s.Seq, s.DiscSeq)
		}
	}
	if len(prev.Segments) > 0 && len(next.Segments) > 0 && next.Segments[0].Seq < prev.Segments[0].Seq {
		t.Errorf("the media sequence went back from %d to %d", prev.Segments[0].Seq, next.Segments[0].Seq)
	}
}

// CheckMultivariant parses a multivariant playlist with one variant
// stream and fails t if it breaks RFC 8216 section 4.3.4.2: the variant
// needs a BANDWIDTH and a URI on the next line.
func CheckMultivariant(t testing.TB, body []byte) Variant {
	t.Helper()
	ls := lines(t, body)
	if len(ls) != 2 || !strings.HasPrefix(ls[0], "#EXT-X-STREAM-INF:") || strings.HasPrefix(ls[1], "#") {
		t.Fatalf("not a multivariant playlist with one variant:\n%s", body)
	}
	var v Variant
	attrs, _ := tagValue(ls[0], "#EXT-X-STREAM-INF")
	for _, a := range splitAttributes(attrs) {
		name, value, ok := strings.Cut(a, "=")
		if !ok {
			t.Fatalf("attribute %q has no value", a)
		}
		switch name {
		case "BANDWIDTH":
			v.Bandwidth = int64(unsigned(t, "BANDWIDTH", value, 63)) //nolint:gosec // Parsed to fit in 63 bits.
		case "CODECS":
			if len(value) < 2 || value[0] != '"' || value[len(value)-1] != '"' {
				t.Fatalf("CODECS %s is not a quoted-string", value)
			}
			v.Codecs = value[1 : len(value)-1]
		}
	}
	if v.Bandwidth <= 0 {
		t.Fatalf("the variant has no positive BANDWIDTH:\n%s", body)
	}
	v.URI = ls[1]
	return v
}

// splitAttributes splits an attribute-list at commas outside quotes.
func splitAttributes(s string) []string {
	var out []string
	quoted, start := false, 0
	for i := range len(s) {
		switch s[i] {
		case '"':
			quoted = !quoted
		case ',':
			if !quoted {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	return append(out, s[start:])
}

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
