// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package ogg

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/flac"
	"github.com/xogium/skywave/internal/codec/opus"
)

// MaxSetup is the most header data one link of an Ogg stream may hold:
// every listener that joins receives it first.
const MaxSetup = 256 << 10

// MaxPacket is the largest packet of audio Skywave accepts in an Ogg
// stream: twice the largest FLAC frame it accepts, and more than any
// Opus, Vorbis or Speex packet an encoder makes. Without a bound, pages
// that continue one packet forever would make whatever collects it, as
// HLS does, hold all of them.
const MaxPacket = 2 * flac.MaxFrame

// MaxStreams is the most logical streams one link of an Ogg stream may
// hold. An audio stream has one, or two with Ogg Skeleton; each first
// page rebuilds the link's key from all of them.
const MaxStreams = 16

// Errors a Tracker returns.
var (
	// ErrUnknownCodec means a logical stream starts with a packet of no
	// codec Skywave knows, so it cannot tell where its headers end.
	ErrUnknownCodec = errors.New("a logical stream uses a codec Skywave does not know")
	// ErrNoStart means a page belongs to a logical stream whose first
	// page Skywave has not seen, so its header packets are missing.
	ErrNoStart = errors.New("a page belongs to a logical stream that did not start with its first page")
	// ErrSetupTooLarge means the header pages of one link of the stream
	// exceed MaxSetup.
	ErrSetupTooLarge = fmt.Errorf("the stream's header pages exceed %d bytes", MaxSetup)
	// ErrPacketTooLarge means a packet of audio grows past MaxPacket.
	ErrPacketTooLarge = fmt.Errorf("a packet of the stream is larger than %d bytes", MaxPacket)
	// ErrTooManyStreams means one link of the stream starts more than
	// MaxStreams logical streams.
	ErrTooManyStreams = fmt.Errorf("one link of the stream holds more than %d logical streams", MaxStreams)
)

// untilEOS marks a logical stream whose every packet is a header, as in
// Ogg Skeleton, until its last page.
const untilEOS = -1

// logical is one logical stream of the current link.
type logical struct {
	codec string
	// params describes the stream's codec and its parameters, as
	// fields of a key, and rate is the rate of its granule positions,
	// or 0 when they do not count samples.
	params string
	rate   int
	// flacBits is STREAMINFO's bits per sample for a FLAC stream, which
	// its frames may leave out, and 0 for other codecs.
	flacBits int
	// headers is how many of the stream's first packets are headers,
	// or untilEOS.
	headers int
	// ended counts the packets that have ended so far.
	ended int
	eos   bool
	// packet collects the header packet that is still arriving, and
	// size counts the bytes of the packet of audio that is.
	packet []byte
	size   int
	// sequence and granule are those of the stream's latest page, or
	// for granule the latest page that gave one; open is set when that
	// page's last packet continues on the next page. End needs them.
	sequence uint32
	granule  int64
	open     bool
	// held is how much audio the packets hold that have ended since the
	// latest page with a granule position, and starting what the packet
	// that is still open holds: see measure.
	held, starting packetAudio
}

// packetAudio is how much audio some packets hold, in samples per channel.
type packetAudio struct {
	samples int64
	// unknown counts the packets whose duration Skywave cannot tell, as
	// of codecs other than Opus and FLAC.
	unknown int64
}

// maxPacketSamples is more than a packet of a codec whose packets
// Skywave does not measure lasts: half a Vorbis block of at most 8192
// samples, or some Speex frames of at most 640.
const maxPacketSamples = 8192

// measure adds fragment f of a packet of audio to what l's packets hold.
// A packet's first bytes, which are never split, give its duration.
func (l *logical) measure(f Fragment) {
	if f.Starts {
		n, ok := 0, false
		switch l.codec {
		case "opus":
			n, ok = opus.PacketSamples(f.Data)
		case "flac":
			n, ok = flac.FrameSamples(f.Data)
		}
		l.starting = packetAudio{samples: int64(n)}
		if !ok {
			l.starting = packetAudio{unknown: 1}
		}
	}
	if f.Ends {
		l.held.samples += l.starting.samples
		l.held.unknown += l.starting.unknown
		l.starting = packetAudio{}
	}
}

// minPacketSamples is less than a packet of a codec whose packets
// Skywave does not measure lasts: a quarter of the shortest Vorbis
// block, 64 samples, twice over, or a fifth of the shortest Speex frame.
const minPacketSamples = 32

// advance returns how much audio passes until the granule position of a
// page: what it adds to the one before, but no more than the packets in
// between hold. A granule position alone does not tell, since one that
// follows a link's headers counts from the start of a stream that may
// have been joined hours later, and may also jump within a link. When it
// cannot be believed, as when it goes back, what the packets hold
// counts instead, so that a source cannot send audio as fast as it
// likes by giving granule positions that never rise.
func (l *logical) advance(granule int64) int64 {
	held := l.held
	least := l.takeHeld()
	n := granule - l.granule
	if granule <= l.granule || n < 0 {
		return least // It went back, or so far ahead that n overflowed.
	}
	if held.unknown == 0 {
		return min(n, held.samples)
	}
	if n > held.samples+held.unknown*maxPacketSamples {
		return least
	}
	return n
}

// takeHeld returns at least what the packets that ended since l's
// latest granule position hold, and forgets them.
func (l *logical) takeHeld() int64 {
	held := l.held
	l.held = packetAudio{}
	return held.samples + held.unknown*minPacketSamples
}

// seen records page p of l.
func (l *logical) seen(p Page, page []byte) {
	l.sequence = p.Sequence
	if p.Granule != -1 {
		l.granule = p.Granule
	}
	for f := range p.Fragments(page) {
		l.open = !f.Ends
	}
	if p.EOS() {
		l.eos = true
	}
}

func (l *logical) inHeaders() bool {
	return l.headers == untilEOS && !l.eos || l.ended < l.headers
}

// Tracker follows an Ogg stream page by page, as RFC 3533 groups and
// chains logical streams: a link starts with the first page of each of
// its logical streams, then their header packets, then data. A link
// ends when each of its logical streams has ended, or when a new first
// page follows data, and the next link starts over.
type Tracker struct {
	streams map[uint32]*logical
	// order holds the serial numbers of the link's logical streams in
	// the order their first pages came, and key describes them.
	order []uint32
	key   string
	// timed is the logical stream whose granule positions measure the
	// link's audio, or nil; samples and rate are the audio its pages
	// held since TakeMedia was last called.
	timed   *logical
	samples int64
	rate    int
	// data is set once a page of data has been seen in the link.
	data bool
	// setup counts the bytes of the link's header pages.
	setup int
	// tags are what the link's comment headers gave, waiting to be
	// taken by TakeTags.
	tags    codec.Tags
	hasTags bool
	// silent is set when the last page given to Next was audio of digital
	// silence.
	silent bool
}

// NewTracker returns a Tracker at the start of a stream.
func NewTracker() *Tracker { return &Tracker{streams: make(map[uint32]*logical)} }

// Next returns the role of page, the next whole page of the stream: its
// header pages are setup data, and a page of data is a join point when
// it starts with a new packet and every logical stream of the link is
// past its headers.
func (t *Tracker) Next(page []byte) (codec.Role, error) {
	t.silent = false
	p, st := Parse(page)
	if st != codec.Valid {
		return 0, errors.New("a unit given to the Ogg tracker is not a whole page")
	}
	if p.BOS() {
		return t.first(p, page)
	}
	l := t.streams[p.Serial]
	if l == nil {
		return 0, ErrNoStart
	}
	// A page that starts while its stream is in its headers is setup,
	// even when the headers end on it or it carries no packet at all.
	header := l.inHeaders()
	audioEnded := 0
	for f := range p.Fragments(page) {
		if l.inHeaders() {
			t.headerPacket(l, f)
		} else {
			if f.Starts {
				l.size = 0
			}
			if l.size += len(f.Data); l.size > MaxPacket {
				return 0, ErrPacketTooLarge
			}
			if f.Ends {
				l.size = 0
				audioEnded++
			}
			if l == t.timed {
				l.measure(f)
			}
		}
		if f.Ends {
			l.ended++
		}
	}
	var advance int64
	switch {
	case l != t.timed || header:
	case p.Granule != -1:
		advance = l.advance(p.Granule)
	case audioEnded > 0:
		// A page on which packets end must give a granule position;
		// without one, what they hold counts, or a source could send
		// audio as fast as it likes.
		advance = l.takeHeld()
	}
	l.seen(p, page)
	if header {
		return t.addSetup(page)
	}
	if advance > 0 {
		if l.rate != t.rate {
			t.samples = 0 // Media of one call is counted at one rate.
		}
		t.samples += advance
		t.rate = l.rate
	}
	if l == t.timed && l.flacBits > 0 {
		t.silent = silentFLAC(p, page, l.flacBits)
	}
	t.data = true
	if p.Continued() {
		return codec.Continue, nil
	}
	for _, other := range t.streams {
		if other.inHeaders() {
			return codec.Continue, nil
		}
	}
	return codec.Join, nil
}

// headerPacket collects a fragment of a header packet of l, and when the
// packet is whole and is l's comment header, keeps the tags it gives
// when they give a song.
// The packet is bounded by MaxSetup, as the pages carrying it are.
func (t *Tracker) headerPacket(l *logical, f Fragment) {
	if f.Starts {
		l.packet = l.packet[:0]
	}
	l.packet = append(l.packet, f.Data...)
	if !f.Ends {
		return
	}
	if body, ok := commentBody(l.codec, l.ended, l.packet); ok {
		if tags, ok := Tags(body); ok && !t.hasTags {
			if _, ok := tags.Song(); ok {
				t.tags, t.hasTags = tags, true
			}
		}
	}
	l.packet = nil
}

// TakeTags returns the tags the comment headers of the current link
// gave, once: it reports false if they give no song, or if they were
// taken already.
func (t *Tracker) TakeTags() (codec.Tags, bool) {
	tags, ok := t.tags, t.hasTags
	t.tags, t.hasTags = codec.Tags{}, false
	return tags, ok
}

// first handles the first page of a logical stream, which identifies
// its codec.
func (t *Tracker) first(p Page, page []byte) (codec.Role, error) {
	if t.data || t.allEnded() {
		// A new link of a chained stream.
		clear(t.streams)
		t.order = t.order[:0]
		t.data, t.setup = false, 0
		t.tags, t.hasTags = codec.Tags{}, false
	}
	var packet []byte
	ended := 0
	for f := range p.Fragments(page) {
		if packet == nil {
			packet = f.Data
		}
		if f.Ends {
			ended++
		}
	}
	name, headers, ok := identify(packet)
	if !ok {
		return 0, ErrUnknownCodec
	}
	params, rate := describe(name, packet)
	l := &logical{codec: name, params: params, rate: rate, headers: headers, ended: ended}
	if name == "flac" && len(packet) >= 9+4+4+14 {
		_, _, l.flacBits = flac.StreamInfoFormat(packet[9+4+4:])
	}
	l.seen(p, page)
	if _, dup := t.streams[p.Serial]; !dup {
		if len(t.order) == MaxStreams {
			return 0, ErrTooManyStreams
		}
		t.order = append(t.order, p.Serial)
	}
	t.streams[p.Serial] = l
	t.setKey()
	return t.addSetup(page)
}

// Silent reports whether the last page given to Next was a page of the
// link's timed FLAC stream holding only whole FLAC frames of digital
// silence, as flac.SilentFrame describes; FLAC in Ogg carries one frame
// per packet. A page with part of a packet, or of another codec,
// reports false. It is a codec.Silencer.
func (t *Tracker) Silent() bool { return t.silent }

// silentFLAC reports whether page, which p parsed, holds at least one
// packet and only whole packets that are FLAC frames of digital
// silence, bits being STREAMINFO's bits per sample.
func silentFLAC(p Page, page []byte, bits int) bool {
	frames := 0
	for f := range p.Fragments(page) {
		if !f.Starts || !f.Ends || !flac.SilentFrame(f.Data, bits) {
			return false
		}
		frames++
	}
	return frames > 0
}

// Key returns the codec and parameters of each logical stream of the
// current link, as a codec key. Another Ogg stream starts a new link of
// a chained stream, with header pages of its own, so the parameters
// that need not match, such as Opus's pre-skip, are left out; those
// that a player keeps from one link to the next, such as the number of
// channels, are in. With more than one logical stream, the fields of
// the n-th are prefixed with "sn.".
func (t *Tracker) Key() string { return t.key }

// TakeMedia returns the audio of the pages given to Next since the last
// call, from the granule positions and packets of the link's first
// logical stream of audio: the number of samples per channel the stream
// advanced by, at its sample rate, which for Opus is always 48000 Hz (RFC 7845). It
// is a codec.Timer.
func (t *Tracker) TakeMedia() (samples int64, rate int) {
	samples, rate = t.samples, t.rate
	t.samples = 0
	if rate == 0 {
		return 0, 0
	}
	return samples, rate
}

func (t *Tracker) setKey() {
	t.timed = nil
	for _, serial := range t.order {
		if l := t.streams[serial]; l.rate > 0 {
			t.timed = l
			break
		}
	}
	if len(t.order) == 1 {
		t.key = t.streams[t.order[0]].params
		return
	}
	var b strings.Builder
	for i, serial := range t.order {
		for f := range strings.FieldsSeq(t.streams[serial].params) {
			if b.Len() > 0 {
				b.WriteByte(' ')
			}
			fmt.Fprintf(&b, "s%d.%s", i+1, f)
		}
	}
	t.key = b.String()
}

// describe returns the codec key fields of a logical stream of codec
// name whose first packet is p, which identify accepted: its codec and
// the parameters its identification header gives, following RFC 7845
// for Opus, the FLAC Ogg mapping, the Vorbis I specification and the
// Speex manual, and the rate of its granule positions.
func describe(name string, p []byte) (params string, rate int) {
	switch name {
	case "opus":
		// Channel count at 9, mapping family at 18; for a family other
		// than 0, the stream and coupled counts and the mapping table.
		if len(p) < 19 {
			return "codec=opus", 48000
		}
		channels, family := int(p[9]), p[18]
		s := fmt.Sprintf("codec=opus channels=%d mapping_family=%d", channels, family)
		if family != 0 && len(p) >= 21+channels {
			s += fmt.Sprintf(" streams=%d coupled_streams=%d channel_mapping=%x", p[19], p[20], p[21:21+channels])
		}
		return s, 48000
	case "flac":
		// The mapping header, 9 bytes, then "fLaC" and STREAMINFO.
		if len(p) < 9+4+4+14 {
			return "codec=flac", 0
		}
		rate, channels, bits := flac.StreamInfoFormat(p[9+4+4:])
		return fmt.Sprintf("codec=flac sample_rate=%d channels=%d bits_per_sample=%d", rate, channels, bits), rate
	case "vorbis":
		// Version in 4 bytes after the 7-byte packet type and name, then
		// the channel count and the sample rate.
		if len(p) < 16 {
			return "codec=vorbis", 0
		}
		rate := binary.LittleEndian.Uint32(p[12:16])
		return fmt.Sprintf("codec=vorbis channels=%d sample_rate=%d", p[11], rate), granuleRate(rate)
	case "speex":
		// The sample rate at 36 and the channel count at 48.
		rate := binary.LittleEndian.Uint32(p[36:40])
		return fmt.Sprintf("codec=speex sample_rate=%d channels=%d", rate, binary.LittleEndian.Uint32(p[48:52])), granuleRate(rate)
	}
	return "codec=" + name, 0
}

// granuleRate returns the sample rate an identification header gives as
// the rate of the stream's granule positions, or 0, which leaves the
// stream without media time, for a rate above math.MaxInt32: far beyond
// any audio, and more than an int holds on a 32-bit system.
func granuleRate(rate uint32) int {
	if rate > math.MaxInt32 {
		return 0
	}
	return int(rate)
}

// opusEmpty is an Opus packet of one frame of 20 ms without data: its
// first byte gives CELT, full band, stereo and one frame.
const opusEmpty = 0xFC

// End returns a last page for each logical stream of the current link
// that has not reached its last page, so that the link ends as RFC 3533
// requires before a new one starts: a page with the end-of-stream flag,
// the stream's next sequence number and latest granule position, and no
// packets, or for an Opus stream past its headers one that adds no
// audio: see appendEndPage. A packet left unfinished stays unfinished,
// and a decoder drops it. The pages come in order of serial number, and End marks the
// streams as ended.
func (t *Tracker) End() []byte {
	serials := make([]uint32, 0, len(t.streams))
	for serial, l := range t.streams {
		if !l.eos {
			serials = append(serials, serial)
		}
	}
	slices.Sort(serials)
	var out []byte
	for _, serial := range serials {
		l := t.streams[serial]
		out = appendEndPage(out, serial, l.sequence+1, l.granule, l.open, !l.inHeaders(), l.params)
		l.eos = true
	}
	return out
}

// appendEndPage appends to out a page that ends the logical stream
// serial, which key describes: the end-of-stream flag, the given sequence
// number and granule position, and the continued flag when the stream's
// last packet was left open.
//
// Apple's player misses the end of a link whose last page holds no
// packets, and stops there, so in an Opus stream the page holds one whose
// only frame is empty, as RFC 6716 section 3.2.1 allows for a frame that
// was not sent. The granule position stays the same, so that a decoder
// drops what it gives, as RFC 7845 section 4.4 describes. With a mapping
// family other than 0, a packet would need a frame for each coded stream.
// A stream cut before pastHeaders, as between OpusHead and OpusTags, gets
// no packet, which would stand where a header belongs.
func appendEndPage(out []byte, serial, sequence uint32, granule int64, open, pastHeaders bool, key string) []byte {
	flags := byte(flagEOS)
	packet := !open && pastHeaders && strings.HasPrefix(key, "codec=opus ") && strings.HasSuffix(key, " mapping_family=0")
	if open {
		flags |= flagContinued
	}
	start := len(out)
	out = append(out, "OggS"...)
	out = append(out, 0, flags)
	out = binary.LittleEndian.AppendUint64(out, uint64(granule)) //nolint:gosec // The granule position is stored as its two's complement.
	out = binary.LittleEndian.AppendUint32(out, serial)
	out = binary.LittleEndian.AppendUint32(out, sequence)
	out = append(out, 0, 0, 0, 0) // The CRC.
	if packet {
		out = append(out, 1, 1, opusEmpty) // One packet of one byte.
	} else {
		out = append(out, 0) // No segments.
	}
	binary.LittleEndian.PutUint32(out[start+crcOffset:], crc(out[start:]))
	return out
}

// EndAfter returns the page that ends the logical stream of the last
// whole page at the start of b, as Tracker.End would after reading b: an
// end-of-stream page with the next sequence number and the latest
// granule position among b's pages of that stream. It returns nil when
// b starts with no whole page or that stream's last page in b already
// ends it. key is the codec key of b's stream, as Tracker.Key gives it. It
// is meant for a reader that stops reading an Ogg stream
// with a single logical stream after b, its last data, and must end the
// link before another starts.
func EndAfter(b []byte, key string) []byte {
	type state struct {
		sequence uint32
		granule  int64
		open     bool
		eos      bool
	}
	var (
		last   uint32
		found  bool
		states = map[uint32]*state{}
	)
	for len(b) > 0 {
		p, st := Parse(b)
		if st != codec.Valid {
			break
		}
		s := states[p.Serial]
		if s == nil {
			s = &state{granule: -1}
			states[p.Serial] = s
		}
		s.sequence, s.eos = p.Sequence, p.EOS()
		if p.Granule != -1 {
			s.granule = p.Granule
		}
		for f := range p.Fragments(b) {
			s.open = !f.Ends
		}
		last, found = p.Serial, true
		b = b[p.Length:]
	}
	if !found || states[last].eos {
		return nil
	}
	s := states[last]
	return appendEndPage(nil, last, s.sequence+1, s.granule, s.open, true, key)
}

func (t *Tracker) allEnded() bool {
	if len(t.streams) == 0 {
		return false
	}
	for _, l := range t.streams {
		if !l.eos {
			return false
		}
	}
	return true
}

func (t *Tracker) addSetup(page []byte) (codec.Role, error) {
	t.setup += len(page)
	if t.setup > MaxSetup {
		return 0, ErrSetupTooLarge
	}
	return codec.Setup, nil
}

// Codecs returns the codecs of the current link's logical streams, in
// no particular order.
func (t *Tracker) Codecs() []string {
	names := make([]string, 0, len(t.streams))
	for _, l := range t.streams {
		names = append(names, l.codec)
	}
	return names
}

// identify returns the codec of a logical stream from its first packet,
// and how many of its first packets are headers, from each codec's Ogg
// mapping: RFC 7845 for Opus, the Vorbis I specification, the FLAC Ogg
// mapping, the Speex manual and Ogg Skeleton.
func identify(p []byte) (name string, headers int, ok bool) {
	switch {
	case bytes.HasPrefix(p, []byte("OpusHead")):
		return "opus", 2, true
	case bytes.HasPrefix(p, []byte("\x01vorbis")):
		return "vorbis", 3, true
	case bytes.HasPrefix(p, []byte("\x7fFLAC")) && len(p) >= 9:
		// The mapping header gives the number of header packets that
		// follow it; 0 means unknown, which leaves no way to find the
		// first audio packet.
		n := int(binary.BigEndian.Uint16(p[7:9]))
		if n == 0 {
			return "", 0, false
		}
		return "flac", 1 + n, true
	case bytes.HasPrefix(p, []byte("Speex   ")) && len(p) >= 80:
		extra := binary.LittleEndian.Uint32(p[68:72])
		if extra > 16 {
			return "", 0, false
		}
		return "speex", 2 + int(extra), true
	case bytes.HasPrefix(p, []byte("fishead\x00")):
		return "skeleton", untilEOS, true
	}
	return "", 0, false
}
