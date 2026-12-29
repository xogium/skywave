// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package hls

import (
	"time"
)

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
	// Data is the segment as served, or nil when it is only on disk,
	// where Open gives it. Size is its length.
	Data []byte
	Size int
	// Duration is the length of the segment's audio.
	Duration time.Duration
	// Discontinuity is set when the segment starts a stream that does
	// not continue the previous segment's.
	Discontinuity bool
	// Init is the initialization segment of an fMP4 segment, or nil for
	// packed audio.
	Init *Init
	// Ext and ContentType are the segment's extension and Content-Type,
	// those of the stream it was cut from.
	Ext, ContentType string
	// Date is the wall-clock time of the segment's first sample, as
	// EXT-X-PROGRAM-DATE-TIME gives it.
	Date time.Time
	// Song is the song its audio belongs to, as EXTINF gives it, or "".
	Song string
	// from and to are when the chunks that hold its first and its last
	// audio arrived. Unlike Date, they are on the clock of the mount's
	// song log however far ahead of real time the source sends.
	from, to time.Time
	// discSeq is the segment's discontinuity sequence number.
	discSeq uint64
	// file is the segment's file on disk, or nil when it is kept in
	// memory.
	file *cacheFile
}

// Part is one partial segment of low-latency HLS: whole frames of its
// parent segment, starting with their own timestamp, shared read-only
// by every listener.
type Part struct {
	// Seq is the parent segment's media sequence number and Index the
	// part's place in it, from 0.
	Seq   uint64
	Index int
	// Head and Body are the part as served, one after the other. For
	// packed audio, Head is the part's tags and Body lies within the
	// bytes of its parent segment, from offset at, which are not copied
	// for it; an fMP4 part is all in Body. Ext and ContentType are its
	// parent segment's.
	Head, Body       []byte
	at               int
	Ext, ContentType string
	// Duration is the length of the part's audio.
	Duration time.Duration
}

// PartGroup is the parts of one cut segment.
type PartGroup struct {
	// Seq is the segment's media sequence number.
	Seq   uint64
	Parts []*Part
	// Duration is the segment's.
	Duration time.Duration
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
	// Ext and ContentType are the extension and Content-Type of the
	// segments of that stream, which those of an earlier one may differ
	// from, and Codecs the CODECS attribute, empty until a segment is
	// cut.
	Ext, ContentType, Codecs string
	// Segments are the segments kept, oldest first, with consecutive
	// sequence numbers.
	Segments []*Segment
	// Window is how many of the newest segments playlists list, and
	// Target the target duration in seconds.
	Window int
	Target int
	// rewind is how many of the newest segments the rewind playlist
	// lists, or 0 when there is none, and rewindTarget its target
	// duration. skip is set on what Rewind returns.
	rewind, rewindTarget int
	skip                 bool
	// Retention is how long a segment can be fetched after it was cut,
	// when the segments are as long as the settings let them be.
	Retention time.Duration
	// PartTarget is the longest a partial segment may be, or that of the
	// parts kept that lasts longest if one frame made it longer, or 0
	// when no partial segments are cut.
	PartTarget time.Duration
	// Parts holds the parts of the newest cut segments that still keep
	// theirs, oldest first.
	Parts []PartGroup
	// Next is the sequence number of the segment being cut, and Current
	// its parts so far. CurrentDisc, CurrentInit and CurrentDate are its
	// discontinuity, initialization segment and date, which apply from
	// its first part.
	Next        uint64
	Current     []*Part
	CurrentDisc bool
	CurrentInit *Init
	CurrentDate time.Time
	// currentFrom is when the segment being cut began to arrive.
	currentFrom time.Time
	// standing is set while a stream packaged in another way than the
	// segments listed has not had its first segment cut, so that nothing
	// of it is shown yet.
	standing bool
	// offAir is when the segments of the last stream to end leave the
	// playlist.
	offAir time.Time
	// changed is closed when a newer snapshot replaces this one.
	changed chan struct{}
	// shared holds the snapshot's encoded playlists, those of Rewind
	// included, or nil for a snapshot that encodes one for each request.
	shared *sharedPlaylists
}

// Changed returns a channel that is closed once a newer snapshot
// replaces s, so that a request can wait for a part or segment to
// appear without polling.
func (s *Snapshot) Changed() <-chan struct{} { return s.changed }

// Part returns part index of segment seq, or nil if it is not kept.
func (s *Snapshot) Part(seq uint64, index int) *Part {
	if index < 0 {
		return nil
	}
	if seq == s.Next {
		if index < len(s.Current) {
			return s.Current[index]
		}
		return nil
	}
	if g := s.group(seq); g != nil && index < len(g.Parts) {
		return g.Parts[index]
	}
	return nil
}

// group returns the parts of cut segment seq, or nil.
func (s *Snapshot) group(seq uint64) *PartGroup {
	if len(s.Parts) == 0 || seq < s.Parts[0].Seq {
		return nil
	}
	for i := range s.Parts {
		if s.Parts[i].Seq == seq {
			return &s.Parts[i]
		}
	}
	return nil
}

// HasPart reports whether part index of segment seq exists, as a
// blocking playlist reload asks (draft-pantos-hls-rfc8216bis section
// 6.2.5.2): an index past a cut segment's last part stands for the
// first part of the segment after it, and a cut segment whose parts are
// no longer kept, or that had none, has every part.
func (s *Snapshot) HasPart(seq uint64, index int) bool {
	for {
		switch {
		case seq > s.Next:
			return false
		case seq == s.Next:
			return index < len(s.Current)
		}
		g := s.group(seq)
		if g == nil || index < len(g.Parts) {
			return true
		}
		seq, index = seq+1, 0
	}
}

// Listed returns the segments a media playlist lists: the newest
// Window ones.
func (s *Snapshot) Listed() []*Segment {
	return s.Segments[max(0, len(s.Segments)-s.Window):]
}

// OffAir reports whether, at now, the last stream ended longer ago than
// the segments the playlist listed then last, so that nothing in it is
// new to any player. A rewind playlist, which is there to go back to
// what was played, never is.
func (s *Snapshot) OffAir(now time.Time) bool {
	return !s.Running && !s.skip && len(s.Segments) > 0 && now.After(s.offAir)
}

// Rewind returns the snapshot as the rewind playlist shows it, which
// lists every segment that hls_rewind covers and offers delta updates,
// or nil when the mount keeps no rewind.
func (s *Snapshot) Rewind() *Snapshot {
	if s.rewind == 0 {
		return nil
	}
	r := *s
	r.Window, r.Target, r.skip = s.rewind, s.rewindTarget, true
	return &r
}

// Init returns the initialization segment named seq that a kept segment
// uses, or the one being cut, whose parts need it already, or nil.
func (s *Snapshot) Init(seq uint64) *Init {
	if s.CurrentInit != nil && s.CurrentInit.Seq == seq {
		return s.CurrentInit
	}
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

// Bytes returns the bytes of the segments the snapshot keeps in memory
// and on disk, their initialization segments left out. A segment that
// is in both counts in both.
func (s *Snapshot) Bytes() (memory, disk int64) {
	for _, seg := range s.Segments {
		memory += int64(len(seg.Data))
		if seg.file != nil && seg.file.state.Load() == fileKept {
			disk += seg.file.size
		}
	}
	return memory, disk
}
