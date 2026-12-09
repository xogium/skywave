// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package hls cuts a mount's stream into HTTP Live Streaming segments,
// as RFC 8216 describes, and writes the playlists that list them. A
// Segmenter receives the stream as a stream.Tap, so segments are cut
// once per mount, as the stream is published, and shared by every
// listener.
package hls

import (
	"bytes"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/formats"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/stream"
)

// Settings are a mount's HLS settings.
type Settings struct {
	// Enabled turns segmenting on.
	Enabled bool
	// Segment is the longest a segment may be.
	Segment time.Duration
	// Window is how many segments a media playlist lists.
	Window int
}

// on reports whether segmenting is on with usable settings.
func (s Settings) on() bool { return s.Enabled && s.Segment >= time.Second && s.Window > 0 }

// retained returns how many segments are kept: the window, and as many
// again plus one, so that a segment can still be fetched for as long as
// a playlist that listed it is in use (RFC 8216 section 6.2.2).
func (s Settings) retained() int { return 2*s.Window + 1 }

// Retention returns how long a segment can be fetched after it was cut,
// at most.
func (s Settings) Retention() time.Duration { return time.Duration(s.retained()) * s.Segment }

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

// Extension and Content-Type of fMP4 media segments, and the extension
// of initialization segments.
const (
	fmp4Ext         = "m4s"
	fmp4ContentType = "audio/mp4"
	InitExt         = "mp4"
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

// Init is an fMP4 initialization segment, shared read-only by every
// listener.
type Init struct {
	// Seq is the sequence number of the first segment it was made for,
	// which names it.
	Seq  uint64
	Data []byte
}

// Segment is one cut segment, shared read-only by every listener.
type Segment struct {
	// Seq is the segment's media sequence number.
	Seq uint64
	// Data is the segment as served.
	Data []byte
	// Duration is the length of the segment's audio.
	Duration time.Duration
	// Discontinuity is set when the segment starts a stream that does
	// not continue the previous segment's.
	Discontinuity bool
	// Init is the initialization segment of an fMP4 segment, or nil for
	// packed audio.
	Init *Init
	// Date is the wall-clock time of the segment's first sample, as
	// EXT-X-PROGRAM-DATE-TIME gives it.
	Date time.Time
	// Song is the song its audio belongs to, as EXTINF gives it, or "".
	Song string
	// discSeq is the segment's discontinuity sequence number.
	discSeq uint64
}

// Snapshot is a Segmenter's state at one moment, which never changes
// once published, so that requests read it without a lock.
type Snapshot struct {
	// Enabled is the setting it was made with.
	Enabled bool
	// Running is set while a stream is running, and StreamType is the
	// content type of the running or last stream.
	Running    bool
	StreamType string
	// Packaged is set when that stream can be packaged for HLS.
	Packaged bool
	// Ext and ContentType are the segments' extension and Content-Type,
	// and Codecs the CODECS attribute, empty until a segment is cut.
	Ext, ContentType, Codecs string
	// Segments are the segments kept, oldest first, with consecutive
	// sequence numbers.
	Segments []*Segment
	// Window is how many of the newest segments playlists list, and
	// Target the target duration in seconds.
	Window int
	Target int
	// Retention is how long a segment can be fetched after it was cut.
	Retention time.Duration
}

// Listed returns the segments a media playlist lists: the newest
// Window ones.
func (s *Snapshot) Listed() []*Segment {
	return s.Segments[max(0, len(s.Segments)-s.Window):]
}

// Init returns the initialization segment named seq that a kept segment
// uses, or nil.
func (s *Snapshot) Init(seq uint64) *Init {
	for _, seg := range s.Segments {
		if seg.Init != nil && seg.Init.Seq == seq {
			return seg.Init
		}
	}
	return nil
}

// Segment returns the segment numbered seq, or nil if it is not kept.
func (s *Snapshot) Segment(seq uint64) *Segment {
	if len(s.Segments) == 0 || seq < s.Segments[0].Seq {
		return nil
	}
	i := seq - s.Segments[0].Seq
	if i >= uint64(len(s.Segments)) {
		return nil
	}
	return s.Segments[i]
}

// Segmenter cuts the stream it receives as a stream.Tap into segments
// of whole frames, each at most the configured segment length, and
// keeps the newest of them. Requests read its Snapshot.
type Segmenter struct {
	// mu guards the fields below. It is taken after the Output's lock
	// and never held during I/O.
	mu  sync.Mutex
	set Settings
	// pack packages the running stream, or is nil.
	pack       *packaging
	running    bool
	streamType string
	codecs     string
	ext, ctype string
	// cur is the segment being cut, starting with its timestamp tag, or
	// nil; curSamples and curRate are its audio, and curDisc says it
	// follows a discontinuity.
	cur        []byte
	curSamples int64
	curRate    int
	curDisc    bool
	// meta is the metadata of the newest chunk, and curMeta that of the
	// segment being cut: of its first frame or sample.
	meta    *meta.Block
	curMeta *meta.Block
	// pendingDisc marks the next segment as following a discontinuity.
	pendingDisc bool
	// For fMP4: pz finds the samples; track is the decoder configuration
	// of the segments being cut and init their initialization segment,
	// nil until the next segment begins; frag holds the samples of the
	// segment being cut, fragSamples their duration, and fragStart the
	// decode time of the first. trackStart is the decode time at which
	// track began and trackSamples the duration of its samples since.
	pz           packetizer
	track        *track
	init         *Init
	frag         []sample
	fragSamples  int64
	fragStart    uint64
	trackStart   uint64
	trackSamples uint64
	// timeline is the audio of every frame segmented, which timestamps
	// count from.
	timeline stream.Timeline
	segs     []*Segment
	next     uint64
	discSeq  uint64
	// lastSize is the size of the last segment cut, to size the next.
	lastSize int
	// now reads the clock. The last chunk segmented arrived at
	// arrived, when the timeline stood at arrivedAt; curStart is where
	// the segment being cut begins on the timeline. lastDate and
	// lastDuration are the date and length of the last segment cut, and
	// slew the filtered difference between when segments arrive and
	// when their dates say they began.
	now          func() time.Time
	arrived      time.Time
	arrivedAt    time.Duration
	curStart     time.Duration
	lastDate     time.Time
	lastDuration time.Duration
	slew         time.Duration

	snap atomic.Pointer[Snapshot]
}

// NewSegmenter returns a Segmenter with the settings set, whose first
// segment is numbered first. Numbering from the Unix time in seconds
// when the Segmenter is made keeps numbers rising across restarts, so a
// cache never holds an older segment under a new segment's number.
func NewSegmenter(set Settings, first uint64) *Segmenter {
	s := &Segmenter{set: set, next: first, now: time.Now}
	s.publish()
	return s
}

// Snapshot returns the Segmenter's current state.
func (s *Segmenter) Snapshot() *Snapshot { return s.snap.Load() }

// SetSettings replaces the settings. A new segment length applies from
// the next segment, a new window at once; turning segmenting off drops
// every segment.
func (s *Segmenter) SetSettings(set Settings) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.set = set
	if !set.on() {
		s.cur, s.curSamples, s.segs, s.pendingDisc = nil, 0, nil, false
		s.dropFragment()
		s.track, s.init = nil, nil
		s.lastDate = time.Time{}
	}
	s.trim()
	s.publish()
}

// Start begins a stream of contentType. A segment the previous stream
// left unfinished is cut, and the new stream's first segment is marked
// as a discontinuity.
func (s *Segmenter) Start(contentType string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.finish()
	s.pack = packagingFor(contentType)
	s.pz, s.track, s.init = nil, nil, nil
	if s.pack != nil && s.pack.newPacketizer != nil {
		s.pz = s.pack.newPacketizer()
	}
	s.running, s.streamType, s.codecs = true, contentType, ""
	s.publish()
}

// Boundary marks where another encoder's data continues the running
// stream: the segment being cut ends there, and the next one follows a
// discontinuity. Timestamps go on from where they were, and an fMP4
// initialization segment is kept while the decoder configuration stays
// the same.
func (s *Segmenter) Boundary() {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.next
	s.finish()
	if s.next != next {
		s.publish()
	}
}

// End ends the running stream, cutting what is left of its last segment.
func (s *Segmenter) End() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.finish()
	s.pack, s.pz, s.track, s.init, s.running = nil, nil, nil, nil, false
	s.publish()
}

// finish cuts the segment being cut, if any, and marks the next one as
// following a discontinuity. s.mu is held.
func (s *Segmenter) finish() {
	if s.cur != nil || len(s.frag) > 0 {
		s.cut()
	}
	s.pendingDisc = len(s.segs) > 0
}

// Chunk segments a published chunk. For packed audio it holds whole
// frames, which a segment may start at when join is set; for fMP4 its
// packetizer finds the samples, in it and in setup. The chunk's media
// is not used: each frame or packet gives its own duration. Metadata md
// that differs from the previous chunk's ends the segment being cut, so
// that each segment's metadata is that of all its audio.
func (s *Segmenter) Chunk(data []byte, join bool, _ stream.Media, setup *stream.Setup, md *meta.Block) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.set.on() || s.pack == nil {
		return
	}
	// The wall clock, without the monotonic reading, so that dates
	// follow it when it is set.
	now := s.now().Round(0)
	// The chunk's audio ends where the timeline will stand once it is
	// read: segments it cuts are dated by the chunks before it.
	defer func() { s.arrived, s.arrivedAt = now, s.timeline.Duration() }()
	next := s.next
	if !md.Equal(s.meta) {
		s.meta = md
		if s.cur != nil || len(s.frag) > 0 {
			s.cut()
		}
	}
	if s.pz != nil {
		other := s.pz.unsupported()
		s.pz.chunk(data, setup, s.addSample)
		if s.next != next || s.pz.unsupported() != other {
			s.publish()
		}
		return
	}
	defer func() {
		if s.next != next {
			s.publish()
		}
	}()
	if s.cur == nil && !join {
		return
	}
	for len(data) > 0 {
		h, st := s.pack.parse(data)
		if st != codec.Valid || h.Length <= 0 || h.Length > len(data) || h.SampleRate <= 0 {
			// Sources publish whole frames only; anything else is kept
			// with the segment being cut rather than dropped.
			if s.cur != nil {
				s.cur = append(s.cur, data...)
			}
			break
		}
		frame := data[:h.Length]
		data = data[h.Length:]
		samples := int64(h.Samples)
		if s.cur != nil && (h.SampleRate != s.curRate || s.curSamples+samples > s.limit(h.SampleRate)) {
			s.cut()
		}
		if s.cur == nil {
			s.begin(h.SampleRate)
		}
		if s.codecs == "" {
			s.codecs = s.pack.codecs(frame)
		}
		s.cur = append(s.cur, frame...)
		s.curSamples += samples
		s.timeline.Add(stream.Media{Samples: samples, Rate: h.SampleRate})
	}
}

// addSample adds one fMP4 sample of track t to the segment being cut,
// cutting it first if t needs another initialization segment, or if
// the sample would make it longer than the segment length. s.mu is
// held.
func (s *Segmenter) addSample(t *track, smp sample) {
	if s.track != t {
		if s.track == nil || s.track.key != t.key {
			if len(s.frag) > 0 {
				s.cut()
			}
			// A new decoder configuration cannot continue the old one.
			s.pendingDisc = s.pendingDisc || s.track != nil
			s.init = nil
			s.trackStart = ticksAt(s.timeline.Duration(), t.timescale)
			s.trackSamples = 0
		}
		s.track = t
	}
	n := int64(smp.samples)
	if len(s.frag) > 0 && s.fragSamples+n > s.limit(int(t.timescale)) {
		s.cut()
	}
	if len(s.frag) == 0 {
		if s.init == nil {
			s.init = &Init{Seq: s.next, Data: t.initSegment()}
		}
		s.fragStart = s.trackStart + s.trackSamples
		s.curMeta = s.meta
		s.curStart = s.timeline.Duration()
		s.curDisc, s.pendingDisc = s.pendingDisc, false
		s.ext, s.ctype, s.codecs = s.pack.ext, s.pack.contentType, t.codecs
	}
	s.frag = append(s.frag, smp)
	s.fragSamples += n
	s.trackSamples += uint64(smp.samples)
	s.timeline.Add(stream.Media{Samples: n, Rate: int(t.timescale)})
}

// dropFragment forgets the fMP4 segment being cut. s.mu is held.
func (s *Segmenter) dropFragment() {
	// The samples alias published chunks; clearing lets those go.
	clear(s.frag)
	s.frag, s.fragSamples = s.frag[:0], 0
}

// limit returns the most samples at rate Hz a segment may hold. s.mu is
// held.
func (s *Segmenter) limit(rate int) int64 {
	sec := int64(s.set.Segment / time.Second)
	rest := int64(s.set.Segment % time.Second)
	return sec*int64(rate) + rest*int64(rate)/int64(time.Second)
}

// begin starts a segment of audio at rate Hz with its timestamp tag,
// then its metadata tag. s.mu is held.
func (s *Segmenter) begin(rate int) {
	s.cur = timestampTag(make([]byte, 0, s.lastSize+s.lastSize/8+timestampTagLen), s.timeline.Duration())
	s.cur = metadataTag(s.cur, s.meta)
	s.curMeta = s.meta
	s.curRate, s.curSamples = rate, 0
	s.curStart = s.timeline.Duration()
	s.curDisc, s.pendingDisc = s.pendingDisc, false
	s.ext, s.ctype = s.pack.ext, s.pack.contentType
}

// cut ends the segment being cut and keeps it. An fMP4 segment's
// metadata goes in an emsg box before its movie fragment. s.mu is
// held.
func (s *Segmenter) cut() {
	seg := &Segment{Seq: s.next, Discontinuity: s.curDisc}
	if s.curMeta != nil {
		seg.Song = s.curMeta.Title()
	}
	if len(s.frag) > 0 {
		seq := uint32(s.next) //nolint:gosec // The fragment and event numbers wrap, which players ignore.
		data := make([]byte, 0, s.lastSize+s.lastSize/8)
		if tag := metadataTag(nil, s.curMeta); len(tag) > 0 {
			data = appendEmsg(data, s.track.timescale, s.fragStart, seq, tag)
		}
		seg.Data = s.track.appendFragment(data, seq, s.fragStart, s.frag)
		seg.Duration = stream.Media{Samples: s.fragSamples, Rate: int(s.track.timescale)}.Duration()
		seg.Init = s.init
		s.dropFragment()
	} else {
		seg.Data = bytes.Clone(s.cur)
		seg.Duration = stream.Media{Samples: s.curSamples, Rate: s.curRate}.Duration()
	}
	if seg.Discontinuity {
		s.discSeq++
	}
	seg.Date = s.date(seg)
	seg.discSeq = s.discSeq
	s.next++
	s.lastSize = len(seg.Data)
	s.cur, s.curSamples, s.curMeta = nil, 0, nil
	s.segs = append(s.segs, seg)
	s.trim()
}

// Slewing: each segment's date follows the previous one's end, moved by
// a correction toward the date its arrival gives: the arrival of the
// last chunk segmented before it was cut, less the audio from the
// segment's start to that chunk's end. The difference is smoothed by an exponential filter that
// weighs each segment by 1/slewFilter, and corrected by 1/slewGain of
// it per segment, at most slewLimit of the previous segment's length,
// the audio the correction is for: 1000 ppm.
// Dates thus follow the source's clock, and the arrival jitter is
// averaged out, while players see segment lengths that differ from
// their dates by no more than a clock in error.
const (
	slewFilter = 8
	slewGain   = 8
	slewLimit  = 1000
)

// date returns the date of seg, which is being cut, and keeps it for
// the next segment's. The first segment, and the first after a
// discontinuity, is dated from its arrival alone, but never before the
// previous segment's end. s.mu is held.
func (s *Segmenter) date(seg *Segment) time.Time {
	at, when := s.arrivedAt, s.arrived
	if when.IsZero() {
		at, when = s.timeline.Duration(), s.now().Round(0)
	}
	arrived := when.Add(s.curStart - at)
	var d time.Time
	switch {
	case s.lastDate.IsZero():
		d, s.slew = arrived, 0
	case seg.Discontinuity:
		d, s.slew = arrived, 0
		if prevEnd := s.lastDate.Add(s.lastDuration); d.Before(prevEnd) {
			d = prevEnd
		}
	default:
		expected := s.lastDate.Add(s.lastDuration)
		s.slew += (arrived.Sub(expected) - s.slew) / slewFilter
		// The correction is for the time the previous segment took, so
		// it is limited by that segment's length.
		limit := s.lastDuration / slewLimit
		d = expected.Add(min(max(s.slew/slewGain, -limit), limit))
	}
	s.lastDate, s.lastDuration = d, seg.Duration
	return d
}

// trim drops the oldest segments beyond those kept. s.mu is held.
func (s *Segmenter) trim() {
	if n := len(s.segs) - s.set.retained(); n > 0 {
		// A new slice, so that published snapshots keep theirs and the
		// dropped segments can be freed.
		s.segs = append([]*Segment(nil), s.segs[n:]...)
	}
}

// publish stores a snapshot of the current state. s.mu is held.
func (s *Segmenter) publish() {
	streamType, packaged := s.streamType, s.pack != nil
	if s.pz != nil {
		if other := s.pz.unsupported(); other != "" {
			streamType, packaged = other, false
		}
	}
	snap := &Snapshot{
		Enabled:     s.set.on(),
		Running:     s.running,
		StreamType:  streamType,
		Packaged:    packaged || (!s.running && len(s.segs) > 0),
		Ext:         s.ext,
		ContentType: s.ctype,
		Codecs:      s.codecs,
		Segments:    s.segs[:len(s.segs):len(s.segs)],
		Window:      s.set.Window,
		Retention:   s.set.Retention(),
	}
	snap.Target = targetDuration(s.set.Segment, snap.Listed())
	s.snap.Store(snap)
}

// Bytes returns the bytes of the segments the snapshot keeps, their
// initialization segments left out.
func (s *Snapshot) Bytes() int64 {
	var n int64
	for _, seg := range s.Segments {
		n += int64(len(seg.Data))
	}
	return n
}

// targetDuration returns the EXT-X-TARGETDURATION for segments at most
// segment long, of which listed are listed: segment rounded up to whole
// seconds, or more if a listed segment, rounded to the nearest second,
// is longer (RFC 8216 section 4.3.3.1).
func targetDuration(segment time.Duration, listed []*Segment) int {
	t := int((segment + time.Second - 1) / time.Second)
	for _, seg := range listed {
		t = max(t, int((seg.Duration+time.Second/2)/time.Second))
	}
	return max(t, 1)
}
