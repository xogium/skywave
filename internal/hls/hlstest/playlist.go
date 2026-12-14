// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package hlstest

import (
	"bytes"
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
	// CanSkipUntil is EXT-X-SERVER-CONTROL's skip boundary in seconds,
	// or 0 when delta updates are not offered.
	CanBlock     bool
	CanSkipUntil float64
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
	c := &mediaPlaylist{t: t, body: body, seen: map[string]bool{}, pendingInf: -1}
	for _, l := range lines(t, body) {
		c.line(l)
	}
	c.finish()
	return c.m
}

// mediaPlaylist is what CheckMedia knows of a media playlist as it reads
// its lines.
type mediaPlaylist struct {
	t            testing.TB
	body         []byte
	m            Media
	seen         map[string]bool
	seq, discSeq uint64
	pendingDisc  bool
	mapURI       string
	mapChanged   bool
	// pendingInf is the duration of the EXTINF waiting for its URI, or
	// -1.
	pendingInf   float64
	pendingTitle string
	pendingDate  time.Time
	inSegments   bool
	haveTarget   bool
	// parts are those of the segment the next URI is, and partsSum
	// their duration.
	parts    []Part
	partsSum float64
}

// once fails if tag appeared before or follows a segment.
func (c *mediaPlaylist) once(tag string) {
	c.t.Helper()
	if c.seen[tag] {
		c.t.Fatalf("%s appears more than once:\n%s", tag, c.body)
	}
	if c.inSegments {
		c.t.Fatalf("%s appears after the first segment:\n%s", tag, c.body)
	}
	c.seen[tag] = true
}

// line checks one line of the playlist.
func (c *mediaPlaylist) line(l string) {
	c.t.Helper()
	switch {
	case strings.HasPrefix(l, "#EXT-X-VERSION:"):
		c.once("EXT-X-VERSION")
		v, _ := tagValue(l, "#EXT-X-VERSION")
		c.m.Version = int(unsigned(c.t, "EXT-X-VERSION", v, 31)) //nolint:gosec // Parsed to fit in 31 bits.
	case strings.HasPrefix(l, "#EXT-X-TARGETDURATION:"):
		c.once("EXT-X-TARGETDURATION")
		v, _ := tagValue(l, "#EXT-X-TARGETDURATION")
		c.m.Target = int(unsigned(c.t, "EXT-X-TARGETDURATION", v, 31)) //nolint:gosec // Parsed to fit in 31 bits.
		c.haveTarget = true
	case strings.HasPrefix(l, "#EXT-X-MEDIA-SEQUENCE:"):
		c.once("EXT-X-MEDIA-SEQUENCE")
		v, _ := tagValue(l, "#EXT-X-MEDIA-SEQUENCE")
		c.seq = unsigned(c.t, "EXT-X-MEDIA-SEQUENCE", v, 64)
	case strings.HasPrefix(l, "#EXT-X-DISCONTINUITY-SEQUENCE:"):
		c.once("EXT-X-DISCONTINUITY-SEQUENCE")
		v, _ := tagValue(l, "#EXT-X-DISCONTINUITY-SEQUENCE")
		c.discSeq = unsigned(c.t, "EXT-X-DISCONTINUITY-SEQUENCE", v, 64)
	case l == "#EXT-X-DISCONTINUITY":
		c.discontinuity()
	case strings.HasPrefix(l, "#EXT-X-MAP:"):
		c.mapTag(l)
	case strings.HasPrefix(l, "#EXT-X-PROGRAM-DATE-TIME:"):
		c.programDateTime(l)
	case strings.HasPrefix(l, "#EXT-X-SERVER-CONTROL:"):
		c.serverControl(l)
	case strings.HasPrefix(l, "#EXT-X-PART-INF:"):
		c.partInf(l)
	case strings.HasPrefix(l, "#EXT-X-PART:"):
		c.part(l)
	case strings.HasPrefix(l, "#EXT-X-PRELOAD-HINT:"):
		c.preloadHint(l)
	case strings.HasPrefix(l, "#EXTINF:"):
		c.extinf(l)
	case strings.HasPrefix(l, "#EXT"):
		c.t.Fatalf("unexpected tag %q in a live audio media playlist", l)
	case strings.HasPrefix(l, "#"):
		// A comment.
	default:
		c.uri(l)
	}
}

// discontinuity handles EXT-X-DISCONTINUITY.
func (c *mediaPlaylist) discontinuity() {
	c.t.Helper()
	c.inSegments = true
	c.pendingDisc = true
	if len(c.parts) > 0 {
		c.t.Fatalf("EXT-X-DISCONTINUITY follows a part of the segment it would apply to:\n%s", c.body)
	}
}

// mapTag handles EXT-X-MAP.
func (c *mediaPlaylist) mapTag(l string) {
	c.t.Helper()
	if len(c.parts) > 0 {
		c.t.Fatalf("EXT-X-MAP follows a part of the segment it would apply to:\n%s", c.body)
	}
	v, _ := tagValue(l, "#EXT-X-MAP")
	uri, ok := strings.CutPrefix(v, `URI="`)
	uri, ok2 := strings.CutSuffix(uri, `"`)
	if !ok || !ok2 || uri == "" || strings.Contains(uri, `"`) {
		c.t.Fatalf("EXT-X-MAP %q does not hold exactly a quoted URI", v)
	}
	if uri != c.mapURI {
		c.mapChanged = c.mapURI != ""
		c.mapURI = uri
	}
}

// programDateTime handles EXT-X-PROGRAM-DATE-TIME.
func (c *mediaPlaylist) programDateTime(l string) {
	c.t.Helper()
	c.inSegments = true
	v, _ := tagValue(l, "#EXT-X-PROGRAM-DATE-TIME")
	d, err := time.Parse(time.RFC3339Nano, v)
	if err != nil || len(v) < len("2006-01-02T15:04:05.000Z") || v[19] != '.' {
		c.t.Fatalf("EXT-X-PROGRAM-DATE-TIME %q is not a date in RFC 3339 with milliseconds", v)
	}
	if !c.pendingDate.IsZero() || len(c.parts) > 0 {
		c.t.Fatalf("two EXT-X-PROGRAM-DATE-TIME tags apply to one segment, or one follows its first part:\n%s", c.body)
	}
	c.pendingDate = d
}

// serverControl handles EXT-X-SERVER-CONTROL.
func (c *mediaPlaylist) serverControl(l string) {
	c.t.Helper()
	c.once("EXT-X-SERVER-CONTROL")
	v, _ := tagValue(l, "#EXT-X-SERVER-CONTROL")
	for _, a := range splitAttributes(v) {
		name, value, _ := strings.Cut(a, "=")
		switch name {
		case "CAN-BLOCK-RELOAD":
			if value != "YES" {
				c.t.Fatalf("CAN-BLOCK-RELOAD is %q, not YES", value)
			}
			c.m.CanBlock = true
		case "CAN-SKIP-UNTIL":
			c.m.CanSkipUntil = decimal(c.t, "CAN-SKIP-UNTIL", value)
		case "PART-HOLD-BACK":
			c.m.PartHoldBack = decimal(c.t, "PART-HOLD-BACK", value)
		default:
			c.t.Fatalf("EXT-X-SERVER-CONTROL has the unexpected attribute %q", a)
		}
	}
}

// partInf handles EXT-X-PART-INF.
func (c *mediaPlaylist) partInf(l string) {
	c.t.Helper()
	c.once("EXT-X-PART-INF")
	v, _ := tagValue(l, "#EXT-X-PART-INF")
	target, ok := strings.CutPrefix(v, "PART-TARGET=")
	if !ok {
		c.t.Fatalf("EXT-X-PART-INF %q has no PART-TARGET alone", v)
	}
	c.m.PartTarget = decimal(c.t, "PART-TARGET", target)
}

// part handles EXT-X-PART.
func (c *mediaPlaylist) part(l string) {
	c.t.Helper()
	c.inSegments = true
	if c.pendingInf >= 0 {
		c.t.Fatalf("EXT-X-PART between EXTINF and its URI:\n%s", c.body)
	}
	v, _ := tagValue(l, "#EXT-X-PART")
	p := Part{Seq: c.seq, Index: len(c.parts)}
	for _, a := range splitAttributes(v) {
		name, value, _ := strings.Cut(a, "=")
		switch name {
		case "DURATION":
			p.Duration = decimal(c.t, "DURATION", value)
		case "URI":
			p.URI = quoted(c.t, "URI", value)
		case "INDEPENDENT":
			p.Independent = value == "YES"
		default:
			c.t.Fatalf("EXT-X-PART has the unexpected attribute %q", a)
		}
	}
	if p.URI == "" || p.Duration <= 0 {
		c.t.Fatalf("EXT-X-PART %q lacks a URI or a duration", v)
	}
	c.parts = append(c.parts, p)
	c.partsSum += p.Duration
	c.m.Parts = append(c.m.Parts, p)
}

// preloadHint handles EXT-X-PRELOAD-HINT.
func (c *mediaPlaylist) preloadHint(l string) {
	c.t.Helper()
	// It may follow the segments, unlike the tags once checks.
	if c.m.Hint != "" {
		c.t.Fatalf("EXT-X-PRELOAD-HINT of TYPE=PART appears more than once:\n%s", c.body)
	}
	v, _ := tagValue(l, "#EXT-X-PRELOAD-HINT")
	for _, a := range splitAttributes(v) {
		name, value, _ := strings.Cut(a, "=")
		switch name {
		case "TYPE":
			if value != "PART" {
				c.t.Fatalf("EXT-X-PRELOAD-HINT has TYPE %q, not PART", value)
			}
		case "URI":
			c.m.Hint = quoted(c.t, "URI", value)
		default:
			c.t.Fatalf("EXT-X-PRELOAD-HINT has the unexpected attribute %q", a)
		}
	}
}

// extinf handles EXTINF.
func (c *mediaPlaylist) extinf(l string) {
	c.t.Helper()
	c.inSegments = true
	if c.pendingInf >= 0 {
		c.t.Fatalf("two EXTINF tags without a URI between them:\n%s", c.body)
	}
	v, _ := tagValue(l, "#EXTINF")
	d, title, ok := strings.Cut(v, ",")
	if !ok {
		c.t.Fatalf("EXTINF %q has no comma after its duration", v)
	}
	if !utf8.ValidString(title) || strings.ContainsFunc(title, unicode.IsControl) {
		c.t.Fatalf("EXTINF %q has a title that is not clean UTF-8", v)
	}
	c.pendingTitle = title
	f, err := strconv.ParseFloat(d, 64)
	if err != nil || f <= 0 || strings.ContainsAny(d, "eE+-") {
		c.t.Fatalf("EXTINF %q does not hold a positive decimal duration", v)
	}
	c.pendingInf = f
}

// uri handles a line that is a segment URI.
func (c *mediaPlaylist) uri(l string) {
	c.t.Helper()
	if c.pendingInf < 0 {
		c.t.Fatalf("URI %q is not preceded by EXTINF", l)
	}
	if c.pendingDisc {
		c.discSeq++
	}
	if c.mapChanged && !c.pendingDisc {
		c.t.Fatalf("EXT-X-MAP changes to %q before segment %q without an EXT-X-DISCONTINUITY:\n%s", c.mapURI, l, c.body)
	}
	if len(c.parts) > 0 && math.Abs(c.partsSum-c.pendingInf) > 0.001*float64(len(c.parts)+1) {
		c.t.Fatalf("the parts of segment %q last %.3f s in all, but its EXTINF says %.3f:\n%s", l, c.partsSum, c.pendingInf, c.body)
	}
	c.m.Segments = append(c.m.Segments, Segment{URI: l, Duration: c.pendingInf, Seq: c.seq, DiscSeq: c.discSeq, Discontinuity: c.pendingDisc, Map: c.mapURI, Date: c.pendingDate, Title: c.pendingTitle})
	c.seq++
	c.pendingInf, c.pendingDisc, c.mapChanged, c.pendingDate = -1, false, false, time.Time{}
	c.parts, c.partsSum = nil, 0
}

// finish checks what the playlist holds as a whole.
func (c *mediaPlaylist) finish() {
	c.t.Helper()
	if !c.haveTarget {
		c.t.Fatalf("the playlist has no EXT-X-TARGETDURATION:\n%s", c.body)
	}
	// Tags before the parts of the segment being cut apply to it.
	if c.pendingInf >= 0 || ((c.pendingDisc || !c.pendingDate.IsZero()) && len(c.parts) == 0) {
		c.t.Fatalf("the playlist ends with a tag that applies to no segment:\n%s", c.body)
	}
	checkParts(c.t, c.m, c.body)
	if c.seen["EXT-X-ENDLIST"] {
		c.t.Fatalf("a live playlist has EXT-X-ENDLIST")
	}
	for i, s := range c.m.Segments {
		if (s.Map == "") != (c.m.Segments[0].Map == "") {
			c.t.Fatalf("segment %d has EXT-X-MAP %q, but the first has %q", i, s.Map, c.m.Segments[0].Map)
		}
		if s.Map != "" && c.m.Version < 6 {
			c.t.Fatalf("EXT-X-MAP needs EXT-X-VERSION 6 or more, but the playlist has %d", c.m.Version)
		}
		if r := int(math.Round(s.Duration)); r > c.m.Target {
			c.t.Fatalf("segment %s lasts %.3f s, which rounds to more than the target duration %d", s.URI, s.Duration, c.m.Target)
		}
		if c.m.Version < 3 && s.Duration != math.Trunc(s.Duration) {
			c.t.Fatalf("EXTINF %.3f is not an integer, which needs EXT-X-VERSION 3", s.Duration)
		}
		if s.Date.IsZero() != c.m.Segments[0].Date.IsZero() {
			c.t.Fatalf("segment %s has EXT-X-PROGRAM-DATE-TIME %v, but the first has %v", s.URI, s.Date, c.m.Segments[0].Date)
		}
		if i > 0 && !s.Date.IsZero() {
			checkDates(c.t, c.m.Segments[i-1], s)
		}
	}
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
	// Both are written in milliseconds: the margin only allows for the
	// product's floating-point error.
	if m.PartHoldBack < 3*m.PartTarget-1e-6 {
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
