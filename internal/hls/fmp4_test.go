// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package hls

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/codec/flac/flactest"
	"github.com/xogium/skywave/internal/codec/ogg"
	"github.com/xogium/skywave/internal/codec/ogg/oggtest"
	"github.com/xogium/skywave/internal/hls/hlstest"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/stream"
)

// Ogg page flags.
const (
	pageContinued = 1
	pageBOS       = 2
	pageEOS       = 4
)

// findBox returns the body of the first box at path, a list of box
// types descending from the top level of b, or nil. A full box's body
// starts with its version and flags.
func findBox(t *testing.T, b []byte, path ...string) []byte {
	t.Helper()
	if len(path) == 0 {
		return b
	}
	for len(b) >= 8 {
		size := int(binary.BigEndian.Uint32(b))
		if size < 8 || size > len(b) {
			t.Fatalf("a box claims %d bytes, but %d remain", size, len(b))
		}
		if string(b[4:8]) == path[0] {
			body := b[8:size]
			if len(path) == 1 {
				return body
			}
			// Sample entries and stsd hold fields before their children.
			switch path[0] {
			case "stsd":
				body = body[8:]
			case "Opus", "fLaC":
				body = body[28:]
			}
			return findBox(t, body, path[1:]...)
		}
		b = b[size:]
	}
	return nil
}

// opusHead returns an Ogg Opus identification header with channels in
// mapping family 0 and preSkip.
func opusHead(channels byte, preSkip uint16) []byte {
	p := append([]byte("OpusHead"), 1, channels)
	p = binary.LittleEndian.AppendUint16(p, preSkip)
	p = binary.LittleEndian.AppendUint32(p, 48000)
	return append(p, 0, 0, 0)
}

// opusPacket is a 20 ms CELT packet of 60 bytes.
func opusPacket(fill byte) []byte {
	p := bytes.Repeat([]byte{fill}, 60)
	p[0] = 31 << 3
	return p
}

// oggOpus writes to s the start of an Opus link on serial: its two
// header pages, then packets 20 ms packets in pages of 50.
func oggOpus(s *Segmenter, serial uint32, channels byte, preSkip uint16, packets int) {
	s.Chunk(oggtest.Page(serial, 0, pageBOS, 0, false, opusHead(channels, preSkip)), false, stream.Media{}, nil, nil)
	s.Chunk(oggtest.Page(serial, 1, 0, 0, false, []byte("OpusTags\x00\x00\x00\x00\x00\x00\x00\x00")), false, stream.Media{}, nil, nil)
	opusPages(s, serial, 2, packets)
}

// opusPages writes packets 20 ms packets in pages of 50, numbered from
// seq.
func opusPages(s *Segmenter, serial, seq uint32, packets int) {
	opusPagesWith(s, serial, seq, packets, nil)
}

// opusPagesWith writes pages as opusPages does, with the metadata md.
func opusPagesWith(s *Segmenter, serial, seq uint32, packets int, md *meta.Block) {
	for packets > 0 {
		n := min(50, packets)
		pkts := make([][]byte, n)
		for i := range pkts {
			pkts[i] = opusPacket(byte(i))
		}
		s.Chunk(oggtest.Page(serial, seq, 0, 0, false, pkts...), true, stream.Media{}, nil, md)
		seq++
		packets -= n
	}
}

func TestOpusFMP4(t *testing.T) {
	s := NewSegmenter(fourSeconds, 100)
	s.Start("audio/ogg")
	oggOpus(s, 7, 2, 312, 450)
	// One packet split across two pages.
	big := bytes.Repeat([]byte{9}, 600)
	big[0] = 31 << 3
	s.Chunk(oggtest.Page(7, 11, 0, 0, true, big[:510]), true, stream.Media{}, nil, nil)
	s.Chunk(oggtest.Page(7, 12, pageContinued, 0, false, big[510:]), false, stream.Media{}, nil, nil)
	s.End()
	snap := s.Snapshot()
	if snap.Ext != "m4s" || snap.ContentType != "audio/mp4" || snap.Codecs != "Opus" {
		t.Errorf("snapshot %+v", snap)
	}
	if len(snap.Segments) != 3 {
		t.Fatalf("%d segments, want 3", len(snap.Segments))
	}
	init := snap.Segments[0].Init
	if init == nil || init.Seq != 100 || snap.Init(100) != init {
		t.Fatalf("initialization segment %+v", init)
	}
	dops := findBox(t, init.Data, "moov", "trak", "mdia", "minf", "stbl", "stsd", "Opus", "dOps")
	if want := []byte{0, 2, 0x01, 0x38, 0, 0, 0xBB, 0x80, 0, 0, 0}; !bytes.Equal(dops, want) {
		t.Errorf("dOps %x, want %x", dops, want)
	}
	// Version and flags, one entry: duration 0, media time 312, rate 1.
	if elst := findBox(t, init.Data, "moov", "trak", "edts", "elst"); len(elst) != 20 || binary.BigEndian.Uint32(elst[8:]) != 0 || binary.BigEndian.Uint32(elst[12:]) != 312 {
		t.Errorf("elst %x does not drop the pre-skip", elst)
	}
	if mdhd := findBox(t, init.Data, "moov", "trak", "mdia", "mdhd"); binary.BigEndian.Uint32(mdhd[12:]) != 48000 {
		t.Errorf("mdhd %x: timescale is not 48000", mdhd)
	}
	wantSamples := []int{200, 200, 51}
	var decode uint64
	for i, seg := range snap.Segments {
		if seg.Init != init || seg.Discontinuity {
			t.Errorf("segment %d: init %p, discontinuity %v", i, seg.Init, seg.Discontinuity)
		}
		tfdt := findBox(t, seg.Data, "moof", "traf", "tfdt")
		if got := binary.BigEndian.Uint64(tfdt[4:]); got != decode {
			t.Errorf("segment %d decodes at %d, want %d", i, got, decode)
		}
		trun := findBox(t, seg.Data, "moof", "traf", "trun")
		n := int(binary.BigEndian.Uint32(trun[4:]))
		if n != wantSamples[i] {
			t.Errorf("segment %d holds %d samples, want %d", i, n, wantSamples[i])
		}
		var total uint64
		var size int
		for j := range n {
			total += uint64(binary.BigEndian.Uint32(trun[12+8*j:]))
			size += int(binary.BigEndian.Uint32(trun[16+8*j:]))
		}
		decode += total
		moof := int(binary.BigEndian.Uint32(seg.Data))
		offset := int(binary.BigEndian.Uint32(trun[8:]))
		if offset != moof+8 || len(seg.Data) != moof+8+size || string(seg.Data[moof+4:moof+8]) != "mdat" {
			t.Errorf("segment %d: data offset %d, moof %d bytes, mdat of %d sample bytes, %d bytes in all", i, offset, moof, size, len(seg.Data))
		}
		if seg.Duration != time.Duration(total)*time.Second/48000 {
			t.Errorf("segment %d lasts %v for %d samples", i, seg.Duration, total)
		}
		if sgpd := findBox(t, seg.Data, "moof", "traf", "sgpd"); len(sgpd) != 18 || binary.BigEndian.Uint16(sgpd[16:]) != 0xFFFC { // -4.
			t.Errorf("segment %d: sgpd %x, want a roll distance of -4", i, sgpd)
		}
		if findBox(t, seg.Data, "moof", "traf", "sbgp") == nil {
			t.Errorf("segment %d has no sbgp", i)
		}
	}
	last := snap.Segments[2].Data
	if !bytes.HasSuffix(last, big) {
		t.Error("the packet split across two pages is not the last sample, whole")
	}
}

// TestOggChain checks that a new link of a chained Ogg stream with the
// same decoder configuration plays on with the same initialization
// segment, and that one with another configuration starts a new one
// after a discontinuity.
func TestOggChain(t *testing.T) {
	s := NewSegmenter(fourSeconds, 0)
	s.Start("audio/ogg")
	oggOpus(s, 1, 2, 312, 300)
	s.Chunk(oggtest.Page(1, 8, pageEOS, 0, false), false, stream.Media{}, nil, nil)
	oggOpus(s, 2, 2, 3840, 300) // Another pre-skip: the same configuration.
	s.Chunk(oggtest.Page(2, 8, pageEOS, 0, false), false, stream.Media{}, nil, nil)
	oggOpus(s, 3, 1, 312, 100) // Mono.
	s.End()
	segs := s.Snapshot().Segments
	if len(segs) != 4 {
		t.Fatalf("%d segments, want 4", len(segs))
	}
	for i, want := range []struct {
		init uint64
		disc bool
	}{{0, false}, {0, false}, {0, false}, {3, true}} {
		if segs[i].Init.Seq != want.init || segs[i].Discontinuity != want.disc {
			t.Errorf("segment %d: init %d, discontinuity %v, want %d, %v", i, segs[i].Init.Seq, segs[i].Discontinuity, want.init, want.disc)
		}
	}
	if segs[2].Duration != 4*time.Second || segs[3].Duration != 2*time.Second {
		t.Errorf("segments last %v and %v", segs[2].Duration, segs[3].Duration)
	}
	if dops := findBox(t, segs[3].Init.Data, "moov", "trak", "mdia", "minf", "stbl", "stsd", "Opus", "dOps"); dops[1] != 1 {
		t.Errorf("the new initialization segment's dOps %x is not mono", dops)
	}
}

// TestOggEnabledMidStream checks that an Ogg stream is segmented from the
// moment HLS is turned on, whether or not the link it is in began before,
// with the header pages its setup data holds.
func TestOggEnabledMidStream(t *testing.T) {
	off := fourSeconds
	off.Enabled = false
	setup := func(serial uint32, channels byte) *stream.Setup {
		return stream.NewSetup(
			oggtest.Page(serial, 0, pageBOS, 0, false, opusHead(channels, 312)),
			oggtest.Page(serial, 1, 0, 0, false, []byte("OpusTags\x00\x00\x00\x00\x00\x00\x00\x00")))
	}
	s := NewSegmenter(off, 100)
	s.Start("audio/ogg")
	// audio sends n seconds of a link in pages of a second.
	audio := func(su *stream.Setup, serial uint32, n int) {
		pkts := make([][]byte, 50)
		for i := range pkts {
			pkts[i] = opusPacket(byte(i))
		}
		for i := range n {
			s.Chunk(oggtest.Page(serial, uint32(i+2), 0, 0, false, pkts...), true, stream.Media{}, su, nil)
		}
	}
	channels := func() byte {
		snap := s.Snapshot()
		if len(snap.Segments) == 0 {
			t.Fatal("no segment was cut after HLS was turned on")
		}
		init := snap.Segments[len(snap.Segments)-1].Init.Data
		i := bytes.Index(init, []byte("dOps"))
		return init[i+5]
	}
	first := setup(7, 2)
	audio(first, 7, 10)
	s.SetSettings(fourSeconds)
	audio(first, 7, 10)
	if got := channels(); got != 2 {
		t.Errorf("the first link has %d channels, want 2", got)
	}
	// Another link begins, with the same serial number, while HLS is off.
	s.SetSettings(off)
	second := setup(7, 1)
	audio(second, 7, 10)
	s.SetSettings(fourSeconds)
	audio(second, 7, 10)
	if got := channels(); got != 1 {
		t.Errorf("the second link has %d channels, want 1", got)
	}
}

// TestFMP4Boundary checks that where another encoder continues an Ogg
// Opus stream with the same decoder configuration, the next segment
// follows a discontinuity with the same initialization segment, and
// decode times go on from the last segment's end.
func TestFMP4Boundary(t *testing.T) {
	s := NewSegmenter(fourSeconds, 0)
	s.Start("audio/ogg")
	oggOpus(s, 1, 2, 312, 250)
	s.Boundary()
	oggOpus(s, 2, 2, 312, 100)
	s.End()
	segs := s.Snapshot().Segments
	if len(segs) != 3 {
		t.Fatalf("%d segments, want 3", len(segs))
	}
	if segs[1].Discontinuity || !segs[2].Discontinuity || segs[2].Init != segs[0].Init {
		t.Errorf("after the boundary: discontinuity %v, init %d, want true, 0", segs[2].Discontinuity, segs[2].Init.Seq)
	}
	if got := hlstest.DecodeTime(t, segs[2].Data); got != 250*960 {
		t.Errorf("the segment after the boundary decodes at %d, want %d", got, 250*960)
	}
}

// flacFrames returns n frames of 4096 samples.
func flacFrames(n int) [][]byte {
	out := make([][]byte, n)
	for i := range out {
		out[i] = flactest.Frame(byte(i), 100, byte(i))
	}
	return out
}

// checkFLAC checks the segments of 120 frames of 4096 samples at 44.1
// kHz: 43, 43 and 34 frames.
func checkFLAC(t *testing.T, snap *Snapshot) {
	t.Helper()
	if snap.Codecs != "fLaC" || len(snap.Segments) != 3 {
		t.Fatalf("snapshot %+v", snap)
	}
	init := snap.Segments[0].Init.Data
	dfla := findBox(t, init, "moov", "trak", "mdia", "minf", "stbl", "stsd", "fLaC", "dfLa")
	if want := append([]byte{0, 0, 0, 0}, flactest.StreamInfo(true)...); !bytes.Equal(dfla, want) {
		t.Errorf("dfLa %x, want %x", dfla, want)
	}
	if findBox(t, init, "moov", "trak", "edts") != nil {
		t.Error("a FLAC track has an edit list")
	}
	for i, want := range []int{43, 43, 34} {
		trun := findBox(t, snap.Segments[i].Data, "moof", "traf", "trun")
		if n := int(binary.BigEndian.Uint32(trun[4:])); n != want || binary.BigEndian.Uint32(trun[12:]) != 4096 {
			t.Errorf("segment %d: %d samples, the first lasting %d, want %d of 4096", i, n, binary.BigEndian.Uint32(trun[12:]), want)
		}
		if findBox(t, snap.Segments[i].Data, "moof", "traf", "sbgp") != nil {
			t.Errorf("segment %d: a FLAC fragment has a roll group", i)
		}
	}
}

func TestNativeFLAC(t *testing.T) {
	s := NewSegmenter(fourSeconds, 0)
	s.Start("audio/flac")
	setup := stream.NewSetup([]byte("fLaC"), flactest.StreamInfo(true))
	frames := flacFrames(120)
	// Two frames in one chunk, then one per chunk.
	s.Chunk(append(append([]byte(nil), frames[0]...), frames[1]...), true, stream.Media{}, setup, nil)
	for _, f := range frames[2:] {
		s.Chunk(f, true, stream.Media{}, setup, nil)
	}
	s.End()
	checkFLAC(t, s.Snapshot())
}

// TestFLACFramesLongerThanSegments checks that a FLAC stream whose
// STREAMINFO declares a rate so low that a frame lasts longer than the
// longest segment is not packaged, rather than making the target
// duration, and every wait derived from it, that long.
func TestFLACFramesLongerThanSegments(t *testing.T) {
	s := NewSegmenter(fourSeconds, 0)
	s.Start("audio/flac")
	info := flactest.StreamInfo(true)
	// 1 Hz: the 20 bits of the rate start the body, after the block
	// header, at byte 10.
	info[4+10], info[4+11] = 0, 0
	info[4+12] = 1<<4 | info[4+12]&0x0F
	setup := stream.NewSetup([]byte("fLaC"), info)
	for _, f := range flacFrames(6) {
		s.Chunk(f, true, stream.Media{}, setup, nil)
	}
	s.End()
	snap := s.Snapshot()
	if len(snap.Segments) != 0 || snap.Target > 4 {
		t.Errorf("frames of 4096 s made %d segments and a target duration of %d s", len(snap.Segments), snap.Target)
	}
}

func TestOggFLAC(t *testing.T) {
	s := NewSegmenter(fourSeconds, 0)
	s.Start("audio/ogg")
	ident := append([]byte("\x7fFLAC\x01\x00\x00\x01fLaC"), flactest.StreamInfo(false)...)
	s.Chunk(oggtest.Page(5, 0, pageBOS, 0, false, ident), false, stream.Media{}, nil, nil)
	s.Chunk(oggtest.Page(5, 1, 0, 0, false, flactest.Block(4, true, []byte("comments"))), false, stream.Media{}, nil, nil)
	for i, f := range flacFrames(120) {
		s.Chunk(oggtest.Page(5, uint32(2+i), 0, 0, false, f), true, stream.Media{}, nil, nil)
	}
	s.End()
	checkFLAC(t, s.Snapshot())
}

func TestEntryRate(t *testing.T) {
	for rate, want := range map[int]uint32{44100: 44100, 65535: 65535, 96000: 48000, 192000: 48000, 176400: 44100, 100001: 65535} {
		if got := entryRate(rate); got != want<<16 {
			t.Errorf("entryRate(%d) = %d.%d, want %d", rate, got>>16, got&0xFFFF, want)
		}
	}
}

func FuzzOggPacketizer(f *testing.F) {
	page := oggtest.Page(1, 0, pageBOS, 0, false, opusHead(2, 312))
	f.Add(append(page, oggtest.Page(1, 1, 0, 0, false, []byte("OpusTags"), opusPacket(1))...))
	f.Add(append([]byte("\x7fFLAC\x01\x00\x00\x01fLaC"), flactest.StreamInfo(false)...))
	f.Fuzz(func(_ *testing.T, data []byte) {
		s := NewSegmenter(Settings{Enabled: true, Segment: time.Second, Window: 3}, 0)
		s.Start("audio/ogg")
		s.Chunk(data, true, stream.Media{}, nil, nil)
		s.Chunk(oggtest.Page(1, 9, 0, 0, false, opusPacket(2)), true, stream.Media{}, nil, nil)
		s.End()
	})
}

func FuzzFLACPacketizer(f *testing.F) {
	f.Add(flactest.Frame(0, 10, 0), flactest.StreamInfo(true))
	f.Fuzz(func(_ *testing.T, data, info []byte) {
		s := NewSegmenter(Settings{Enabled: true, Segment: time.Second, Window: 3}, 0)
		s.Start("audio/flac")
		s.Chunk(data, true, stream.Media{}, stream.NewSetup(info), nil)
		s.End()
	})
}

// TestOggPacketizerBoundsPacket checks that pages that continue one
// packet forever do not make the packetizer hold more than
// ogg.MaxPacket, and that the packet after it is read again.
func TestOggPacketizerBoundsPacket(t *testing.T) {
	var p oggPacketizer
	samples := 0
	emit := func(*track, sample) { samples++ }
	p.chunk(oggtest.Page(1, 0, pageBOS, 0, false, opusHead(2, 312)), nil, emit)
	p.chunk(oggtest.Page(1, 1, 0, 0, false, []byte("OpusTags\x00\x00\x00\x00\x00\x00\x00\x00")), nil, emit)
	piece := bytes.Repeat([]byte{31 << 3}, 255*200)
	seq := uint32(2)
	for i := range 4 * ogg.MaxPacket / len(piece) {
		flags := byte(oggtest.Continued)
		if i == 0 {
			flags = 0
		}
		p.chunk(oggtest.Page(1, seq, flags, -1, true, piece), nil, emit)
		seq++
		if len(p.partial) > ogg.MaxPacket {
			t.Fatalf("the packetizer holds %d bytes of one packet", len(p.partial))
		}
	}
	p.chunk(oggtest.Page(1, seq, oggtest.Continued, 960, false, []byte{1}, opusPacket(1)), nil, emit)
	if samples != 1 {
		t.Errorf("the packet after the one that was too large gave %d samples, want 1", samples)
	}
}
