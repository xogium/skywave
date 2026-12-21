// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package ogg

import (
	"bytes"
	"encoding/binary"
	"slices"
	"testing"

	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/codectest"
	"github.com/xogium/skywave/internal/codec/ogg/oggtest"
)

func TestCRC(t *testing.T) {
	// The CRC of RFC 3533 is CRC-32/POSIX without its final XOR, whose
	// check value for "123456789" is 0x765E7680.
	const want = ^uint32(0x765E7680)
	if got := crc([]byte("123456789")); got != want {
		t.Errorf("crc = %#x, want %#x", got, want)
	}
	if got := oggtest.CRC([]byte("123456789")); got != want {
		t.Errorf("oggtest.CRC = %#x, want %#x", got, want)
	}
}

func TestParse(t *testing.T) {
	long := bytes.Repeat([]byte{'L'}, 300)
	page := oggtest.Page(0xCAFE, 7, oggtest.BOS|oggtest.EOS, 4800, false, []byte("abc"), long, nil)
	p, st := Parse(append(page, "next"...))
	if st != codec.Valid {
		t.Fatalf("Parse = %v, want Valid", st)
	}
	if p.Length != len(page) || p.Granule != 4800 || p.Serial != 0xCAFE || p.Sequence != 7 {
		t.Errorf("Parse = %+v", p)
	}
	if !p.BOS() || !p.EOS() || p.Continued() {
		t.Errorf("flags: BOS %v, EOS %v, Continued %v; want true, true, false", p.BOS(), p.EOS(), p.Continued())
	}
	var got []Fragment
	for f := range p.Fragments(page) {
		got = append(got, f)
	}
	want := []Fragment{{[]byte("abc"), true, true}, {long, true, true}, {[]byte{}, true, true}}
	if len(got) != len(want) {
		t.Fatalf("got %d fragments, want %d", len(got), len(want))
	}
	for i := range want {
		if !bytes.Equal(got[i].Data, want[i].Data) || got[i].Starts != want[i].Starts || got[i].Ends != want[i].Ends {
			t.Errorf("fragment %d = %q %v %v, want %q %v %v", i, got[i].Data, got[i].Starts, got[i].Ends, want[i].Data, want[i].Starts, want[i].Ends)
		}
	}

	// Every prefix of a page is Short.
	for i := range len(page) {
		if _, st := Parse(page[:i]); st != codec.Short {
			t.Fatalf("Parse of %d of %d bytes = %v, want Short", i, len(page), st)
		}
	}
}

func TestParseNoGranule(t *testing.T) {
	page := oggtest.Page(1, 0, 0, -1, true, bytes.Repeat([]byte{1}, 510))
	p, st := Parse(page)
	if st != codec.Valid || p.Granule != -1 {
		t.Fatalf("Parse = %+v, %v; want granule -1, Valid", p, st)
	}
}

func TestParseInvalid(t *testing.T) {
	page := oggtest.Page(1, 0, 0, 0, false, []byte("packet"))
	for _, tt := range []struct {
		name string
		at   int
	}{
		{"a wrong capture pattern", 2},
		{"another version", 4},
		{"a wrong CRC", 22},
		{"damaged data", len(page) - 1},
	} {
		b := bytes.Clone(page)
		b[tt.at] ^= 0x01
		if _, st := Parse(b); st != codec.Invalid {
			t.Errorf("a page with %s parsed as %v, want Invalid", tt.name, st)
		}
	}
	b := bytes.Clone(page)
	b[5] = 0x08 // A flag RFC 3533 does not define.
	if _, st := Parse(b); st != codec.Invalid {
		t.Errorf("a page with an unknown flag parsed as %v, want Invalid", st)
	}
}

func TestFragmentsAcrossPages(t *testing.T) {
	// A 600-byte packet over two pages: 510 bytes, then 90.
	packet := bytes.Repeat([]byte{'p'}, 600)
	first := oggtest.Page(1, 0, 0, -1, true, []byte("a"), packet[:510])
	second := oggtest.Page(1, 1, oggtest.Continued, 960, false, packet[510:], []byte("b"))
	check := func(page []byte, want []Fragment) {
		t.Helper()
		p, st := Parse(page)
		if st != codec.Valid {
			t.Fatalf("Parse = %v", st)
		}
		i := 0
		for f := range p.Fragments(page) {
			if i >= len(want) || len(f.Data) != len(want[i].Data) || f.Starts != want[i].Starts || f.Ends != want[i].Ends {
				t.Fatalf("fragment %d: %d bytes, starts %v, ends %v", i, len(f.Data), f.Starts, f.Ends)
			}
			i++
		}
		if i != len(want) {
			t.Fatalf("got %d fragments, want %d", i, len(want))
		}
	}
	check(first, []Fragment{{[]byte("a"), true, true}, {packet[:510], true, false}})
	check(second, []Fragment{{packet[510:], false, true}, {[]byte("b"), true, true}})
}

func TestSplit(t *testing.T) {
	var stream []byte
	stream = append(stream, "garbage before the first page"...)
	for i := range 6 {
		stream = append(stream, oggtest.Page(9, uint32(i), 0, int64(i)*960, false, bytes.Repeat([]byte{byte(i)}, 100+i))...)
	}
	stream = append(stream, "OggS but not a page"...)
	stream = append(stream, oggtest.Page(9, 6, 0, 0, false, []byte("x"))...)
	for _, step := range []int{1, 7, 64, len(stream)} {
		codectest.CheckSplit(t, ParseFunc, stream, step)
		codectest.CheckSplit(t, NewParser(), stream, step)
	}
}

// TestParserLimitsChecks checks that pages with a wrong CRC stop being
// checked once they have cost what NewParser allows, and that pages are
// recognized again once enough of the stream has gone by.
func TestParserLimitsChecks(t *testing.T) {
	good := oggtest.Page(1, 0, 0, 0, false, []byte("audio"))
	bad := oggtest.Page(1, 0, 0, 0, false, bytes.Repeat([]byte{1}, 60000))
	bad[crcOffset]++
	parse := NewParser()
	for range maxCheckCredit/len(bad) + 1 {
		if _, st := parse(good); st != codec.Valid {
			t.Fatalf("a whole page is %v before the limit", st)
		}
		if _, st := parse(bad); st != codec.Invalid {
			t.Fatalf("a page with a wrong CRC is %v", st)
		}
	}
	for range 2 { // What the good pages between them earned.
		parse(bad)
	}
	if _, st := parse(good); st != codec.Invalid {
		t.Errorf("a page past the limit is %v, want it taken for fake unchecked", st)
	}
	for range len(bad) / checkedPerByte * 2 {
		parse([]byte("x"))
	}
	if _, st := parse(good); st != codec.Valid {
		t.Errorf("a whole page is %v after the stream went on", st)
	}
}

// TestParserDamagedStream checks that a stream with every other page
// damaged, which is far worse than a bad link makes it, never reaches
// the limit: every whole page is found.
func TestParserDamagedStream(t *testing.T) {
	var stream []byte
	const pages = 200
	for i := range uint32(pages) {
		page := oggtest.Page(1, i, 0, int64(i), false, bytes.Repeat([]byte{byte(i)}, 20000))
		if i%2 == 1 {
			page[1000]++
		}
		stream = append(stream, page...)
	}
	s := codec.NewSplitter(NewParser())
	found := 0
	for len(stream) > 0 {
		skip, n := s.Split(stream)
		if skip == 0 && n == 0 {
			break
		}
		if n > 0 {
			found += len(s.Units())
		}
		stream = stream[skip+n:]
	}
	if found != pages/2 {
		t.Errorf("found %d whole pages, want %d", found, pages/2)
	}
}

func FuzzParse(f *testing.F) {
	f.Add(oggtest.Page(1, 0, oggtest.BOS, 0, false, []byte("OpusHead")))
	f.Add(oggtest.Page(2, 3, oggtest.Continued, -1, true, bytes.Repeat([]byte{7}, 255)))
	f.Add([]byte("OggS\x00\x00"))
	f.Fuzz(func(t *testing.T, b []byte) {
		p, st := Parse(b)
		if st != codec.Valid {
			return
		}
		if p.Length < headerLen || p.Length > len(b) || p.Length > MaxPageLen {
			t.Fatalf("Length %d for %d bytes", p.Length, len(b))
		}
		if q, st := Parse(b[:p.Length]); st != codec.Valid || q.Length != p.Length {
			t.Fatalf("the page alone parses as %+v, %v", q, st)
		}
		body := 0
		for f := range p.Fragments(b[:p.Length]) {
			body += len(f.Data)
		}
		if want := p.Length - headerLen - len(p.segments); body != want {
			t.Fatalf("fragments hold %d bytes, want %d", body, want)
		}
	})
}

func FuzzSplit(f *testing.F) {
	page := oggtest.Page(1, 0, 0, 0, false, []byte("audio"))
	f.Add(bytes.Repeat(page, 4), uint8(3))
	f.Add(append([]byte("xxOggS"), bytes.Repeat(page, 3)...), uint8(0))
	f.Fuzz(func(t *testing.T, stream []byte, step uint8) {
		codectest.CheckSplit(t, NewParser(), stream, int(step)+1)
	})
}

func TestSetSerialAndSerials(t *testing.T) {
	a := oggtest.Page(1, 0, oggtest.BOS, 0, false, []byte("x"))
	b := oggtest.Page(2, 3, 0, 9, false, []byte("yy"))
	two := append(append([]byte(nil), a...), b...)
	if got := Serials(append(two, "junk"...)); !slices.Equal(got, []uint32{1, 2}) {
		t.Errorf("Serials = %v, want [1 2]", got)
	}
	SetSerial(two[len(a):], 5)
	p, st := Parse(two[len(a):])
	if st != codec.Valid || p.Serial != 5 || p.Sequence != 3 || p.Granule != 9 {
		t.Errorf("after SetSerial, Parse = %+v, %v; want a valid page of stream 5", p, st)
	}
	if got := Serials(two); !slices.Equal(got, []uint32{1, 5}) {
		t.Errorf("Serials after SetSerial = %v, want [1 5]", got)
	}
}

func TestLargestFLACBlock(t *testing.T) {
	head := func(block int) []byte {
		p := append([]byte("\x7fFLAC\x01\x00\x00\x01fLaC\x00\x00\x00\x22"), make([]byte, 34)...)
		binary.BigEndian.PutUint16(p[flacBlockAt:], uint16(block))      //nolint:gosec // Below 65536.
		return oggtest.Page(uint32(block), 0, oggtest.BOS, 0, false, p) //nolint:gosec // A few thousand.
	}
	for name, tt := range map[string]struct {
		pages []byte
		want  int
	}{
		"FLAC":             {head(4096), 4096},
		"two FLAC streams": {append(head(4096), head(4608)...), 4608},
		"Opus":             {oggtest.Page(1, 0, oggtest.BOS, 0, false, []byte("OpusHead")), 0},
		"a short header":   {oggtest.Page(1, 0, oggtest.BOS, 0, false, []byte("\x7fFLAC\x01")), 0},
		"not a first page": {oggtest.Page(1, 1, 0, 0, false, []byte("\x7fFLAC\x01\x00\x00\x01fLaC\x00\x00\x00\x22\x10\x00\x10\x00")), 0},
		"nothing":          {nil, 0},
	} {
		if got := LargestFLACBlock(tt.pages); got != tt.want {
			t.Errorf("%s: %d, want %d", name, got, tt.want)
		}
	}
}

func FuzzSerials(f *testing.F) {
	f.Add(append(oggtest.Page(1, 0, oggtest.BOS, 0, false, []byte("x")), oggtest.Page(2, 0, 0, 0, false, []byte("y"))...))
	f.Add([]byte("OggS\x00\x00"))
	f.Fuzz(func(t *testing.T, b []byte) {
		serials := Serials(b)
		if n := LargestFLACBlock(b); n < 0 || n > 0xFFFF {
			t.Fatalf("LargestFLACBlock = %d", n)
		}
		// Renaming every page keeps each one intact.
		rest := append([]byte(nil), b...)
		for range serials {
			p, st := Parse(rest)
			if st != codec.Valid {
				t.Fatalf("Serials counted a page that Parse refuses")
			}
			SetSerial(rest[:p.Length], p.Serial+1)
			if q, st := Parse(rest); st != codec.Valid || q.Serial != p.Serial+1 {
				t.Fatalf("after SetSerial, the page is %+v, %v", q, st)
			}
			rest = rest[p.Length:]
		}
	})
}
