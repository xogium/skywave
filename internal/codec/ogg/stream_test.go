// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package ogg

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"slices"
	"testing"

	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/flac/flactest"
	"github.com/xogium/skywave/internal/codec/ogg/oggtest"
)

var (
	opusHead = []byte("OpusHead\x01\x02\x38\x01\x80\xbb\x00\x00\x00\x00\x00")
	opusTags = []byte("OpusTags\x00\x00\x00\x00\x00\x00\x00\x00")
)

// flacHead returns an Ogg FLAC mapping header announcing n more header
// packets.
func flacHead(n uint16) []byte {
	b := []byte("\x7fFLAC\x01\x00")
	b = binary.BigEndian.AppendUint16(b, n)
	return append(b, "fLaC"...)
}

// track feeds pages to a new Tracker and returns their roles, stopping
// at the first error.
func track(t *testing.T, pages ...[]byte) ([]codec.Role, error) {
	t.Helper()
	tr := NewTracker()
	var roles []codec.Role
	for _, p := range pages {
		r, err := tr.Next(p)
		if err != nil {
			return roles, err
		}
		roles = append(roles, r)
	}
	return roles, nil
}

func checkRoles(t *testing.T, got []codec.Role, err error, want ...codec.Role) {
	t.Helper()
	if err != nil {
		t.Fatalf("Next: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("roles = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("roles = %v, want %v", got, want)
		}
	}
}

const (
	join  = codec.Join
	cont  = codec.Continue
	setup = codec.Setup
)

func TestTrackerOpus(t *testing.T) {
	audio := bytes.Repeat([]byte{0xFC}, 510)
	got, err := track(t,
		oggtest.Page(1, 0, oggtest.BOS, 0, false, opusHead),
		oggtest.Page(1, 1, 0, 0, false, opusTags),
		oggtest.Page(1, 2, 0, 960, false, []byte{0xFC, 1}, []byte{0xFC, 2}),
		oggtest.Page(1, 3, 0, -1, true, audio), // A packet continued on the next page.
		oggtest.Page(1, 4, oggtest.Continued, 1920, false, []byte{3}),
		oggtest.Page(1, 5, oggtest.EOS, 2880, false, []byte{0xFC, 4}),
	)
	checkRoles(t, got, err, setup, setup, join, join, cont, join)
}

func TestTrackerHeaderAcrossPages(t *testing.T) {
	// A comment header of 600 bytes spans two pages; the first audio
	// packet shares the second page with its end.
	tags := append(bytes.Clone(opusTags), bytes.Repeat([]byte{'c'}, 600-len(opusTags))...)
	got, err := track(t,
		oggtest.Page(1, 0, oggtest.BOS, 0, false, opusHead),
		oggtest.Page(1, 1, 0, -1, true, tags[:510]),
		oggtest.Page(1, 2, oggtest.Continued, 960, false, tags[510:], []byte{0xFC}),
		oggtest.Page(1, 3, 0, 1920, false, []byte{0xFC}),
	)
	checkRoles(t, got, err, setup, setup, setup, join)
}

func TestTrackerFLAC(t *testing.T) {
	got, err := track(t,
		oggtest.Page(5, 0, oggtest.BOS, 0, false, flacHead(2)),
		oggtest.Page(5, 1, 0, 0, false, []byte{0x84, 0, 0, 0}, []byte{0x01, 0, 0, 0}),
		oggtest.Page(5, 2, 0, 4096, false, []byte{0xFF, 0xF8}),
	)
	checkRoles(t, got, err, setup, setup, join)

	if _, err := track(t, oggtest.Page(5, 0, oggtest.BOS, 0, false, flacHead(0))); !errors.Is(err, ErrUnknownCodec) {
		t.Errorf("a FLAC mapping with an unknown number of headers gave %v, want ErrUnknownCodec", err)
	}
}

func TestTrackerVorbisAndSpeex(t *testing.T) {
	got, err := track(t,
		oggtest.Page(1, 0, oggtest.BOS, 0, false, []byte("\x01vorbis....")),
		oggtest.Page(1, 1, 0, 0, false, []byte("\x03vorbis"), []byte("\x05vorbis")),
		oggtest.Page(1, 2, 0, 1024, false, []byte{0}),
	)
	checkRoles(t, got, err, setup, setup, join)

	speex := make([]byte, 80)
	copy(speex, "Speex   ")
	binary.LittleEndian.PutUint32(speex[68:], 1) // One extra header.
	got, err = track(t,
		oggtest.Page(1, 0, oggtest.BOS, 0, false, speex),
		oggtest.Page(1, 1, 0, 0, false, []byte("comment"), []byte("extra")),
		oggtest.Page(1, 2, 0, 160, false, []byte{0}),
	)
	checkRoles(t, got, err, setup, setup, join)
}

func TestTrackerSkeleton(t *testing.T) {
	// A Skeleton stream beside Opus: its packets are headers until its
	// last page, and no page is a join point before then.
	got, err := track(t,
		oggtest.Page(9, 0, oggtest.BOS, 0, false, []byte("fishead\x00")),
		oggtest.Page(1, 0, oggtest.BOS, 0, false, opusHead),
		oggtest.Page(9, 1, 0, 0, false, []byte("fisbone\x00")),
		oggtest.Page(1, 1, 0, 0, false, opusTags),
		oggtest.Page(1, 2, 0, 960, false, []byte{0xFC}),
		oggtest.Page(9, 2, oggtest.EOS, 0, false),
		oggtest.Page(1, 3, 0, 1920, false, []byte{0xFC}),
	)
	checkRoles(t, got, err, setup, setup, setup, setup, cont, setup, join)
}

func TestTrackerChain(t *testing.T) {
	link := func(serial uint32, eos bool) [][]byte {
		var last byte
		if eos {
			last = oggtest.EOS
		}
		return [][]byte{
			oggtest.Page(serial, 0, oggtest.BOS, 0, false, opusHead),
			oggtest.Page(serial, 1, 0, 0, false, opusTags),
			oggtest.Page(serial, 2, last, 960, false, []byte{0xFC}),
		}
	}
	// One link ends with its last page, the next starts; a third starts
	// after data without the second ending, as when an encoder restarts.
	pages := append(link(1, true), link(2, false)...)
	pages = append(pages, link(3, false)...)
	got, err := track(t, pages...)
	checkRoles(t, got, err, setup, setup, join, setup, setup, join, setup, setup, join)
}

func TestTrackerEnd(t *testing.T) {
	tr := NewTracker()
	pages := [][]byte{
		oggtest.Page(1, 0, oggtest.BOS, 0, false, opusHead),
		oggtest.Page(2, 0, oggtest.BOS, 0, false, flacHead(1)),
		oggtest.Page(1, 1, 0, 0, false, opusTags),
		oggtest.Page(1, 2, 0, 960, false, []byte{0xFC}),
		// No granule position, and a packet left unfinished.
		oggtest.Page(1, 3, 0, -1, true, bytes.Repeat([]byte{1}, 255)),
		// The other logical stream has ended.
		oggtest.Page(2, 1, oggtest.EOS, 0, false, []byte{0x84, 0, 0, 0}),
	}
	for _, p := range pages {
		if _, err := tr.Next(p); err != nil {
			t.Fatal(err)
		}
	}
	end := tr.End()
	p, st := Parse(end)
	if st != codec.Valid || p.Length != len(end) {
		t.Fatalf("End returned %d bytes that are not one whole page: %v", len(end), st)
	}
	if !p.EOS() || p.BOS() || !p.Continued() || p.Serial != 1 || p.Sequence != 4 || p.Granule != 960 {
		t.Errorf("End's page has serial %d, sequence %d, granule %d, eos %t, bos %t, continued %t; want 1, 4, 960, true, false, true",
			p.Serial, p.Sequence, p.Granule, p.EOS(), p.BOS(), p.Continued())
	}
	for range p.Fragments(end) {
		t.Error("End's page carries a packet")
	}
	if again := tr.End(); again != nil {
		t.Errorf("a second End returned %d bytes, want none", len(again))
	}
	// The next link follows as in any chained stream.
	if role, err := tr.Next(oggtest.Page(3, 0, oggtest.BOS, 0, false, opusHead)); err != nil || role != codec.Setup {
		t.Errorf("a new link after End gave %v, %v; want Setup", role, err)
	}

	// Streams in order of serial number; nothing for one that ended.
	tr = NewTracker()
	for _, p := range [][]byte{
		oggtest.Page(9, 0, oggtest.BOS, 0, false, opusHead),
		oggtest.Page(4, 0, oggtest.BOS, 0, false, opusHead),
	} {
		if _, err := tr.Next(p); err != nil {
			t.Fatal(err)
		}
	}
	var serials []uint32
	for end := tr.End(); len(end) > 0; {
		p, st := Parse(end)
		if st != codec.Valid {
			t.Fatalf("End returned a page that does not parse: %v", st)
		}
		serials = append(serials, p.Serial)
		end = end[p.Length:]
	}
	if !slices.Equal(serials, []uint32{4, 9}) {
		t.Errorf("End's pages are for serials %v, want [4 9]", serials)
	}
	if end := NewTracker().End(); end != nil {
		t.Errorf("End before any page returned %d bytes, want none", len(end))
	}
}

const opusKey = "codec=opus channels=2 mapping_family=0"

func TestEndAfter(t *testing.T) {
	data := slices.Concat(
		oggtest.Page(1, 5, 0, 4800, false, []byte{0xFC}),
		oggtest.Page(1, 6, 0, -1, true, bytes.Repeat([]byte{1}, 255)),
	)
	end := EndAfter(data, opusKey)
	p, st := Parse(end)
	if st != codec.Valid || p.Length != len(end) {
		t.Fatalf("EndAfter returned %d bytes that are not one whole page: %v", len(end), st)
	}
	if !p.EOS() || !p.Continued() || p.Serial != 1 || p.Sequence != 7 || p.Granule != 4800 {
		t.Errorf("EndAfter's page has serial %d, sequence %d, granule %d, eos %t, continued %t; want 1, 7, 4800, true, true",
			p.Serial, p.Sequence, p.Granule, p.EOS(), p.Continued())
	}
	if end := EndAfter(oggtest.Page(2, 3, oggtest.EOS, 9600, false, []byte{0xFC}), opusKey); end != nil {
		t.Errorf("EndAfter a page that ends its stream returned %d bytes, want none", len(end))
	}
	if end := EndAfter([]byte("not a page"), opusKey); end != nil {
		t.Errorf("EndAfter data with no page returned %d bytes, want none", len(end))
	}
	// Only the last page's stream is ended, with its own state.
	end = EndAfter(slices.Concat(oggtest.Page(1, 9, 0, 100, false, []byte{1}), oggtest.Page(4, 2, 0, 50, false, []byte{2})), opusKey)
	if p, _ := Parse(end); p.Serial != 4 || p.Sequence != 3 || p.Granule != 50 || p.Continued() {
		t.Errorf("EndAfter two streams' pages ended serial %d at sequence %d, granule %d, continued %t; want 4, 3, 50, false",
			p.Serial, p.Sequence, p.Granule, p.Continued())
	}
	// An Opus stream ends with a packet, and others without one.
	for key, want := range map[string]int{
		opusKey: 1, "codec=opus channels=6 mapping_family=1 streams=4 coupled_streams=2 channel_mapping=000401020305": 0,
		"codec=flac sample_rate=44100 channels=2 bits_per_sample=16": 0, "": 0,
	} {
		end := EndAfter(oggtest.Page(1, 9, 0, 100, false, []byte{1}), key)
		p, st := Parse(end)
		packets := 0
		for f := range p.Fragments(end) {
			if packets++; !bytes.Equal(f.Data, []byte{0xFC}) || !f.Starts || !f.Ends {
				t.Errorf("with the key %q, the last page holds %+v", key, f)
			}
		}
		if st != codec.Valid || packets != want || p.Granule != 100 {
			t.Errorf("with the key %q, the last page has %d packets and the granule position %d, %v; want %d and 100", key, packets, p.Granule, st, want)
		}
	}
}

// TestSetEOS checks that a page marked as the last stays whole.
func TestSetEOS(t *testing.T) {
	page := oggtest.Page(1, 9, 0, 100, false, []byte{1, 2})
	SetEOS(page)
	if want := oggtest.Page(1, 9, oggtest.EOS, 100, false, []byte{1, 2}); !bytes.Equal(page, want) {
		t.Errorf("SetEOS gave %x, want %x", page, want)
	}
}

func FuzzEndAfter(f *testing.F) {
	f.Add(oggtest.Page(1, 5, 0, 4800, true, bytes.Repeat([]byte{1}, 255)))
	f.Add([]byte("OggS\x00\x00"))
	f.Add(slices.Concat(oggtest.Page(1, 5, 0, 4800, false, []byte{0xFC}), oggtest.Page(1, 6, oggtest.EOS, 5760, false, []byte{0xFC})))
	f.Fuzz(func(t *testing.T, b []byte) {
		b = bytes.Clone(b)
		oggtest.Repair(b)
		end := EndAfter(b, opusKey)
		if end == nil {
			return
		}
		p, st := Parse(end)
		if st != codec.Valid || p.Length != len(end) || !p.EOS() {
			t.Fatalf("EndAfter returned %d bytes that are not one whole end-of-stream page: %v", len(end), st)
		}
	})
}

func TestTrackerErrors(t *testing.T) {
	if _, err := track(t, oggtest.Page(1, 0, oggtest.BOS, 0, false, []byte("Theora?"))); !errors.Is(err, ErrUnknownCodec) {
		t.Errorf("an unknown codec gave %v, want ErrUnknownCodec", err)
	}
	if _, err := track(t, oggtest.Page(1, 7, 0, 960, false, []byte{0xFC})); !errors.Is(err, ErrNoStart) {
		t.Errorf("a stream without its first page gave %v, want ErrNoStart", err)
	}
	// A comment header over five full pages of 63750 bytes each.
	pages := [][]byte{oggtest.Page(1, 0, oggtest.BOS, 0, false, opusHead)}
	for i := range 5 {
		flags := byte(0)
		if i > 0 {
			flags = oggtest.Continued
		}
		pages = append(pages, oggtest.Page(1, uint32(i+1), flags, -1, true, bytes.Repeat([]byte{'t'}, 255*250)))
	}
	if _, err := track(t, pages...); !errors.Is(err, ErrSetupTooLarge) {
		t.Errorf("header pages over the limit gave %v, want ErrSetupTooLarge", err)
	}
	// One first page more than a link may start.
	pages = nil
	for i := range MaxStreams + 1 {
		pages = append(pages, oggtest.Page(uint32(i), 0, oggtest.BOS, 0, false, opusHead))
	}
	if _, err := track(t, pages[:MaxStreams]...); err != nil {
		t.Errorf("%d logical streams gave %v", MaxStreams, err)
	}
	if _, err := track(t, pages...); !errors.Is(err, ErrTooManyStreams) {
		t.Errorf("%d logical streams gave %v, want ErrTooManyStreams", MaxStreams+1, err)
	}
	if _, err := NewTracker().Next([]byte("not a page")); err == nil {
		t.Error("a unit that is not a page gave no error")
	}
}

func FuzzTracker(f *testing.F) {
	var seed []byte
	for _, p := range [][]byte{
		oggtest.Page(1, 0, oggtest.BOS, 0, false, opusHead),
		oggtest.Page(1, 1, 0, 0, false, opusTags),
		oggtest.Page(1, 2, oggtest.EOS, 960, false, []byte{0xFC}),
		oggtest.Page(2, 0, oggtest.BOS, 0, false, flacHead(1)),
	} {
		seed = append(seed, p...)
	}
	f.Add(seed)
	f.Add(slices.Concat(
		oggtest.Page(1, 0, oggtest.BOS, 0, false, append(flacHead(1), flactest.StreamInfo(false)...)),
		oggtest.Page(1, 1, 0, 0, false, []byte{0x84, 0, 0, 0}),
		oggtest.Page(1, 2, 0, 1<<40, false, flactest.Frame(0, 40, 1)),
		oggtest.Page(1, 3, 0, math.MinInt64, false, flactest.Frame(1, 40, 1)),
	))
	f.Fuzz(func(t *testing.T, stream []byte) {
		stream = bytes.Clone(stream)
		oggtest.Repair(stream)
		pages := int64(0)
		tr := NewTracker()
		// Whatever the tracker has seen, End gives whole last pages.
		defer func() {
			end := tr.End()
			for len(end) > 0 {
				p, st := Parse(end)
				if st != codec.Valid || !p.EOS() {
					t.Fatalf("End returned data that is not a last page: %v", st)
				}
				end = end[p.Length:]
			}
		}()
		s := codec.NewSplitter(ParseFunc)
		for len(stream) > 0 {
			skip, n := s.Split(stream)
			if skip == 0 && n == 0 {
				return
			}
			run := stream[skip : skip+n]
			for len(run) > 0 {
				h, _ := ParseFunc(run)
				role, err := tr.Next(run[:h.Length])
				if err != nil {
					return
				}
				if role != codec.Join && role != codec.Continue && role != codec.Setup {
					t.Fatalf("Next returned the unknown role %d", role)
				}
				// A page ends at most 255 packets, of at most 65536
				// samples each, and may end one that began before it.
				pages++
				if samples, _ := tr.TakeMedia(); samples < 0 || samples > pages*255*65536 {
					t.Fatalf("after %d pages, one gave %d samples", pages, samples)
				}
				run = run[h.Length:]
			}
			stream = stream[skip+n:]
		}
	})
}

// keyOf feeds pages to a new Tracker and returns its key.
func keyOf(t *testing.T, pages ...[]byte) string {
	t.Helper()
	tr := NewTracker()
	for _, p := range pages {
		if _, err := tr.Next(p); err != nil {
			t.Fatalf("Next: %v", err)
		}
	}
	return tr.Key()
}

func TestTrackerKey(t *testing.T) {
	// Opus with mapping family 1: 3 channels in 2 streams, 1 coupled.
	surround := []byte("OpusHead\x01\x03\x38\x01\x80\xbb\x00\x00\x00\x00\x01\x02\x01\x00\x02\x01")
	flac := append(flacHead(1), flactest.StreamInfo(false)...)
	vorbis := append([]byte("\x01vorbis\x00\x00\x00\x00\x01"), binary.LittleEndian.AppendUint32(nil, 22050)...)
	speex := make([]byte, 80)
	copy(speex, "Speex   ")
	binary.LittleEndian.PutUint32(speex[36:], 16000)
	binary.LittleEndian.PutUint32(speex[48:], 1)
	tests := []struct {
		name  string
		pages [][]byte
		want  string
	}{
		{"Opus", [][]byte{oggtest.Page(1, 0, oggtest.BOS, 0, false, opusHead)},
			"codec=opus channels=2 mapping_family=0"},
		{"Opus with a channel mapping", [][]byte{oggtest.Page(1, 0, oggtest.BOS, 0, false, surround)},
			"codec=opus channels=3 mapping_family=1 streams=2 coupled_streams=1 channel_mapping=000201"},
		{"Ogg FLAC", [][]byte{oggtest.Page(1, 0, oggtest.BOS, 0, false, flac)},
			"codec=flac sample_rate=44100 channels=2 bits_per_sample=16"},
		{"Vorbis", [][]byte{oggtest.Page(1, 0, oggtest.BOS, 0, false, vorbis)},
			"codec=vorbis channels=1 sample_rate=22050"},
		{"Speex", [][]byte{oggtest.Page(1, 0, oggtest.BOS, 0, false, speex)},
			"codec=speex sample_rate=16000 channels=1"},
		{"two logical streams", [][]byte{
			oggtest.Page(9, 0, oggtest.BOS, 0, false, []byte("fishead\x00")),
			oggtest.Page(1, 0, oggtest.BOS, 0, false, opusHead),
		}, "s1.codec=skeleton s2.codec=opus s2.channels=2 s2.mapping_family=0"},
	}
	for _, tt := range tests {
		if got := keyOf(t, tt.pages...); got != tt.want {
			t.Errorf("%s: key %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestTrackerKeyIgnoresPreSkip(t *testing.T) {
	// The pre-skip at offset 10 differs; each link sets it anew.
	other := slices.Clone(opusHead)
	other[10] = 0
	a := keyOf(t, oggtest.Page(1, 0, oggtest.BOS, 0, false, opusHead))
	b := keyOf(t, oggtest.Page(1, 0, oggtest.BOS, 0, false, other))
	if a != b {
		t.Errorf("Opus streams that differ only in pre-skip have keys %q and %q", a, b)
	}
}

func TestTrackerKeyFollowsTheLink(t *testing.T) {
	mono := slices.Clone(opusHead)
	mono[9] = 1
	key := keyOf(t,
		oggtest.Page(1, 0, oggtest.BOS, 0, false, opusHead),
		oggtest.Page(1, 1, 0, 0, false, opusTags),
		oggtest.Page(1, 2, oggtest.EOS, 960, false, []byte{0xFC}),
		oggtest.Page(2, 0, oggtest.BOS, 0, false, mono),
	)
	if want := "codec=opus channels=1 mapping_family=0"; key != want {
		t.Errorf("after a second link the key is %q, want %q", key, want)
	}
}

func TestTrackerMedia(t *testing.T) {
	tr := NewTracker()
	next := func(pages ...[]byte) {
		t.Helper()
		for _, p := range pages {
			if _, err := tr.Next(p); err != nil {
				t.Fatalf("Next: %v", err)
			}
		}
	}
	// Opus beside a Skeleton stream: the Opus stream's granule positions
	// count, at 48000 Hz.
	next(
		oggtest.Page(9, 0, oggtest.BOS, 0, false, []byte("fishead\x00")),
		oggtest.Page(1, 0, oggtest.BOS, 0, false, opusHead),
		oggtest.Page(9, 1, oggtest.EOS, 0, false),
		oggtest.Page(1, 1, 0, 0, false, opusTags),
	)
	if samples, rate := tr.TakeMedia(); samples != 0 || rate != 0 {
		t.Errorf("header pages gave %d samples at %d Hz, want none", samples, rate)
	}
	next(
		oggtest.Page(1, 2, 0, 960, false, []byte{0xFC}),
		oggtest.Page(1, 3, 0, -1, false), // No packet ends: no granule.
		oggtest.Page(1, 4, 0, 2880, false, []byte{0xFC}, []byte{0xFC}),
	)
	if samples, rate := tr.TakeMedia(); samples != 2880 || rate != 48000 {
		t.Errorf("three pages gave %d samples at %d Hz, want 2880 at 48000", samples, rate)
	}
	// A new link of Ogg FLAC counts from its own start, at its rate.
	next(
		oggtest.Page(2, 0, oggtest.BOS, 0, false, append(flacHead(1), flactest.StreamInfo(false)...)),
		oggtest.Page(2, 1, 0, 0, false, []byte{0x84, 0, 0, 0}),
		oggtest.Page(2, 2, 0, 4096, false, []byte{0xFF, 0xF8}),
	)
	if samples, rate := tr.TakeMedia(); samples != 4096 || rate != 44100 {
		t.Errorf("the FLAC link gave %d samples at %d Hz, want 4096 at 44100", samples, rate)
	}
}

// TestTrackerMediaJoined checks that a link joined partway, whose first
// granule position is the whole time its stream has run, gives only the
// audio that its pages hold, that a granule position that jumps does
// not give more either, and that one that goes back gives at least what
// the packets hold.
func TestTrackerMediaJoined(t *testing.T) {
	const hours = 3 * 3600
	flac := [][]byte{flactest.Frame(0, 40, 1), flactest.Frame(1, 40, 1)}
	vorbisHead := append([]byte("\x01vorbis\x00\x00\x00\x00\x02\x44\xAC\x00\x00"), make([]byte, 14)...)
	vorbisSetup := [][]byte{[]byte("\x03vorbis"), []byte("\x05vorbis")}
	opus := [][]byte{{0xF8, 1}, {0xF8, 2}}
	for _, tt := range []struct {
		name         string
		head         []byte
		setup, audio [][]byte
		// start is the granule position before the first page, and page
		// what each page adds to it.
		start, page int64
		// first is the audio the first page gives, and least what the
		// packets of a page hold at least.
		first, least int64
	}{
		{"Opus from the start", opusHead, [][]byte{opusTags}, opus, 0, 1920, 1920, 1920},
		{"Opus joined", opusHead, [][]byte{opusTags}, opus, hours * 48000, 1920, 1920, 1920},
		{"FLAC joined", append(flacHead(1), flactest.StreamInfo(false)...), [][]byte{{0x84, 0, 0, 0}}, flac, hours * 44100, 8192, 8192, 8192},
		// Skywave cannot tell how much a Vorbis packet holds, so the
		// first page counts in full only when it can be a stream's
		// first, and otherwise as packets of the shortest kind.
		{"Vorbis from the start", vorbisHead, vorbisSetup, opus, 0, 2048, 2048, 2 * minPacketSamples},
		{"Vorbis joined", vorbisHead, vorbisSetup, opus, hours * 44100, 2048, 2 * minPacketSamples, 2 * minPacketSamples},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tr := NewTracker()
			media := func(page []byte) int64 {
				t.Helper()
				if _, err := tr.Next(page); err != nil {
					t.Fatal(err)
				}
				samples, _ := tr.TakeMedia()
				return samples
			}
			media(oggtest.Page(1, 0, oggtest.BOS, 0, false, tt.head))
			media(oggtest.Page(1, 1, 0, 0, false, tt.setup...))
			if got := media(oggtest.Page(1, 900, 0, tt.start+tt.page, false, tt.audio...)); got != tt.first {
				t.Errorf("the first page gave %d samples, want %d", got, tt.first)
			}
			if got := media(oggtest.Page(1, 901, 0, tt.start+2*tt.page, false, tt.audio...)); got != tt.page {
				t.Errorf("the second page gave %d samples, want %d", got, tt.page)
			}
			if got := media(oggtest.Page(1, 902, 0, tt.start+hours*48000, false, tt.audio...)); got > tt.page {
				t.Errorf("a page whose granule position jumped gave %d samples, want no more than %d", got, tt.page)
			}
			if got := media(oggtest.Page(1, 903, 0, math.MinInt64, false, tt.audio...)); got != tt.least {
				t.Errorf("a page whose granule position went back gave %d samples, want %d", got, tt.least)
			}
			if got := media(oggtest.Page(1, 904, 0, math.MaxInt64, false, tt.audio...)); got < 0 || got > tt.page {
				t.Errorf("a page whose granule position went from one end to the other gave %d samples", got)
			}
		})
	}
}

// TestTrackerMediaSplitPacket checks that a packet that continues on the
// next page counts once, where it ends.
func TestTrackerMediaSplitPacket(t *testing.T) {
	tr := NewTracker()
	long := append([]byte{0xF8}, make([]byte, 254)...)
	for _, p := range [][]byte{
		oggtest.Page(1, 0, oggtest.BOS, 0, false, opusHead),
		oggtest.Page(1, 1, 0, 0, false, opusTags),
		oggtest.Page(1, 2, 0, 480960, true, []byte{0xF8, 1}, long),
		oggtest.Page(1, 3, oggtest.Continued, 481920, false, []byte{1, 2, 3}),
	} {
		if _, err := tr.Next(p); err != nil {
			t.Fatal(err)
		}
	}
	if samples, _ := tr.TakeMedia(); samples != 1920 {
		t.Errorf("two packets of 960 samples, one over two pages, gave %d samples", samples)
	}
}

// TestTrackerRateBeyondInt32 checks that a Vorbis stream whose header
// gives a sample rate above math.MaxInt32 keeps that rate in its key but
// gets no media time, the same on 32-bit and 64-bit systems.
func TestTrackerRateBeyondInt32(t *testing.T) {
	head := append([]byte("\x01vorbis\x00\x00\x00\x00\x01"), binary.LittleEndian.AppendUint32(nil, 1<<31)...)
	tr := NewTracker()
	for _, p := range [][]byte{
		oggtest.Page(1, 0, oggtest.BOS, 0, false, head),
		oggtest.Page(1, 1, 0, 0, false, []byte("\x03vorbis"), []byte("\x05vorbis")),
		oggtest.Page(1, 2, 0, 1024, false, []byte{0}),
	} {
		if _, err := tr.Next(p); err != nil {
			t.Fatalf("Next: %v", err)
		}
	}
	if want := "codec=vorbis channels=1 sample_rate=2147483648"; tr.Key() != want {
		t.Errorf("key %q, want %q", tr.Key(), want)
	}
	if samples, rate := tr.TakeMedia(); samples != 0 || rate != 0 {
		t.Errorf("the stream gave %d samples at %d Hz, want none", samples, rate)
	}
}

func TestTrackerSilent(t *testing.T) {
	// A 16-bit left/side frame whose 7 payload bytes are zero holds two
	// CONSTANT subframes of value zero, 24 and 25 bits: digital silence.
	silent := func(n byte) []byte { return flactest.Frame(n, 7, 0) }
	loud := flactest.Frame(9, 7, 0x55)
	// A silent frame of exactly 255 bytes, which a page can leave open.
	long := flactest.Frame(10, 255-8, 0)
	tr := NewTracker()
	steps := []struct {
		name string
		page []byte
		want bool
	}{
		{"mapping header", oggtest.Page(2, 0, oggtest.BOS, 0, false, append(flacHead(1), flactest.StreamInfo(false)...)), false},
		{"comment header", oggtest.Page(2, 1, 0, 0, false, []byte{0x84, 0, 0, 0}), false},
		{"one silent frame", oggtest.Page(2, 2, 0, 4096, false, silent(0)), true},
		{"two silent frames", oggtest.Page(2, 3, 0, 3*4096, false, silent(1), silent(2)), true},
		{"a silent frame and one with audio", oggtest.Page(2, 4, 0, 5*4096, false, silent(3), loud), false},
		{"a silent frame left open", oggtest.Page(2, 5, 0, -1, true, long), false},
		{"the rest of it", oggtest.Page(2, 6, oggtest.Continued, 6*4096, false, nil), false},
		{"no packet at all", oggtest.Page(2, 7, 0, -1, false), false},
		{"silent again", oggtest.Page(2, 8, 0, 7*4096, false, silent(4)), true},
		{"a new link of Opus", oggtest.Page(1, 0, oggtest.BOS, 0, false, opusHead), false},
		{"Opus comment header", oggtest.Page(1, 1, 0, 0, false, opusTags), false},
		{"Opus audio, which is never checked", oggtest.Page(1, 2, 0, 960, false, []byte{0xFC}), false},
	}
	for _, st := range steps {
		if _, err := tr.Next(st.page); err != nil {
			t.Fatalf("%s: Next: %v", st.name, err)
		}
		if got := tr.Silent(); got != st.want {
			t.Errorf("%s: Silent = %v, want %v", st.name, got, st.want)
		}
	}
}

// TestTrackerPacketTooLarge checks that a packet of audio that pages
// continue past MaxPacket is refused, and that one just below it is not.
func TestTrackerPacketTooLarge(t *testing.T) {
	tr := NewTracker()
	for _, p := range [][]byte{
		oggtest.Page(1, 0, oggtest.BOS, 0, false, opusHead),
		oggtest.Page(1, 1, 0, 0, false, opusTags),
	} {
		if _, err := tr.Next(p); err != nil {
			t.Fatal(err)
		}
	}
	piece := bytes.Repeat([]byte{0xFC}, 255*200) // No lacing value ends it.
	sent := 0
	for seq := uint32(2); ; seq++ {
		flags := byte(oggtest.Continued)
		if seq == 2 {
			flags = 0
		}
		_, err := tr.Next(oggtest.Page(1, seq, flags, -1, true, piece))
		sent += len(piece)
		if err != nil {
			if !errors.Is(err, ErrPacketTooLarge) || sent <= MaxPacket {
				t.Fatalf("after %d bytes of one packet: %v", sent, err)
			}
			return
		}
		if sent > MaxPacket {
			t.Fatalf("a packet of %d bytes was accepted", sent)
		}
	}
}

// TestTrackerMediaWithoutGranule checks that pages that end packets but
// give no granule position, or one that never rises, still count the
// audio their packets hold, so that the pace of such a source is known.
func TestTrackerMediaWithoutGranule(t *testing.T) {
	tr := NewTracker()
	for _, p := range [][]byte{
		oggtest.Page(1, 0, oggtest.BOS, 0, false, opusHead),
		oggtest.Page(1, 1, 0, 0, false, opusTags),
	} {
		if _, err := tr.Next(p); err != nil {
			t.Fatal(err)
		}
	}
	total := int64(0)
	for seq := range uint32(100) {
		granule := int64(-1)
		if seq%2 == 1 {
			granule = 960 // It never rises.
		}
		if _, err := tr.Next(oggtest.Page(1, 2+seq, 0, granule, false, []byte{0xF8, 1}, []byte{0xF8, 2})); err != nil {
			t.Fatal(err)
		}
		samples, _ := tr.TakeMedia()
		total += samples
	}
	if total < 99*1920 {
		t.Errorf("100 pages of two 20 ms packets gave %d samples, want at least %d", total, 99*1920)
	}
}

// TestTrackerEndInHeaders checks that an Opus stream cut between
// OpusHead and OpusTags ends with a page that holds no packet, since an
// audio packet would stand where OpusTags belongs, and that one past its
// headers ends with the empty Opus packet.
func TestTrackerEndInHeaders(t *testing.T) {
	for _, tt := range []struct {
		name    string
		pages   [][]byte
		packets int
	}{
		{"after OpusHead", [][]byte{oggtest.Page(1, 0, oggtest.BOS, 0, false, opusHead)}, 0},
		{"after OpusTags", [][]byte{oggtest.Page(1, 0, oggtest.BOS, 0, false, opusHead), oggtest.Page(1, 1, 0, 0, false, opusTags)}, 1},
	} {
		tr := NewTracker()
		for _, p := range tt.pages {
			if _, err := tr.Next(p); err != nil {
				t.Fatal(err)
			}
		}
		end := tr.End()
		p, st := Parse(end)
		if st != codec.Valid || !p.EOS() {
			t.Fatalf("%s: End returned %d bytes that are not an end page: %v", tt.name, len(end), st)
		}
		n := 0
		for range p.Fragments(end) {
			n++
		}
		if n != tt.packets {
			t.Errorf("%s: the end page carries %d packets, want %d", tt.name, n, tt.packets)
		}
	}
}
