// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package codec holds what the framers of every audio format share: the
// description of a frame header, and a Splitter that finds whole frames
// in a byte stream, resynchronizing on corrupt input. The framers
// themselves, in subpackages, only parse headers. Nothing here does I/O.
package codec

// Status says what a parser found at the start of a byte slice.
type Status int

// Results of parsing a header.
const (
	// Invalid means the bytes do not start with a header.
	Invalid Status = iota
	// Valid means the bytes start with a header; the Header describes it.
	Valid
	// Short means more bytes are needed to tell.
	Short
)

// Header describes the unit at the start of a byte slice: an audio
// frame, or something to drop, such as an ID3v2 tag.
type Header struct {
	// Length is the size of the whole unit in bytes, header included.
	Length int
	// Skip marks a unit that is not audio and is dropped.
	Skip bool
	// Sure marks a unit that proves itself, through checksums or an
	// unmistakable structure, so that the splitter trusts it without
	// waiting for ConfirmFrames units in a row. Units that follow it
	// may then be dropped ones.
	Sure bool
	// Samples is the number of samples per channel the frame decodes to.
	Samples int
	// SampleRate is the frame's sample rate in Hz.
	SampleRate int
	// Channels is the number of channels, or 0 when the header does not
	// say.
	Channels int
	// Key holds the stream parameters that stay the same from one frame
	// to the next in a valid stream. A change means the splitter has
	// lost track of the frames.
	Key uint32
}

// ParseFunc parses the header at the start of b. It never reads past
// the end of b, returning Short instead.
type ParseFunc func(b []byte) (Header, Status)

// ConfirmFrames is how many consecutive frames with the same Key must
// follow one another before the splitter trusts a sync word, at the
// start of a stream and after corrupt input. A single sync word is
// easily found by chance in audio data. The splitter's input must be
// able to hold this many of the format's largest units.
const ConfirmFrames = 3

// Splitter finds whole frames in a byte stream. It keeps no copy of the
// stream: the caller passes everything it has not yet consumed to Split
// and drops what Split tells it to.
type Splitter struct {
	parse ParseFunc

	synced bool
	key    uint32
	// skipping is how much of a unit to drop is still to come.
	skipping int

	// Lost counts the times the splitter lost track of frames after it
	// had found them.
	Lost int64
	// Garbage counts the bytes dropped because they were not part of a
	// frame, excluding units dropped on purpose such as ID3v2 tags.
	Garbage int64
	// sinceFrame counts the garbage bytes since the last whole frame,
	// and skippedSince the bytes of units dropped on purpose since then.
	sinceFrame, skippedSince int64
	// lens holds the lengths of the units in the run Split returned
	// last, unitSamples the samples each holds, and samples and rate the
	// audio those units hold.
	lens        []int
	unitSamples []int64
	samples     int64
	rate        int
}

// NewSplitter returns a Splitter for the format parse reads.
func NewSplitter(parse ParseFunc) *Splitter {
	return &Splitter{parse: parse}
}

// Split looks at b, the stream's bytes not yet consumed, and returns how
// many bytes at its start to drop, then how many bytes after those are
// whole frames ready to forward. The caller consumes skip+n bytes and
// keeps the rest for the next call, with more data appended. When both
// are 0, Split needs more data. Frames forwarded together share one
// Key; a frame whose end is not in b is never included.
func (s *Splitter) Split(b []byte) (skip, n int) {
	i := 0
	if s.skipping > 0 {
		i = min(s.skipping, len(b))
		s.skipping -= i
		s.skippedSince += int64(i)
		if s.skipping > 0 {
			return i, 0
		}
	}
	for {
		if !s.synced {
			found, done := s.search(b, &i)
			if !found || done {
				return i, 0
			}
		}
		start := i
		s.lens, s.unitSamples, s.samples = s.lens[:0], s.unitSamples[:0], 0
		for {
			h, st := s.parse(b[i:])
			if st == Short {
				return start, i - start
			}
			if st == Valid && h.Skip {
				if i > start {
					return start, i - start
				}
				i += s.skipUnit(h, len(b)-i)
				if s.skipping > 0 {
					return i, 0
				}
				start = i
				s.lens, s.unitSamples, s.samples = s.lens[:0], s.unitSamples[:0], 0
				continue
			}
			if st == Invalid || h.Key != s.key || h.Length <= 0 {
				s.synced = false
				s.Lost++
				if i > start {
					return start, i - start
				}
				break // Search again from here.
			}
			if h.Length > len(b)-i {
				return start, i - start
			}
			// A unit that does not prove itself is whole only if a unit
			// starts right after it: a source that lost bytes inside a
			// frame would otherwise have the frame forwarded with the
			// start of the next one. The newest frame therefore waits for
			// the next one's header.
			next := Valid
			if !h.Sure {
				_, next = s.parse(b[i+h.Length:])
			}
			if next == Short {
				return start, i - start
			}
			if next == Invalid {
				s.synced = false
				s.Lost++
				if i > start {
					return start, i - start
				}
				break // Search again from here.
			}
			i += h.Length
			s.lens = append(s.lens, h.Length)
			s.unitSamples = append(s.unitSamples, int64(h.Samples))
			s.samples += int64(h.Samples)
			s.rate = h.SampleRate
			s.sinceFrame, s.skippedSince = 0, 0
		}
	}
}

// search moves *i forward to the first position in b where
// ConfirmFrames frames with the same Key follow one another, counting
// every byte passed over as garbage. It reports whether it found one,
// and done when it dropped a unit that continues past the end of b. When
// it finds none, *i is the first position that may still start a frame
// once more data arrives.
func (s *Splitter) search(b []byte, i *int) (found, done bool) {
	for *i < len(b) {
		h, st := s.parse(b[*i:])
		switch {
		case st == Short:
			return false, false
		case st == Valid && h.Skip:
			*i += s.skipUnit(h, len(b)-*i)
			if s.skipping > 0 {
				return false, true
			}
			continue
		case st == Valid && h.Length > 0 && h.Sure:
			s.synced, s.key = true, h.Key
			return true, false
		case st == Valid && h.Length > 0:
			switch s.confirm(b[*i:], h) {
			case Valid:
				s.synced, s.key = true, h.Key
				return true, false
			case Short:
				return false, false
			}
		}
		*i++
		s.Garbage++
		s.sinceFrame++
	}
	return false, false
}

// confirm reports whether b, which starts with a frame described by
// first, holds ConfirmFrames consecutive frames with first's Key: Valid
// if so, Invalid if not, Short if b ends first.
func (s *Splitter) confirm(b []byte, first Header) Status {
	at := 0
	h := first
	for range ConfirmFrames - 1 {
		at += h.Length
		if at > len(b) {
			return Short
		}
		var st Status
		h, st = s.parse(b[at:])
		if st != Valid {
			return st
		}
		if h.Skip || h.Key != first.Key || h.Length <= 0 {
			return Invalid
		}
	}
	if at+h.Length > len(b) {
		return Short
	}
	return Valid
}

// skipUnit starts dropping the unit h, of which avail bytes are present,
// and returns how many of them to drop now.
func (s *Splitter) skipUnit(h Header, avail int) int {
	now := min(h.Length, avail)
	s.skipping = h.Length - now
	s.skippedSince += int64(now)
	return now
}

// Units returns the lengths of the whole units, in order, that make up
// the run the last call to Split returned. The slice is reused by the
// next call.
func (s *Splitter) Units() []int { return s.lens }

// UnitSamples returns the samples per channel each unit of the run Split
// returned last decodes to, in the order of Units.
func (s *Splitter) UnitSamples() []int64 { return s.unitSamples }

// Media returns the audio the run Split returned last holds, as a
// number of samples per channel at rate Hz, from the frame headers. The
// frames of a run share one Key, which holds the sample rate for
// formats whose rate may change. rate is 0 when the headers do not give
// it, as a FLAC frame header may leave it to STREAMINFO.
func (s *Splitter) Media() (samples int64, rate int) { return s.samples, s.rate }

// Key returns the Key of the frames Split returned last, which every
// frame since the splitter last found its way shares, or 0 before the
// first frame.
func (s *Splitter) Key() uint32 { return s.key }

// Unsynced returns the number of garbage bytes dropped since the last
// whole frame, or since the start of the stream.
func (s *Splitter) Unsynced() int64 { return s.sinceFrame }

// Skipped returns the number of bytes of units dropped on purpose, such
// as ID3v2 tags, since the last whole frame, or since the start of the
// stream.
func (s *Splitter) Skipped() int64 { return s.skippedSince }

// ID3v2 parses an ID3v2 tag header at the start of b, as defined in the
// ID3v2.2, 2.3 and 2.4 specifications, and returns a Header that drops
// the whole tag. Encoders put such a tag at the start of MP3 and
// sometimes ADTS streams.
func ID3v2(b []byte) (Header, Status) {
	const headerLen = 10
	for i, c := range []byte("ID3") {
		if i >= len(b) {
			return Header{}, Short
		}
		if b[i] != c {
			return Header{}, Invalid
		}
	}
	if len(b) < headerLen {
		return Header{}, Short
	}
	if b[3] == 0xFF || b[4] == 0xFF {
		return Header{}, Invalid
	}
	size := 0
	for _, c := range b[6:10] {
		if c&0x80 != 0 {
			return Header{}, Invalid
		}
		size = size<<7 | int(c)
	}
	length := headerLen + size
	if b[3] >= 4 && b[5]&0x10 != 0 {
		length += headerLen // A footer follows the tag.
	}
	return Header{Length: length, Skip: true}, Valid
}

// Role says what a whole unit of a stream is to a listener.
type Role int

// Roles of a unit.
const (
	// Join is audio a decoder can begin with, given the stream's setup:
	// a new listener may start here.
	Join Role = iota
	// Continue is audio a decoder cannot begin with, such as the rest
	// of a packet that started in the previous unit.
	Continue
	// Setup is data a decoder needs before any audio, such as a
	// format's header packets. It is kept and sent to new listeners
	// first, and passed on to the listeners already connected, as a
	// format whose streams can start again within a stream needs, such
	// as a new link of a chained Ogg stream.
	Setup
	// SetupOnce is data a decoder needs before any audio, like Setup,
	// but that a stream of the format carries only once, at its start,
	// such as native FLAC's marker and STREAMINFO. It is kept and sent to
	// new listeners first, but never passed on to the listeners already
	// connected.
	SetupOnce
)

// A Tracker follows a stream whose units a Splitter has found, one unit
// at a time and in order, and tells the role of each. Formats in which
// every frame stands alone need none.
type Tracker interface {
	// Next returns the role of the next whole unit of the stream. An
	// error means the stream cannot be served: it says why. Next may
	// change unit in place, for example to mark the last header block
	// it keeps, so the caller passes a copy it owns.
	Next(unit []byte) (Role, error)
}

// An Ender is a Tracker that can close a stream it has followed, such as
// an Ogg stream whose logical streams have not reached their last page.
type Ender interface {
	// End returns data that closes what the stream has left open when
	// it stops in the middle, as when its source is cut off, so that a
	// different stream can follow it; nil when nothing is open. After
	// End, nothing is open.
	End() []byte
}

// A Keyer is a Tracker that can tell which streams of its format a
// listener already playing one can go on playing when the other follows
// it: two streams whose keys are the same. Without a Keyer, the stream's
// content type is its key.
type Keyer interface {
	// Key returns the stream's key, or "" until the stream has shown
	// enough to tell.
	Key() string
}

// A Timer is a Tracker that measures the audio in the units it follows,
// for formats whose frame headers alone cannot tell, such as Ogg, where
// it comes from granule positions.
type Timer interface {
	// TakeMedia returns the audio in the units given to Next since the
	// last call, as a number of samples per channel at rate Hz. rate is
	// 0 when those units held no audio it could measure.
	TakeMedia() (samples int64, rate int)
}

// A Silencer is a Tracker that can tell, without decoding, whether a
// unit's audio is digital silence, every sample zero.
type Silencer interface {
	// Silent reports whether the last unit given to Next held audio
	// that is digital silence throughout. It reports false for a unit
	// it cannot tell about.
	Silent() bool
}

// Tags are the fields of metadata a stream carries itself, such as the
// comment header of a link of a chained Ogg stream. An empty field is
// absent.
type Tags struct {
	Artist, Title, Album, Date, Genre, ISRC, Label string
}

// Song returns the display string the tags give: "Artist - Title" when
// both are present, or whichever of the two is, and false when neither
// is.
func (t Tags) Song() (string, bool) {
	switch {
	case t.Artist != "" && t.Title != "":
		return t.Artist + " - " + t.Title, true
	case t.Title != "":
		return t.Title, true
	case t.Artist != "":
		return t.Artist, true
	}
	return "", false
}

// A Tagger is a Tracker that also finds metadata in the stream itself,
// such as the comment headers of a new link of a chained Ogg stream.
type Tagger interface {
	// TakeTags returns the newest tags found since the last call that
	// give a song, and false if none were found.
	TakeTags() (Tags, bool)
}
