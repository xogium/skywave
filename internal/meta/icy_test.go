// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package meta

import (
	"bytes"
	"strings"
	"testing"
	"unicode/utf8"
)

// readTitle reads a block the way the players Skywave was tested with
// do: the field runs from StreamTitle=' to the first "';".
func readTitle(t testing.TB, block []byte) string {
	t.Helper()
	if len(block) == 0 || len(block) != 1+int(block[0])*blockUnit {
		t.Fatalf("block of %d bytes has length byte %d", len(block), block[0])
	}
	body := string(bytes.TrimRight(block[1:], "\x00"))
	rest, ok := strings.CutPrefix(body, "StreamTitle='")
	if !ok {
		t.Fatalf("block %q does not start with StreamTitle='", body)
	}
	title, _, ok := strings.Cut(rest, "';")
	if !ok {
		t.Fatalf("block %q does not end its field with ';", body)
	}
	return title
}

func TestNewBlock(t *testing.T) {
	tests := []struct{ in, read string }{
		{"Artist - Title", "Artist - Title"},
		{"Guns N' Roses - Don't Cry", "Guns N' Roses - Don't Cry"},
		{"A; B - C;D", "A; B - C;D"},
		{"It';s here", "It’;s here"},
		{"Björk – Jóga 日本", "Björk – Jóga 日本"},
		{"line\nbreak\x00and\x7fcontrols", "line break and controls"},
		{"bad \xff utf8", "bad � utf8"},
		{"", ""},
	}
	for _, tt := range tests {
		b := NewBlock(tt.in)
		if got := readTitle(t, b.Bytes()); got != tt.read {
			t.Errorf("NewBlock(%q) is read as %q, want %q", tt.in, got, tt.read)
		}
	}
}

func TestBlockPadding(t *testing.T) {
	// "StreamTitle='';" is 15 bytes: one unit. 16 bytes need one unit,
	// 17 need two.
	for _, tt := range []struct {
		title string
		units int
	}{{"", 1}, {"a", 1}, {"ab", 2}} {
		if got := NewBlock(tt.title).Bytes(); int(got[0]) != tt.units || len(got) != 1+tt.units*16 {
			t.Errorf("NewBlock(%q) has %d units in %d bytes, want %d units", tt.title, got[0], len(got), tt.units)
		}
	}
}

func TestLongTitleCut(t *testing.T) {
	title := strings.Repeat("é", MaxTitle) // Two bytes each.
	b := NewBlock(title)
	if len(b.Title()) > MaxTitle || !utf8.ValidString(b.Title()) {
		t.Errorf("a long title was kept as %d bytes, valid UTF-8 %v", len(b.Title()), utf8.ValidString(b.Title()))
	}
	worst := NewBlock(strings.Repeat("';", MaxTitle/2))
	if len(worst.Bytes()) > 1+255*blockUnit {
		t.Errorf("the largest block is %d bytes, more than an ICY block can hold", len(worst.Bytes()))
	}
}

func FuzzNewBlock(f *testing.F) {
	for _, s := range []string{"Artist - Title", "It';s", "\xff\xfe", "';';'", strings.Repeat("x", 2000)} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, title string) {
		b := NewBlock(title)
		got := readTitle(t, b.Bytes())
		if !utf8.ValidString(got) || len(b.Bytes()) > 1+255*blockUnit {
			t.Fatalf("block for %q is invalid: %q, %d bytes", title, got, len(b.Bytes()))
		}
		if want := strings.ReplaceAll(b.Title(), "';", "’;"); got != want {
			t.Fatalf("players would read %q, want %q", got, want)
		}
		if strings.ContainsAny(got, "\x00\n\r") {
			t.Fatalf("the title %q keeps a control character", got)
		}
	})
}
