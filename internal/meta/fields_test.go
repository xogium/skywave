// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package meta

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestNormalizeName(t *testing.T) {
	tests := []struct {
		in, want string
		ok       bool
	}{
		{"artist", "artist", true},
		{"ARTIST", "artist", true},
		{"Artist", "artist", true},
		{"ArtworkUrl", "artwork_url", true},
		{"artworkURL", "artwork_url", true},
		{"artwork-url", "artwork_url", true},
		{"ARTWORK_URL", "artwork_url", true},
		{"Artwork Url", "artwork_url", true},
		{"ISRC", "isrc", true},
		{"ISRCCode", "isrc_code", true},
		{"track2Name", "track2_name", true},
		{"_leading__and_trailing_", "leading_and_trailing", true},
		{"composer.name", "composer_name", true},
		{"", "", false},
		{"---", "", false},
		{"émission", "", false},
		{"a/b", "", false},
		{"semi;colon", "", false},
		{strings.Repeat("a", MaxName), strings.Repeat("a", MaxName), true},
		{strings.Repeat("a", MaxName+1), "", false},
	}
	for _, tt := range tests {
		got, ok := NormalizeName(tt.in)
		if got != tt.want || ok != tt.ok {
			t.Errorf("NormalizeName(%q) = %q, %v; want %q, %v", tt.in, got, ok, tt.want, tt.ok)
		}
	}
}

func TestFields(t *testing.T) {
	var f Fields
	for _, kv := range [][2]string{{"Artist", "Foo"}, {"TITLE", "Bar\nBaz"}, {"artist", "Qux"}} {
		if err := f.Set(kv[0], kv[1]); err != nil {
			t.Fatal(err)
		}
	}
	if f.Len() != 2 {
		t.Fatalf("Len = %d, want 2: the second artist replaces the first", f.Len())
	}
	if v, _ := f.Get("artist"); v != "Qux" {
		t.Errorf("artist = %q, want the later value", v)
	}
	if v, _ := f.Get("title"); v != "Bar Baz" {
		t.Errorf("title = %q, want the value cleaned like a title", v)
	}
	if err := f.Set("bad name!", "x"); err == nil {
		t.Error("a name that does not normalise was accepted")
	}
	for i := f.Len(); i < MaxFields; i++ {
		if err := f.Set(fmt.Sprintf("extra%d", i), "x"); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Set("one_too_many", "x"); err == nil {
		t.Errorf("field %d was accepted", MaxFields+1)
	}
	if err := f.Set("ARTIST", "replaced"); err != nil {
		t.Errorf("replacing a field at the limit was refused: %v", err)
	}
	long := strings.Repeat("é", MaxValue)
	if err := f.Set("artist", long); err != nil {
		t.Fatal(err)
	}
	if v, _ := f.Get("artist"); len(v) > MaxValue || !utf8.ValidString(v) {
		t.Errorf("a long value kept %d bytes, valid UTF-8 %v; want at most %d", len(v), utf8.ValidString(v), MaxValue)
	}
}

func TestSong(t *testing.T) {
	tests := []struct {
		fields [][2]string
		want   string
		ok     bool
	}{
		{[][2]string{{"song", "Given"}, {"artist", "A"}, {"title", "T"}}, "Given", true},
		{[][2]string{{"song", ""}, {"artist", "A"}, {"title", "T"}}, "A - T", true},
		{[][2]string{{"artist", "A"}, {"title", "T"}}, "A - T", true},
		{[][2]string{{"artist", "A"}}, "A", true},
		{[][2]string{{"title", "T"}}, "T", true},
		{[][2]string{{"album", "X"}}, "", false},
	}
	for _, tt := range tests {
		var f Fields
		for _, kv := range tt.fields {
			if err := f.Set(kv[0], kv[1]); err != nil {
				t.Fatal(err)
			}
		}
		if got, ok := f.Song(); got != tt.want || ok != tt.ok {
			t.Errorf("Song of %v = %q, %v; want %q, %v", tt.fields, got, ok, tt.want, tt.ok)
		}
	}
}

func TestParseJSON(t *testing.T) {
	var f Fields
	if err := f.Set("label", "Kept"); err != nil {
		t.Fatal(err)
	}
	if err := f.Set("genre", "Dropped"); err != nil {
		t.Fatal(err)
	}
	err := ParseJSON(&f, []byte(`{"Artist": "Example Artist", "title": "Example Song", "year": 1997, "explicit": false, "genre": null, "duration": "00:04:20"}`))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"artist": "Example Artist", "title": "Example Song", "year": "1997", "explicit": "false", "duration": "00:04:20", "label": "Kept"}
	if f.Len() != len(want) {
		t.Errorf("Len = %d, want %d", f.Len(), len(want))
	}
	for name, v := range want {
		if got, _ := f.Get(name); got != v {
			t.Errorf("%s = %q, want %q", name, got, v)
		}
	}
	if _, ok := f.Get("genre"); ok {
		t.Error("a null value did not remove the field")
	}

	for _, bad := range []string{
		`[]`, `"song"`, `null`, `{"a": 1} {"b": 2}`, `{"a": {"nested": 1}}`, `{"a": [1]}`, `{"bad name!": "x"}`, `{`,
		`{"x": "` + strings.Repeat("a", MaxFieldBytes) + `"}`,
	} {
		before := slices.Clone(f.list)
		if err := ParseJSON(&f, []byte(bad)); err == nil {
			t.Errorf("ParseJSON accepted %.60q", bad)
		}
		if !slices.Equal(before, f.list) {
			t.Errorf("a refused update %.60q changed the fields", bad)
		}
	}
}

func TestCheckArtworkURL(t *testing.T) {
	for _, ok := range []string{"https://example.com/art.jpg", "http://192.0.2.1:8000/a.png?x=1"} {
		if err := CheckArtworkURL(ok); err != nil {
			t.Errorf("CheckArtworkURL(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{"", "/relative.jpg", "ftp://example.com/a.jpg", "javascript:alert(1)", "https://", "https://example.com/" + strings.Repeat("a", MaxValue)} {
		if err := CheckArtworkURL(bad); err == nil {
			t.Errorf("CheckArtworkURL(%.40q) accepted it", bad)
		}
	}
}

func TestNewEntry(t *testing.T) {
	var f Fields
	for _, kv := range [][2]string{{"title", "T"}, {"song", "ignored"}, {"artist", "A"}, {"album", "X"}} {
		if err := f.Set(kv[0], kv[1]); err != nil {
			t.Fatal(err)
		}
	}
	b := NewEntry("A - T", &f)
	if b.Title() != "A - T" || readTitle(t, b.Bytes()) != "A - T" {
		t.Errorf("the entry's song is %q, ICY %q", b.Title(), readTitle(t, b.Bytes()))
	}
	want := []Field{{"album", "X"}, {"artist", "A"}, {"title", "T"}}
	if !slices.Equal(b.Fields(), want) {
		t.Errorf("Fields = %v, want %v, sorted and without song", b.Fields(), want)
	}
	if !b.Equal(NewEntry("A - T", &f)) || b.Equal(NewBlock("A - T")) || b.Equal(nil) || !(*Block)(nil).Equal(nil) {
		t.Error("Equal does not compare song and fields")
	}
}

// TestParseEntryJSON checks that every update Skywave accepts can be read
// back from the block made of it, whose json holds the song besides.
func TestParseEntryJSON(t *testing.T) {
	var full Fields
	for i := range MaxFields {
		if err := full.Set(fmt.Sprintf("field_%d", i), "x"); err != nil {
			t.Fatal(err)
		}
	}
	js := ParseICY(NewEntry("Example Song", &full).Bytes()[1:]).JSON
	if !strings.Contains(js, `"song":"Example Song"`) {
		t.Fatalf("the block's json is %q, want it to hold the song", js)
	}
	var got Fields
	if err := ParseEntryJSON(&got, []byte(js)); err != nil || got.Len() != MaxFields {
		t.Errorf("ParseEntryJSON read %d fields: %v; want %d", got.Len(), err, MaxFields)
	}
	if _, ok := got.Get(FieldSong); ok {
		t.Error("the song is among the fields")
	}
	more := strings.Replace(js, "{", `{"another":"x",`, 1)
	if err := ParseEntryJSON(&got, []byte(more)); err == nil {
		t.Errorf("%d fields besides the song were accepted", MaxFields+1)
	}
}

// FuzzParseJSON checks that ParseJSON never panics, and that what it
// accepts respects the limits.
func FuzzParseJSON(f *testing.F) {
	for _, seed := range []string{
		`{"artist": "Example Artist", "title": "Example Song", "album": "Example Album", "year": "1997"}`,
		`{"ArtworkUrl": "https://example.com/a.jpg", "ISRC": "USRW29600007", "duration": "00:04:20"}`,
		`{"year": 1997, "x": true, "y": null}`,
		`{"a": {"b": 1}}`, `[]`, `{`, `{"émission": "x"}`, `{"a": "\u0000\ud800"}`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		var fields, entry Fields
		entryErr := ParseEntryJSON(&entry, data)
		if err := ParseJSON(&fields, data); err != nil {
			return
		}
		if _, ok := entry.Get(FieldSong); ok || entryErr != nil {
			t.Fatalf("ParseEntryJSON kept the song or refused what ParseJSON accepts: %v", entryErr)
		}
		if fields.Len() > MaxFields {
			t.Fatalf("%d fields accepted", fields.Len())
		}
		for _, x := range fields.list {
			if n, ok := NormalizeName(x.Name); !ok || n != x.Name {
				t.Fatalf("the stored name %q is not normalised", x.Name)
			}
			if len(x.Value) > MaxValue || !utf8.ValidString(x.Value) || x.Value != Clean(x.Value) {
				t.Fatalf("the stored value %q is not clean", x.Value)
			}
		}
		if song, ok := fields.Song(); ok {
			NewEntry(song, &fields)
		}
	})
}

// FuzzNormalizeName checks that NormalizeName never panics and that its
// results are stable.
func FuzzNormalizeName(f *testing.F) {
	for _, seed := range []string{"ArtworkUrl", "ISRCCode", "a-b c.d", "", "émission", "__"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, name string) {
		n, ok := NormalizeName(name)
		if !ok {
			return
		}
		if again, ok := NormalizeName(n); !ok || again != n {
			t.Fatalf("NormalizeName(%q) = %q, but that normalises to %q, %v", name, n, again, ok)
		}
	})
}

// TestArtworkURLField checks that every way of setting artwork_url from
// an update leaves out an address that is not http or https, or is too
// long, and says why, while art Skywave stored may have a path on its
// own server.
func TestArtworkURLField(t *testing.T) {
	for _, name := range []string{"artwork_url", "ArtworkUrl", "artwork-url"} {
		for _, address := range []string{"javascript:alert(1)", "https://example.com/" + strings.Repeat("a", MaxValue)} {
			var f Fields
			if err := f.Set(name, address); err != nil || f.Len() != 0 || f.LeftOutArtwork() == nil {
				t.Errorf("Set(%q, %.30q) = %v with %d fields, left out for %v; want it left out with a reason", name, address, err, f.Len(), f.LeftOutArtwork())
			}
		}
	}
	var f Fields
	if err := ParseJSON(&f, []byte(`{"artworkUrl": "data:text/html,<script>alert(1)</script>", "title": "Example Song"}`)); err != nil || f.Len() != 1 || f.LeftOutArtwork() == nil {
		t.Errorf("ParseJSON with a data: address gave %v and %d fields, left out for %v; want the title alone", err, f.Len(), f.LeftOutArtwork())
	}
	if err := f.Set("artwork_url", "https://example.com/art.jpg"); err != nil {
		t.Errorf("an https address was refused: %v", err)
	}
	if err := f.Set("artwork_url", ""); err != nil {
		t.Errorf("an empty artwork_url was refused: %v", err)
	}
	if err := f.SetStoredArtwork("/art/live/9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08.jpg"); err != nil {
		t.Errorf("the path of stored art was refused: %v", err)
	}
	if got, _ := f.Get(FieldArtworkURL); !strings.HasPrefix(got, "/art/live/") {
		t.Errorf("artwork_url = %q after SetStoredArtwork", got)
	}
	if err := f.LeftOutArtwork(); err != nil {
		t.Errorf("the artwork counts as left out after SetStoredArtwork: %v", err)
	}
}
