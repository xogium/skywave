// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package meta

import (
	"strings"
	"testing"
)

func TestParseICY(t *testing.T) {
	tests := []struct {
		name string
		data string
		want ICYFields
	}{
		{"title", "StreamTitle='Artist - Title';\x00\x00\x00", ICYFields{Title: "Artist - Title", HasTitle: true}},
		{"empty title", "StreamTitle='';", ICYFields{HasTitle: true}},
		{"RSAS fields", `StreamTitle='A - B';StreamUrl='https://example.com/a.jpg';json='{"artist":"A","song":"A - B"}';`,
			ICYFields{Title: "A - B", URL: "https://example.com/a.jpg", JSON: `{"artist":"A","song":"A - B"}`, HasTitle: true, HasURL: true, HasJSON: true}},
		{"apostrophes inside", "StreamTitle='Guns N' Roses - Don't Cry';StreamUrl='';", ICYFields{Title: "Guns N' Roses - Don't Cry", HasTitle: true, HasURL: true}},
		{"quote and semicolon inside", "StreamTitle='a';b - c';", ICYFields{Title: "a';b - c", HasTitle: true}},
		{"white space after fields", "StreamTitle='A - B'; StreamUrl='http://example.com/';\r\n\x00\x00", ICYFields{Title: "A - B", URL: "http://example.com/", HasTitle: true, HasURL: true}},
		{"quote, semicolon and space inside", "StreamTitle='a'; b - c';", ICYFields{Title: "a'; b - c", HasTitle: true}},
		{"unknown fields skipped", "StreamFoo='x';StreamTitle='T';", ICYFields{Title: "T", HasTitle: true}},
		{"no closing", "StreamTitle='unterminated", ICYFields{Title: "unterminated", HasTitle: true}},
		{"closing quote only", "StreamTitle='T'", ICYFields{Title: "T", HasTitle: true}},
		{"garbage", "\xff\xfe nothing", ICYFields{}},
		{"empty", "", ICYFields{}},
	}
	for _, tt := range tests {
		if got := ParseICY([]byte(tt.data)); got != tt.want {
			t.Errorf("%s: ParseICY(%q) = %+v, want %+v", tt.name, tt.data, got, tt.want)
		}
	}
}

// TestParseICYReadsEncode checks that ParseICY reads the blocks Skywave
// itself sends back to their fields.
func TestParseICYReadsEncode(t *testing.T) {
	var f Fields
	if err := f.Set(FieldArtworkURL, "https://example.com/c.png"); err != nil {
		t.Fatal(err)
	}
	if err := f.Set("album", "It's ';Odd"); err != nil {
		t.Fatal(err)
	}
	b := NewEntry("O'Brien - It';s", &f)
	got := ParseICY(b.Bytes()[1:])
	if got.Title != "O'Brien - It’;s" || got.URL != "https://example.com/c.png" || !strings.Contains(got.JSON, `"album":"It's ’;Odd"`) {
		t.Errorf("ParseICY read Skywave's own block as %+v", got)
	}
}

// FuzzParseICY checks that ParseICY never panics on any data, and that
// it reads back the title of any block Skywave encodes.
func FuzzParseICY(f *testing.F) {
	for _, s := range []string{
		"StreamTitle='a';", "StreamTitle='a';StreamUrl='b';json='{}';\x00", "x='", "='';", "a=';';b='", "StreamTitle='",
		"StreamTitle='a';b';StreamUrl='", "\x00\x00",
	} {
		f.Add([]byte(s), "title")
	}
	f.Fuzz(func(t *testing.T, data []byte, title string) {
		_ = ParseICY(data)
		b := NewBlock(title)
		want := strings.ReplaceAll(b.Title(), "';", "’;")
		if got := ParseICY(b.Bytes()[1:]); !got.HasTitle || got.Title != want {
			t.Fatalf("the block for %q was read as %+v, want the title %q", title, got, want)
		}
	})
}
