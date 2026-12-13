// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package meta

import (
	"bytes"
	"encoding/json"
	"slices"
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
	for _, s := range []string{"Artist - Title", "It';s", "\xff\xfe", "';';'", strings.Repeat("x", 2000), "evil\u202egnp.exe"} {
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
		if strings.ContainsAny(got, "\x00\n\r\u202a\u202b\u202c\u202d\u202e\u2066\u2067\u2068\u2069") {
			t.Fatalf("the title %q keeps a control character", got)
		}
	})
}

// TestCleanBidi checks that Clean drops the bidirectional embedding,
// override and isolate controls and keeps the marks and joiners that
// real titles use.
func TestCleanBidi(t *testing.T) {
	for in, want := range map[string]string{
		"song\u202egnp.exe":                         "songgnp.exe",
		"\u2066isolated\u2069 \u202aembedded\u202c": "isolated embedded",
		"שלום\u200f - Artist":                       "שלום\u200f - Artist",
		"family \U0001F468\u200d\U0001F469":         "family \U0001F468\u200d\U0001F469",
		"می\u200cخواهم":                             "می\u200cخواهم",
	} {
		if got := Clean(in); got != want {
			t.Errorf("Clean(%+q) = %+q, want %+q", in, got, want)
		}
	}
}

// body returns the fields of block without its length byte and padding.
func body(t testing.TB, block []byte) string {
	t.Helper()
	if len(block) == 0 || len(block) != 1+int(block[0])*blockUnit {
		t.Fatalf("block of %d bytes has length byte %d", len(block), block[0])
	}
	return string(bytes.TrimRight(block[1:], "\x00"))
}

// entry returns NewEntry's block for song and the fields kv, pairs of
// name and value.
func entry(t testing.TB, song string, kv ...string) *Block {
	t.Helper()
	var f Fields
	for i := 0; i+1 < len(kv); i += 2 {
		if err := f.Set(kv[i], kv[i+1]); err != nil {
			t.Fatal(err)
		}
	}
	return NewEntry(song, &f)
}

func TestExtendedBlock(t *testing.T) {
	for _, tt := range []struct {
		name string
		b    *Block
		want string
	}{
		{
			"artwork and fields",
			entry(t, "Example Artist - Let's Go", "artist", "Example Artist", "title", "Let's Go", "artwork_url", "https://radio.example.com/art/live/0a1b.jpg", "year", "1997"),
			`StreamTitle='Example Artist - Let's Go';StreamUrl='https://radio.example.com/art/live/0a1b.jpg';` +
				`json='{"artist":"Example Artist","artwork_url":"https://radio.example.com/art/live/0a1b.jpg","song":"Example Artist - Let's Go","title":"Let's Go","year":"1997"}';`,
		},
		{
			"no artwork, quotes and non-ASCII",
			entry(t, `Björk - "Jóga" <live> & more`, "artist", "Björk"),
			`StreamTitle='Björk - "Jóga" <live> & more';json='{"artist":"Björk","song":"Björk - \"Jóga\" <live> & more"}';`,
		},
		{
			"the end of a field in a value",
			entry(t, "It';s", "album", "A';B"),
			`StreamTitle='It’;s';json='{"album":"A’;B","song":"It’;s"}';`,
		},
		{"no fields", entry(t, "Only a song"), `StreamTitle='Only a song';`},
		{"title only", NewBlock("Only a title"), `StreamTitle='Only a title';`},
		{"no song", entry(t, "", "isrc", "USRW29600007"), `StreamTitle='';json='{"isrc":"USRW29600007"}';`},
	} {
		if got := body(t, tt.b.Bytes()); got != tt.want {
			t.Errorf("%s: block %q, want %q", tt.name, got, tt.want)
		}
		if tt.b.LeftOut() != nil {
			t.Errorf("%s: left out %v", tt.name, tt.b.LeftOut())
		}
	}
}

func TestExtendedBlockTooLarge(t *testing.T) {
	art := "https://radio.example.com/art/" + strings.Repeat("a", 900) + ".jpg"
	long := strings.Repeat("x", MaxValue)
	kv := []string{"artwork_url", art}
	for _, n := range []string{"album", "comment", "label"} {
		kv = append(kv, n, long)
	}
	b := entry(t, "Example Artist - Example Song", kv...)
	if got, want := body(t, b.Bytes()), "StreamTitle='Example Artist - Example Song';StreamUrl='"+art+"';"; got != want {
		t.Errorf("block %q, want StreamTitle and StreamUrl only", got)
	}
	if !slices.Equal(b.LeftOut(), []string{"json"}) {
		t.Errorf("left out %v, want json", b.LeftOut())
	}
	if attrs := b.LogAttrs(); len(attrs) != 6 || attrs[4] != "icy_left_out" || attrs[5] != "json" {
		t.Errorf("LogAttrs() = %v, want icy_left_out=json last", attrs)
	}

	song := strings.Repeat("';", MaxTitle/2)
	art = "https://radio.example.com/" + strings.Repeat("';", (MaxValue-30)/2)
	b = entry(t, song, "artwork_url", art, "album", long)
	if got := body(t, b.Bytes()); got != "StreamTitle='"+strings.ReplaceAll(song, "';", "’;")+"';" {
		t.Errorf("the largest title with a large StreamUrl gave a %d-byte block", len(got))
	}
	if !slices.Equal(b.LeftOut(), []string{"json", "StreamUrl"}) {
		t.Errorf("left out %v, want json then StreamUrl", b.LeftOut())
	}
	if len(b.Bytes()) > 1+maxBlockData {
		t.Errorf("block of %d bytes", len(b.Bytes()))
	}
}

func FuzzNewEntry(f *testing.F) {
	f.Add("Example Artist - Example Song", []byte(`{"artist":"Example Artist","artwork_url":"https://example.com/a.jpg"}`))
	f.Add("It';s", []byte(`{"album":"A';B","year":1997}`))
	f.Add("", []byte(`{}`))
	// A block of 128 units or more, whose length byte is not ASCII.
	f.Add(strings.Repeat("t", MaxTitle), []byte(`{"album":"A';B"}`))
	f.Fuzz(func(t *testing.T, song string, js []byte) {
		var fields Fields
		if err := ParseJSON(&fields, js); err != nil {
			return
		}
		b := NewEntry(song, &fields)
		data := b.Bytes()
		if len(data) > 1+maxBlockData {
			t.Fatalf("block of %d bytes", len(data))
		}
		if got, want := readTitle(t, data), strings.ReplaceAll(b.Title(), "';", "’;"); got != want {
			t.Fatalf("players would read the title %q, want %q", got, want)
		}
		text := body(t, data)
		if !utf8.ValidString(text) {
			t.Fatalf("block text %q is not valid UTF-8", text)
		}
		if _, value, ok := strings.Cut(text, "json='"); ok {
			value = strings.TrimSuffix(value, "';")
			if !json.Valid([]byte(value)) {
				t.Fatalf("json field %q is not valid JSON", value)
			}
		} else if fields.Len() > 0 && !slices.Contains(b.LeftOut(), "json") && hasOther(&fields) {
			t.Fatalf("block %q has no json field and leaves out %v", text, b.LeftOut())
		}
	})
}

// hasOther reports whether f holds a field other than song.
func hasOther(f *Fields) bool {
	for _, x := range f.list {
		if x.Name != FieldSong {
			return true
		}
	}
	return false
}
