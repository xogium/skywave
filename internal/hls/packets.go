// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package hls

import (
	"bytes"
	"slices"

	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/flac"
	"github.com/xogium/skywave/internal/codec/ogg"
	"github.com/xogium/skywave/internal/codec/opus"
	"github.com/xogium/skywave/internal/stream"
)

// emitFunc receives each sample a packetizer finds, with the track it
// belongs to.
type emitFunc func(t *track, s sample)

// packetizer finds the samples of a stream packaged as fMP4 in the
// chunks an Output publishes, and the track they belong to.
type packetizer interface {
	// chunk reads one chunk, whose setup data is setup, and passes each
	// whole sample to emit. A sample may alias the chunk.
	chunk(data []byte, setup *stream.Setup, emit emitFunc)
	// unsupported returns the name of the stream's codec when it is one
	// that cannot be packaged, or "".
	unsupported() string
}

// oggPacketizer follows the Opus or FLAC logical stream of each link of
// a chained Ogg stream: the first such stream to start in a link, whose
// header packets give its track and whose other packets are samples.
// Other logical streams, such as Ogg Skeleton, are ignored.
type oggPacketizer struct {
	// serial is the followed stream's serial number, while have is set;
	// ended is set once its last page has passed, and audio once it has
	// had a sample, either of which lets a new link's stream take over.
	serial             uint32
	have, ended, audio bool
	// codec is "opus" or "flac"; headers counts the header packets
	// still to come after the identification header.
	codec   string
	headers int
	// track is the followed stream's track, or nil until its
	// identification header has been read.
	track *track
	// partial holds a packet that continues on a later page; dropping
	// is set while the rest of a packet whose start was missed passes.
	partial  []byte
	dropping bool
	// other names a logical stream's codec that cannot be packaged,
	// while no stream that can has started.
	other string
	// setup is the setup data last looked at by join.
	setup *stream.Setup
}

// chunk reads the Ogg pages of data. When it has not seen the link they
// belong to begin, as when HLS is turned on while a source streams, it
// reads the link's header pages from setup first.
func (p *oggPacketizer) chunk(data []byte, setup *stream.Setup, emit emitFunc) {
	if setup != nil && setup != p.setup {
		p.join(data, setup, emit)
	}
	p.pages(data, emit)
}

// join starts over with the link whose header pages setup holds, when the
// first page of data is one of that link's and the stream followed, if
// any, is not.
func (p *oggPacketizer) join(data []byte, setup *stream.Setup, emit emitFunc) {
	pg, st := ogg.Parse(data)
	if st != codec.Valid || pg.BOS() {
		return
	}
	var serials []uint32
	for _, part := range setup.Parts() {
		serials = append(serials, ogg.Serials(part)...)
	}
	if !slices.Contains(serials, pg.Serial) {
		return // A header page of the next link.
	}
	if !p.have || !slices.Contains(serials, p.serial) {
		*p = oggPacketizer{track: p.track}
		for _, part := range setup.Parts() {
			p.pages(part, emit)
		}
	}
	p.setup = setup
}

// pages reads the Ogg pages of data.
func (p *oggPacketizer) pages(data []byte, emit emitFunc) {
	for len(data) > 0 {
		pg, st := ogg.Parse(data)
		if st != codec.Valid {
			return // Sources publish whole pages only.
		}
		page := data[:pg.Length]
		data = data[pg.Length:]
		if pg.BOS() {
			p.start(pg, page)
		}
		if !p.have || pg.Serial != p.serial {
			continue
		}
		for f := range pg.Fragments(page) {
			p.fragment(f, emit)
		}
		if pg.EOS() {
			p.ended = true
		}
	}
}

// start looks at the first page of a logical stream, and follows it if
// it is Opus or FLAC and no stream of the link is followed yet.
func (p *oggPacketizer) start(pg ogg.Page, page []byte) {
	var first []byte
	for f := range pg.Fragments(page) {
		first = f.Data
		break
	}
	name := ""
	switch {
	case bytes.HasPrefix(first, []byte("OpusHead")):
		name = "opus"
	case bytes.HasPrefix(first, []byte("\x7fFLAC")):
		name = "flac"
	case bytes.HasPrefix(first, []byte("\x01vorbis")):
		p.other = "Ogg Vorbis"
		return
	case bytes.HasPrefix(first, []byte("Speex   ")):
		p.other = "Ogg Speex"
		return
	default:
		return // Skeleton or another stream that carries no audio.
	}
	if p.have && !p.ended && !p.audio {
		return // A second audio stream of the same link.
	}
	*p = oggPacketizer{serial: pg.Serial, have: true, codec: name, headers: -1, track: p.track, setup: p.setup}
}

// fragment reads one packet fragment of the followed stream.
func (p *oggPacketizer) fragment(f ogg.Fragment, emit emitFunc) {
	switch {
	case f.Starts && f.Ends:
		p.partial, p.dropping = nil, false
		p.packet(f.Data, emit)
		return
	case f.Starts:
		p.partial, p.dropping = append(p.partial[:0:0], f.Data...), false
	case p.partial == nil || p.dropping:
		// The rest of a packet whose start was missed.
		p.dropping = !f.Ends
		return
	case len(p.partial)+len(f.Data) > ogg.MaxPacket:
		// Sources refuse such a packet; a feed of the mount that did
		// not would make partial grow for as long as the packet does.
		p.partial, p.dropping = nil, !f.Ends
		return
	default:
		p.partial = append(p.partial, f.Data...)
	}
	if f.Ends {
		pkt := p.partial
		p.partial = nil
		p.packet(pkt, emit)
	}
}

// packet reads one whole packet of the followed stream.
func (p *oggPacketizer) packet(pkt []byte, emit emitFunc) {
	switch {
	case p.headers < 0:
		p.identify(pkt)
		return
	case p.headers > 0:
		p.headers--
		return
	case p.track == nil:
		return // The identification header could not be read.
	}
	var n int
	var ok bool
	if p.codec == "opus" {
		n, ok = opus.PacketSamples(pkt)
	} else {
		n, ok = flac.FrameSamples(pkt)
	}
	if !ok {
		return // Not a packet a player could decode.
	}
	p.audio = true
	emit(p.track, sample{data: pkt, samples: uint32(n)}) //nolint:gosec // At most 65536.
}

// flacMappingLen is the size of the Ogg FLAC mapping header that comes
// before the native marker: 0x7F, "FLAC", the version and the number
// of header packets that follow.
const flacMappingLen = 9

// identify reads the identification header of the followed stream,
// whose track it keeps unless the previous link's has the same key.
func (p *oggPacketizer) identify(pkt []byte) {
	p.headers = 0
	var t *track
	switch p.codec {
	case "opus":
		h, err := opus.ParseHead(pkt)
		if err != nil {
			p.track = nil
			return
		}
		t = opusTrack(h)
		p.headers = 1 // The comment header.
	case "flac":
		// The mapping header, "fLaC", then STREAMINFO with its block
		// header, as the first packet; the other metadata blocks follow,
		// one packet each.
		at := flacMappingLen + 4
		if len(pkt) < at+4+streamInfoLen || pkt[at]&0x7F != 0 {
			p.track = nil
			return
		}
		p.headers = int(pkt[7])<<8 | int(pkt[8])
		t = flacTrack(pkt[at+4:])
	}
	if t == nil {
		p.track = nil
		return
	}
	if p.track == nil || p.track.key != t.key {
		p.track = t
	}
}

// unsupported names a codec that cannot be packaged, while no stream
// that can has started.
func (p *oggPacketizer) unsupported() string {
	if p.have {
		return ""
	}
	return p.other
}

// flacPacketizer reads native FLAC: whole frames, with the stream's
// STREAMINFO in its setup data.
type flacPacketizer struct {
	setup *stream.Setup
	track *track
}

// chunk reads the frames of data.
func (p *flacPacketizer) chunk(data []byte, setup *stream.Setup, emit emitFunc) {
	if setup != p.setup {
		p.setup = setup
		p.update(setup)
	}
	for len(data) > 0 {
		h, st := flac.Parse(data)
		if st == codec.Valid && data[0] != 0xFF && h.Length > 0 && h.Length <= len(data) {
			data = data[h.Length:] // The marker or a metadata block.
			continue
		}
		frame := data
		if st == codec.Valid && h.Length > 0 && h.Length <= len(data) {
			frame = data[:h.Length]
		}
		// A frame's end shows only where the next begins, so the last
		// frame of a chunk, which sources publish whole, is the rest.
		data = data[len(frame):]
		n, ok := flac.FrameSamples(frame)
		if !ok || p.track == nil {
			continue
		}
		emit(p.track, sample{data: frame, samples: uint32(n)}) //nolint:gosec // At most 65536.
	}
}

// update reads the track from the STREAMINFO block of setup, keeping
// the current one when the key is the same.
func (p *flacPacketizer) update(setup *stream.Setup) {
	if setup == nil {
		return
	}
	for _, part := range setup.Parts() {
		if !flac.IsStreamInfo(part) || len(part) < 4+streamInfoLen {
			continue
		}
		t := flacTrack(part[4:])
		if t != nil && (p.track == nil || p.track.key != t.key) {
			p.track = t
		}
		return
	}
}

// unsupported is always empty: native FLAC can always be packaged.
func (*flacPacketizer) unsupported() string { return "" }
