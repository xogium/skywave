// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package ogg

import (
	"bytes"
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
		codectest.CheckSplit(t, ParseFunc, stream, int(step)+1)
	})
}
