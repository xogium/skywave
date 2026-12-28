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
	"sync"
	"sync/atomic"
	"time"

	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/stream"
)

// Settings are a mount's HLS settings.
type Settings struct {
	// Enabled turns segmenting on.
	Enabled bool
	// Segment is the longest a segment may be, but for one frame more
	// of packed audio, as Segmenter describes.
	Segment time.Duration
	// Window is how many segments a media playlist lists, unless they
	// last less than minTargets target durations: then it lists more.
	Window int
	// Part is the longest a low-latency partial segment may be, but for
	// a part of one frame that is longer by itself, or 0 for no partial
	// segments.
	Part time.Duration
	// Rewind is how far back the rewind playlist goes, or 0 for none,
	// and OnDisk says that segments older than the window are kept in
	// the Segmenter's Cache instead of memory.
	Rewind time.Duration
	OnDisk bool
}

// maxRewindSegments is the most segments a rewind playlist lists, so
// that a source that changes its metadata all the time, which ends a
// segment each time, cannot make endless short ones. It is enough for
// the longest rewind with the shortest hls_segment.
const maxRewindSegments = 10800

// minTargets is how many target durations a live playlist must last for
// segments to be removed from it (RFC 8216 section 6.2.2).
const minTargets = 3

// maxWindowSegments is the most segments a media playlist lists to last
// minTargets target durations, so that a source that changes its
// metadata with every frame cannot make endless ones. Twice as many are
// kept at most.
const maxWindowSegments = 600

// parts reports whether partial segments are cut.
func (s Settings) parts() bool { return s.on() && s.Part > 0 }

// on reports whether segmenting is on with usable settings.
func (s Settings) on() bool { return s.Enabled && s.Segment >= time.Second && s.Window > 0 }

// retained returns how many segments are kept at least: the window, and
// as many again plus one. When segments differ in length, use says how
// much longer one is kept.
func (s Settings) retained() int { return 2*s.Window + 1 }

// Retention returns how long a segment can be fetched after it was cut,
// at most.
func (s Settings) Retention() time.Duration {
	window := max(time.Duration(s.Window)*s.Segment, minTargets*time.Duration(targetDuration(s.Segment, nil))*time.Second)
	return max(2*window+s.Segment, s.rewindKept())
}

// rewindKept returns how long after its end a segment is kept for the
// rewind: while the rewind playlist lists it, and as long again, since a
// player may go on using the last playlist that listed it (RFC 8216
// section 6.2.2).
func (s Settings) rewindKept() time.Duration {
	if s.Rewind <= 0 {
		return 0
	}
	return 2*s.Rewind + s.Segment
}

// partState is the Segmenter state for cutting partial segments,
// guarded by its mu.
type partState struct {
	// For partial segments: partHead is the tags of the packed audio
	// part being cut, or nil, and partAt where in cur its frames begin;
	// partOpen says an fMP4 part is being cut, from sample partFrom of
	// frag, at decode time partStart. partSamples is the part's audio.
	// curParts are the parts of the segment being cut, groups those of
	// the cut segments that keep them, and changed says a part was cut
	// since the last snapshot.
	partHead    []byte
	partAt      int
	partOpen    bool
	partFrom    int
	partStart   uint64
	partSamples int64
	curParts    []*Part
	groups      []PartGroup
	changed     bool
}

// fmp4State is the Segmenter state for fragmented MP4, guarded by its
// mu.
type fmp4State struct {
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
}

// use follows a segment through the playlist: longest is the length of
// the longest playlist that listed it, left is set once none does, and
// until is how much audio must follow the segment before it may be
// dropped. A player may go on with the last playlist it loaded, so a
// segment can be fetched after it left for its own length and that of
// the longest playlist (RFC 8216 section 6.2.2).
type use struct {
	longest, until time.Duration
	left           bool
}

// Segmenter cuts the stream it receives as a stream.Tap into segments
// of whole frames, each at most the configured segment length, and
// keeps the newest of them. Requests read its Snapshot.
//
// A full segment of packed audio is cut only once two frames follow it.
// When the stream ends, another encoder continues it or the metadata
// changes after one, that frame ends the full segment instead, which is
// then one frame longer than the segment length: players that detect
// the format of each segment, such as GStreamer, do not recognize a
// single frame as MP3 or AAC.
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
	// ext and ctype are the extension and Content-Type of the segments
	// of the running stream, or of the last one that could be packaged.
	ext, ctype string
	// cur is the segment being cut, starting with its timestamp tag, or
	// nil; curSamples and curRate are its audio, and curDisc says it
	// follows a discontinuity.
	cur        []byte
	curSamples int64
	curRate    int
	curDisc    bool
	// tail is the frame after the full segment cur, of tailSamples
	// samples at curRate, held until the next frame tells which segment
	// it belongs to, or nil.
	tail        []byte
	tailSamples int64
	// meta is the metadata of the newest chunk, and curMeta that of the
	// segment being cut: of its first frame or sample.
	meta    *meta.Block
	curMeta *meta.Block
	// pendingDisc marks the next segment as following a discontinuity.
	pendingDisc bool
	partState
	// curDate is the date of the segment being cut, fixed at the end of
	// the chunk it begins in, once that chunk's arrival is known, and
	// before its first part is published, since that part carries it;
	// datePending says it is not fixed yet.
	curDate     time.Time
	datePending bool
	// noParts says the segment being cut began before hls_part last
	// changed, so it gets no parts: they would not cover all its audio,
	// or not follow the part target.
	noParts bool
	fmp4State
	// timeline is the audio of every frame segmented, which timestamps
	// count from.
	timeline stream.Timeline
	segs     []*Segment
	// uses follows the segments of segs, by index; the newest may lack
	// theirs until the next snapshot.
	uses []use
	// files keeps the segments' files, or is nil without a Cache.
	files *cacheFiles
	// closed is set once the mount is gone.
	closed  bool
	next    uint64
	discSeq uint64
	// first and firstRewind are the numbers of the first segments that
	// the playlist and the rewind playlist listed last, or may list.
	first, firstRewind uint64
	// listedCodecs is the CODECS attribute of the last segment cut.
	listedCodecs string
	// offAir is when the ended stream's segments leave the playlist.
	offAir time.Time
	// lastSize is the size of the last segment cut, to size the next.
	lastSize int
	// chunkAt is when the chunk being segmented arrived, and curFrom
	// when the one that the segment being cut begins in did.
	chunkAt time.Time
	curFrom time.Time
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

// SetCache makes the Segmenter keep segments in c when its settings say
// so; path, the mount's, names it in the log. It must be called before
// the Segmenter receives anything.
func (s *Segmenter) SetCache(c *Cache, path string) { s.files = &cacheFiles{cache: c, path: path} }

// Close drops every segment, and their files. The Segmenter ignores what
// it receives afterwards.
func (s *Segmenter) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	s.set.Enabled = false
	s.drop()
	s.publish()
	if s.files != nil {
		s.files.close()
	}
}

// drop forgets every segment, and the one being cut. s.mu is held.
func (s *Segmenter) drop() {
	s.cur, s.curSamples, s.pendingDisc = nil, 0, false
	s.tail = nil
	s.partHead, s.partOpen, s.partSamples, s.curParts, s.groups = nil, false, 0, nil, nil
	s.dropOldest(len(s.segs))
	s.dropFragment()
	s.track, s.init = nil, nil
	if s.pack != nil && s.pack.newPacketizer != nil {
		// What passes while segmenting is off is not followed.
		s.pz = s.pack.newPacketizer()
	}
	s.lastDate, s.arrived = time.Time{}, time.Time{}
}

// dropOldest forgets the n oldest segments and removes their files. s.mu
// is held.
func (s *Segmenter) dropOldest(n int) {
	if n <= 0 {
		return
	}
	for _, seg := range s.segs[:n] {
		if seg.file != nil {
			seg.file.files.remove(seg.file)
		}
	}
	// A new slice, so that published snapshots keep theirs and the
	// dropped segments can be freed.
	s.segs = append([]*Segment(nil), s.segs[n:]...)
	s.uses = append([]use(nil), s.uses[min(n, len(s.uses)):]...)
}

// Snapshot returns the Segmenter's current state.
func (s *Segmenter) Snapshot() *Snapshot { return s.snap.Load() }

// SetSettings replaces the settings. A new segment length or window
// applies at once, to the segment being cut too; turning segmenting off
// drops every segment.
func (s *Segmenter) SetSettings(set Settings) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	old := s.set
	s.set = set
	if !set.on() {
		s.drop()
	}
	if set.Part != old.Part || !set.parts() {
		// Parts of another length must not be listed under the new part
		// target, and the segment being cut is left without parts.
		s.partHead, s.partOpen, s.partSamples, s.curParts, s.groups = nil, false, 0, nil, nil
		s.noParts = s.cur != nil || len(s.frag) > 0
	}
	s.trim()
	s.publish()
}

// Start begins a stream of contentType. A segment the previous stream
// left unfinished is cut, and the new stream's first segment is marked
// as a discontinuity. When the previous stream's segments have left the
// playlist because it ended long ago, they do not come back to it.
func (s *Segmenter) Start(contentType string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.finish()
	if !s.running && len(s.segs) > 0 && s.snap.Load().OffAir(s.now()) {
		s.first = s.next
	}
	s.pack = packagingFor(contentType)
	s.pz, s.track, s.init = nil, nil, nil
	if s.pack != nil && s.pack.newPacketizer != nil {
		s.pz = s.pack.newPacketizer()
	}
	if s.pack != nil {
		// The playlist hints at the new stream's first part before any
		// of it is cut.
		s.ext, s.ctype = s.pack.ext, s.pack.contentType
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
// The playlist lists its segments for as long as they last, so that
// players can play what they have not heard yet.
func (s *Segmenter) End() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.finish()
	s.pack, s.pz, s.track, s.init, s.running = nil, nil, nil, nil, false
	s.offAir = s.now()
	for _, seg := range s.segs[len(s.segs)-min(len(s.segs), s.listed(s.windowed(), &s.first)):] {
		s.offAir = s.offAir.Add(seg.Duration)
	}
	s.publish()
}

// finish cuts the segment being cut, if any, and marks the next one as
// following a discontinuity. s.mu is held.
func (s *Segmenter) finish() {
	if s.cur != nil || len(s.frag) > 0 {
		s.cut()
	}
	s.pendingDisc = len(s.segs) > 0
	// What comes next may arrive hours later, and in a chunk that makes
	// more than a segment: the last arrival says nothing of its date.
	s.arrived = time.Time{}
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
	if !s.set.on() || s.pack == nil || s.closed {
		return
	}
	// The wall clock, without the monotonic reading, so that dates
	// follow it when it is set.
	now := s.now().Round(0)
	s.chunkAt = now
	next := s.next
	other := ""
	if s.pz != nil {
		other = s.pz.unsupported()
	}
	defer func() {
		// The chunk's audio ends where the timeline now stands. A segment
		// that began in it is dated by it; segments it cut were dated
		// by the chunks before it.
		s.arrived, s.arrivedAt = now, s.timeline.Duration()
		if s.tail != nil {
			s.arrivedAt += stream.Media{Samples: s.tailSamples, Rate: s.curRate}.Duration()
		}
		s.fixDate()
		if s.next != next || s.changed || (s.pz != nil && s.pz.unsupported() != other) {
			s.publish()
		}
	}()
	if !md.Equal(s.meta) {
		s.meta = md
		if s.cur != nil || len(s.frag) > 0 {
			s.cut()
		}
	}
	if s.pz != nil {
		s.pz.chunk(data, setup, s.addSample)
		return
	}
	if s.cur == nil && !join {
		return
	}
	for len(data) > 0 {
		h, st := s.pack.parse(data)
		if st != codec.Valid || h.Length <= 0 || h.Length > len(data) || h.SampleRate <= 0 {
			// Sources publish whole frames only; anything else is kept
			// with the segment being cut rather than dropped.
			switch {
			case s.tail != nil:
				s.tail = append(s.tail, data...)
			case s.cur != nil:
				s.cur = append(s.cur, data...)
			}
			break
		}
		frame := data[:h.Length]
		data = data[h.Length:]
		samples := int64(h.Samples)
		switch {
		case s.cur == nil:
			s.begin(h.SampleRate)
		case h.SampleRate != s.curRate:
			s.cut()
			s.begin(h.SampleRate)
		case s.tail != nil:
			// Two frames follow the full segment: they begin the next.
			tail, tailSamples := s.tail, s.tailSamples
			s.tail = nil
			s.cut()
			s.begin(h.SampleRate)
			s.addFrame(tail, tailSamples)
		}
		// Checked after the held frame too, which may be long enough to
		// leave no room for this one.
		if s.curSamples > 0 && s.curSamples+samples > s.limit(h.SampleRate) {
			s.tail, s.tailSamples = bytes.Clone(frame), samples
			continue
		}
		if s.codecs == "" {
			s.codecs = s.pack.codecs(frame)
		}
		s.addFrame(frame, samples)
	}
}

// addFrame adds a frame of packed audio of so many samples at curRate
// to the segment being cut, and to its part. s.mu is held.
func (s *Segmenter) addFrame(frame []byte, samples int64) {
	if s.set.parts() && !s.noParts {
		if s.partHead != nil && s.partSamples+samples > s.partLimit(s.curRate) {
			s.cutPart()
		}
		if s.partHead == nil {
			s.partHead, s.partAt = timestampTag(make([]byte, 0, timestampTagLen), s.timeline.Duration()), len(s.cur)
			if len(s.curParts) == 0 {
				s.partHead = metadataTag(s.partHead, s.curMeta)
			}
		}
		s.partSamples += samples
	}
	s.cur = append(s.cur, frame...)
	s.curSamples += samples
	s.timeline.Add(stream.Media{Samples: samples, Rate: s.curRate})
}

// longestSample is the longest sample addSample takes: the longest
// hls_segment the configuration allows. No frame of a real stream comes
// near it; the longest FLAC frame, 65535 samples, lasts about 8 seconds
// at 8 kHz.
const longestSample = 30 * time.Second

// addSample adds one fMP4 sample of track t to the segment being cut,
// cutting it first if t needs another initialization segment, or if
// the sample would make it longer than the segment length. A sample
// longer than longestSample is dropped: a FLAC track's timescale is the
// rate its STREAMINFO declares, so a source that declares 1 Hz would
// make each frame last over an hour, and the target duration, and every
// wait and session time derived from it, would follow. s.mu is held.
func (s *Segmenter) addSample(t *track, smp sample) {
	if int64(smp.samples) > samplesIn(longestSample, int(t.timescale)) {
		return
	}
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
		s.curStart, s.curFrom = s.timeline.Duration(), s.chunkAt
		s.curDisc, s.pendingDisc = s.pendingDisc, false
		s.datePending, s.noParts = true, false
		s.codecs = t.codecs
	}
	if s.set.parts() && !s.noParts {
		if s.partOpen && s.partSamples+n > s.partLimit(int(t.timescale)) {
			s.cutPart()
		}
		if !s.partOpen {
			s.partOpen, s.partFrom, s.partSamples = true, len(s.frag), 0
			s.partStart = s.trackStart + s.trackSamples
		}
		s.partSamples += n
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
func (s *Segmenter) limit(rate int) int64 { return samplesIn(s.set.Segment, rate) }

// partLimit returns the most samples at rate Hz a part may hold. s.mu
// is held.
func (s *Segmenter) partLimit(rate int) int64 { return samplesIn(s.set.Part, rate) }

// samplesIn returns how many samples at rate Hz fit in d.
func samplesIn(d time.Duration, rate int) int64 {
	sec := int64(d / time.Second)
	rest := int64(d % time.Second)
	return sec*int64(rate) + rest*int64(rate)/int64(time.Second)
}

// cutPart ends the part being cut and adds it to the segment's parts.
// An fMP4 part is a movie fragment of its own samples, the first with
// the segment's emsg box, like the segment. s.mu is held.
func (s *Segmenter) cutPart() {
	p := &Part{Seq: s.next, Index: len(s.curParts), Ext: s.ext, ContentType: s.ctype}
	if s.partOpen {
		seq := uint32(s.next) //nolint:gosec // The fragment and event numbers wrap, which players ignore.
		var data []byte
		if tag := metadataTag(nil, s.curMeta); len(tag) > 0 && p.Index == 0 {
			data = appendEmsg(data, s.track.timescale, s.partStart, seq, tag)
		}
		p.Body = s.track.appendFragment(data, seq, s.partStart, s.frag[s.partFrom:])
		p.Duration = stream.Media{Samples: s.partSamples, Rate: int(s.track.timescale)}.Duration()
	} else {
		// cur only ever grows, so these bytes stay as they are.
		p.Head, p.Body, p.at = s.partHead, s.cur[s.partAt:len(s.cur):len(s.cur)], s.partAt
		p.Duration = stream.Media{Samples: s.partSamples, Rate: s.curRate}.Duration()
	}
	s.partHead, s.partOpen, s.partSamples = nil, false, 0
	s.curParts = append(s.curParts, p)
	s.changed = true
}

// begin starts a segment of audio at rate Hz with its timestamp tag,
// then its metadata tag. s.mu is held.
func (s *Segmenter) begin(rate int) {
	s.cur = timestampTag(make([]byte, 0, s.lastSize+s.lastSize/8+timestampTagLen), s.timeline.Duration())
	s.cur = metadataTag(s.cur, s.meta)
	s.curMeta = s.meta
	s.curRate, s.curSamples = rate, 0
	s.curStart, s.curFrom = s.timeline.Duration(), s.chunkAt
	s.curDisc, s.pendingDisc = s.pendingDisc, false
	s.datePending, s.noParts = true, false
}

// cut ends the segment being cut, with the frame held after it, if any,
// and keeps it. An fMP4 segment's metadata goes in an emsg box before
// its movie fragment. s.mu is held.
func (s *Segmenter) cut() {
	if s.tail != nil {
		s.addFrame(s.tail, s.tailSamples)
		s.tail = nil
	}
	if s.partHead != nil || s.partOpen {
		s.cutPart()
	}
	seg := &Segment{Seq: s.next, Discontinuity: s.curDisc, Ext: s.ext, ContentType: s.ctype, from: s.curFrom, to: s.curFrom}
	if s.arrived.After(seg.to) {
		seg.to = s.arrived
	}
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
		s.moveParts(seg.Data)
		seg.Duration = stream.Media{Samples: s.curSamples, Rate: s.curRate}.Duration()
	}
	if seg.Discontinuity {
		s.discSeq++
	}
	if s.repackages(seg.Init != nil) {
		s.first, s.firstRewind = seg.Seq, seg.Seq
	}
	s.listedCodecs = s.codecs
	s.fixDate()
	seg.Date = s.curDate
	s.lastDuration = seg.Duration
	seg.discSeq = s.discSeq
	if len(s.curParts) > 0 {
		s.groups = append(s.groups, PartGroup{Seq: seg.Seq, Parts: s.curParts, Duration: seg.Duration})
		s.curParts = nil
	}
	s.next++
	seg.Size = len(seg.Data)
	s.lastSize = seg.Size
	if s.onDisk() {
		seg.file = s.files.put(seg.Seq, seg.Data)
	}
	s.cur, s.curSamples, s.curMeta = nil, 0, nil
	s.segs = append(s.segs, seg)
	s.trim()
}

// moveParts makes the parts of the segment being cut, of packed audio, lie
// within data, a copy of cur, so that cur, which has room to spare, need
// not be kept for them. Snapshots published before go on using the old
// parts, which do not change. s.mu is held.
func (s *Segmenter) moveParts(data []byte) {
	parts := make([]*Part, len(s.curParts))
	for i, old := range s.curParts {
		p := *old
		end := p.at + len(p.Body)
		p.Body = data[p.at:end:end]
		parts[i] = &p
	}
	s.curParts = parts
}

// repackages reports whether the segments kept last are packaged in
// another way than fmp4 says. Those of both kinds are never in one
// playlist: EXT-X-MAP applies to every segment after it (RFC 8216
// section 4.3.2.5) and nothing takes it back, so packed audio after fMP4
// would be declared to need an initialization segment, and players that
// settle on a kind when they open the playlist fail at the other. s.mu
// is held.
func (s *Segmenter) repackages(fmp4 bool) bool {
	return len(s.segs) > 0 && (s.segs[len(s.segs)-1].Init != nil) != fmp4
}

// expired returns how many of the oldest segments are no longer needed.
// A segment whose file was lost is needed only as long as without a
// rewind, and those before it go with it, since a playlist has no gaps.
// s.mu is held.
func (s *Segmenter) expired() int {
	kept, most := s.set.rewindKept(), 2*maxWindowSegments
	if s.set.Rewind > 0 {
		most = 2 * maxRewindSegments
	}
	n := 0
	var after time.Duration
	for i := len(s.segs) - 1; i >= 0; i-- {
		seg, newer := s.segs[i], len(s.segs)-1-i
		lost := seg.file != nil && seg.file.state.Load() == fileLost
		if n == 0 && newer >= s.set.retained() && (after >= kept || newer >= most || lost) {
			n = i + 1
		}
		after += seg.Duration
	}
	// Of these, a segment that a playlist may still be used for keeps the
	// newer ones too, even when they are shorter and not needed as long.
	over := len(s.segs) - most
	for i := range n {
		after -= s.segs[i].Duration
		if i >= over && (i >= len(s.uses) || !s.uses[i].left || after < s.uses[i].until) {
			return i
		}
	}
	return n
}

// evict takes the segments that are on disk out of memory, except for
// those of the window and one more, which players load all the time.
// Segments without a file, cut before a reload put the rewind on disk,
// are given one, newest first, and leave memory once it is written: a
// few at a time, so that new segments always find room in the queue.
// s.mu is held.
func (s *Segmenter) evict() {
	copied := false
	for i := len(s.segs) - s.windowed() - 2; i >= 0; i-- {
		seg := s.segs[i]
		if seg.Data == nil {
			continue
		}
		move := seg.file == nil && s.onDisk() && s.files.pending.Load() < maxPending/2
		if !move && (seg.file == nil || seg.file.state.Load() != fileKept) {
			continue
		}
		if !copied {
			// Published snapshots keep their slice and segments.
			s.segs, copied = append([]*Segment(nil), s.segs...), true
		}
		changed := *seg
		if move {
			changed.file = s.files.put(seg.Seq, seg.Data)
		} else {
			changed.Data = nil
		}
		s.segs[i] = &changed
	}
}

// onDisk reports whether segments are kept on disk for the rewind. s.mu
// is held.
func (s *Segmenter) onDisk() bool { return s.files != nil && s.set.OnDisk && s.set.Rewind > 0 }

// rewound returns how many of the newest segments the rewind playlist
// lists: those hls_rewind covers, at least the window. s.mu is held.
func (s *Segmenter) rewound() int {
	if s.set.Rewind <= 0 || !s.set.on() {
		return 0
	}
	n := 0
	var length time.Duration
	window := s.windowed()
	for n < len(s.segs) && n < maxRewindSegments && (n < window || length < s.set.Rewind) {
		n++
		length += s.segs[len(s.segs)-n].Duration
	}
	return max(n, window)
}

// windowed returns how many of the newest segments the playlist is meant
// to list: the window, or more while those last less than minTargets
// target durations. s.mu is held.
func (s *Segmenter) windowed() int {
	n := min(s.set.Window, len(s.segs))
	target := targetDuration(s.set.Segment, s.segs[len(s.segs)-n:])
	var length time.Duration
	for _, seg := range s.segs[len(s.segs)-n:] {
		length += seg.Duration
	}
	for n < len(s.segs) && n < maxWindowSegments && length < minTargets*time.Duration(target)*time.Second {
		n++
		seg := s.segs[len(s.segs)-n : len(s.segs)-n+1]
		length += seg[0].Duration
		target = max(target, targetDuration(s.set.Segment, seg))
	}
	return max(n, s.set.Window)
}

// follow records which segments a playlist of the newest n lists, and how
// long those that it no longer does must be kept. s.mu is held.
func (s *Segmenter) follow(n int) {
	for len(s.uses) < len(s.segs) {
		s.uses = append(s.uses, use{})
	}
	from := max(0, len(s.segs)-n)
	var after time.Duration
	for i := len(s.segs) - 1; i >= from; i-- {
		after += s.segs[i].Duration
	}
	length := after
	for i := from; i < len(s.segs); i++ {
		s.uses[i].longest = max(s.uses[i].longest, length)
	}
	for i := from - 1; i >= 0 && !s.uses[i].left; i-- {
		s.uses[i].left = true
		s.uses[i].until = after + s.segs[i].Duration + s.uses[i].longest
		after += s.segs[i].Duration
	}
}

// trim drops the oldest segments beyond those kept, and the parts of
// segments that ended more than six target durations ago: three in
// playlists, then three more to be fetched (draft-pantos-hls-rfc8216bis
// section 6.2.2). s.mu is held.
func (s *Segmenter) trim() {
	s.dropOldest(s.expired())
	s.evict()
	keep := 6 * time.Duration(targetDuration(s.set.Segment, s.segs[max(0, len(s.segs)-s.windowed()):])) * time.Second
	var after time.Duration
	i := len(s.groups)
	for i > 0 && after < keep {
		i--
		after += s.groups[i].Duration
	}
	if i > 0 {
		s.groups = append([]PartGroup(nil), s.groups[i:]...)
	}
}

// listed returns how many of the newest segments a playlist meant to list
// n of them lists, and keeps the number of the first in first. A segment
// that left the playlist does not come back when a reload makes it
// longer, since EXT-X-MEDIA-SEQUENCE may only rise (RFC 8216 section
// 6.2.2): the playlist grows with the segments cut from then on. s.mu is
// held.
func (s *Segmenter) listed(n int, first *uint64) int {
	from := max(0, len(s.segs)-n)
	for from < len(s.segs) && s.segs[from].Seq < *first {
		from++
		n = len(s.segs) - from
	}
	if from < len(s.segs) {
		*first = s.segs[from].Seq
	}
	return n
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
		changed:     make(chan struct{}),
		shared:      new(sharedPlaylists),
		Next:        s.next,
		Parts:       s.groups[:len(s.groups):len(s.groups)],
		Current:     s.curParts[:len(s.curParts):len(s.curParts)],
		CurrentDisc: s.curDisc,
		CurrentInit: s.init,
		CurrentDate: s.curDate,
		currentFrom: s.curFrom,
		Enabled:     s.set.on(),
		Running:     s.running,
		StreamType:  streamType,
		Packaged:    packaged || (!s.running && len(s.segs) > 0),
		Ext:         s.ext,
		ContentType: s.ctype,
		Codecs:      s.codecs,
		Segments:    s.segs[:len(s.segs):len(s.segs)],
		Window:      s.listed(s.windowed(), &s.first),
		Retention:   s.set.Retention(),
		offAir:      s.offAir,
	}
	if s.pack != nil && s.repackages(s.pz != nil) {
		// Until the new stream's first segment is cut, playlists stand
		// still at the end of the previous stream.
		last := s.segs[len(s.segs)-1]
		snap.Ext, snap.ContentType, snap.Codecs = last.Ext, last.ContentType, s.listedCodecs
		snap.Current, snap.CurrentInit, snap.CurrentDisc, snap.standing = nil, nil, false, true
	}
	s.follow(snap.Window)
	snap.Target = targetDuration(s.set.Segment, snap.Listed())
	if snap.rewind = s.listed(s.rewound(), &s.firstRewind); snap.rewind > 0 {
		snap.rewindTarget = targetDuration(s.set.Segment, snap.Segments[max(0, len(snap.Segments)-snap.rewind):])
	}
	if s.set.parts() {
		snap.PartTarget = s.partTarget()
	}
	s.changed = false
	if old := s.snap.Swap(snap); old != nil {
		close(old.changed)
	}
}

// partTarget returns the PART-TARGET of the parts kept: the longest a
// part may be, or more if one is longer, since a frame longer than that
// is a part of its own and no part may last longer than the target
// (draft-pantos-hls-rfc8216bis section 4.4.3.7). That length is rounded
// up to whole milliseconds, as playlists write it, so that three times
// the target as written is never more than PART-HOLD-BACK. s.mu is held.
func (s *Segmenter) partTarget() time.Duration {
	longest := s.set.Part
	for _, g := range s.groups {
		for _, p := range g.Parts {
			longest = max(longest, p.Duration)
		}
	}
	for _, p := range s.curParts {
		longest = max(longest, p.Duration)
	}
	if longest == s.set.Part {
		return longest
	}
	return (longest + time.Millisecond - 1).Truncate(time.Millisecond)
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
