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

// packaging is how a format's frames become packed audio segments.
type packaging struct {
	// ext is the segment URL's extension and contentType the segment's
	// Content-Type.
	ext, contentType string
	parse            codec.ParseFunc
	// codecs returns the CODECS attribute value for a stream whose first
	// frame is frame.
	codecs func(frame []byte) string
}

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
	// pendingDisc marks the next segment as following a discontinuity.
	pendingDisc bool
	// timeline is the audio of every frame segmented, which timestamps
	// count from.
	timeline stream.Timeline
	segs     []*Segment
	next     uint64
	discSeq  uint64
	// lastSize is the size of the last segment cut, to size the next.
	lastSize int

	snap atomic.Pointer[Snapshot]
}

// NewSegmenter returns a Segmenter with the settings set, whose first
// segment is numbered first. Numbering from the Unix time in seconds
// when the Segmenter is made keeps numbers rising across restarts, so a
// cache never holds an older segment under a new segment's number.
func NewSegmenter(set Settings, first uint64) *Segmenter {
	s := &Segmenter{set: set, next: first}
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
	s.running, s.streamType, s.codecs = true, contentType, ""
	s.publish()
}

// End ends the running stream, cutting what is left of its last segment.
func (s *Segmenter) End() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.finish()
	s.pack, s.running = nil, false
	s.publish()
}

// finish cuts the segment being cut, if any, and marks the next one as
// following a discontinuity. s.mu is held.
func (s *Segmenter) finish() {
	if s.cur != nil {
		s.cut()
	}
	s.pendingDisc = len(s.segs) > 0
}

// Chunk segments a published chunk: whole frames, which a segment may
// start at when join is set. The chunk's media and setup data are not
// used: each frame's own header gives its length.
func (s *Segmenter) Chunk(data []byte, join bool, _ stream.Media, _ *stream.Setup) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.set.on() || s.pack == nil || (s.cur == nil && !join) {
		return
	}
	cut := false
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
			cut = true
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
	if cut {
		s.publish()
	}
}

// limit returns the most samples at rate Hz a segment may hold. s.mu is
// held.
func (s *Segmenter) limit(rate int) int64 {
	sec := int64(s.set.Segment / time.Second)
	rest := int64(s.set.Segment % time.Second)
	return sec*int64(rate) + rest*int64(rate)/int64(time.Second)
}

// begin starts a segment of audio at rate Hz with its timestamp tag.
// s.mu is held.
func (s *Segmenter) begin(rate int) {
	s.cur = timestampTag(make([]byte, 0, s.lastSize+s.lastSize/8+timestampTagLen), s.timeline.Duration())
	s.curRate, s.curSamples = rate, 0
	s.curDisc, s.pendingDisc = s.pendingDisc, false
	s.ext, s.ctype = s.pack.ext, s.pack.contentType
}

// cut ends the segment being cut and keeps it. s.mu is held.
func (s *Segmenter) cut() {
	seg := &Segment{
		Seq:           s.next,
		Data:          bytes.Clone(s.cur),
		Duration:      stream.Media{Samples: s.curSamples, Rate: s.curRate}.Duration(),
		Discontinuity: s.curDisc,
	}
	if seg.Discontinuity {
		s.discSeq++
	}
	seg.discSeq = s.discSeq
	s.next++
	s.lastSize = len(s.cur)
	s.cur, s.curSamples = nil, 0
	s.segs = append(s.segs, seg)
	s.trim()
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
	snap := &Snapshot{
		Enabled:     s.set.on(),
		Running:     s.running,
		StreamType:  s.streamType,
		Packaged:    s.pack != nil || (!s.running && len(s.segs) > 0),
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
