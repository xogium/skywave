// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package ogg

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"

	"github.com/xogium/skywave/internal/codec"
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
	f.Fuzz(func(t *testing.T, stream []byte) {
		tr := NewTracker()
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
				run = run[h.Length:]
			}
			stream = stream[skip+n:]
		}
	})
}
