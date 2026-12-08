// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package ogg

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/ogg/oggtest"
)

// comments returns a Vorbis comment structure with vendor and fields.
func comments(vendor string, fields ...string) []byte {
	b := binary.LittleEndian.AppendUint32(nil, uint32(len(vendor))) //nolint:gosec // Test strings are short.
	b = append(b, vendor...)
	b = binary.LittleEndian.AppendUint32(b, uint32(len(fields))) //nolint:gosec // Test lists are short.
	for _, f := range fields {
		b = binary.LittleEndian.AppendUint32(b, uint32(len(f))) //nolint:gosec // Test strings are short.
		b = append(b, f...)
	}
	return b
}

func TestTitle(t *testing.T) {
	tests := []struct {
		name   string
		body   []byte
		want   string
		wantOK bool
	}{
		{"artist and title", comments("enc", "TITLE=Song", "ARTIST=Band"), "Band - Song", true},
		{"field names in any case", comments("enc", "artist=Band", "Title=Song"), "Band - Song", true},
		{"title only", comments("enc", "ALBUM=Record", "TITLE=Song"), "Song", true},
		{"artist only", comments("enc", "ARTIST=Band"), "Band", true},
		{"the first of each", comments("enc", "TITLE=One", "TITLE=Two", "ARTIST=A", "ARTIST=B"), "A - One", true},
		{"a value with an equals sign", comments("enc", "TITLE=a=b"), "a=b", true},
		{"neither", comments("enc", "ALBUM=Record", "NOEQUALS"), "", false},
		{"no fields", comments("enc"), "", false},
		{"truncated", comments("enc", "TITLE=Song")[:20], "", false},
		{"a vendor length past the end", []byte{0xFF, 0xFF, 0xFF, 0xFF}, "", false},
		{"empty", nil, "", false},
	}
	for _, tt := range tests {
		got, ok := Title(tt.body)
		if got != tt.want || ok != tt.wantOK {
			t.Errorf("%s: Title = %q, %v; want %q, %v", tt.name, got, ok, tt.want, tt.wantOK)
		}
	}
}

func TestTrackerTitles(t *testing.T) {
	tags := func(fields ...string) []byte { return append([]byte("OpusTags"), comments("enc", fields...)...) }
	tr := NewTracker()
	next := func(page []byte) {
		t.Helper()
		if _, err := tr.Next(page); err != nil {
			t.Fatal(err)
		}
	}
	// A comment header padded to span two pages.
	long := tags("TITLE=First", "ARTIST=Band", "PAD="+string(bytes.Repeat([]byte{'x'}, 400)))
	split := len(long) / 255 * 255
	next(oggtest.Page(1, 0, oggtest.BOS, 0, false, opusHead))
	next(oggtest.Page(1, 1, 0, -1, true, long[:split]))
	if _, ok := tr.TakeTags(); ok {
		t.Fatal("tags were found before the comment header was whole")
	}
	next(oggtest.Page(1, 2, oggtest.Continued, 0, false, long[split:]))
	if got, ok := tr.TakeTags(); got != (codec.Tags{Artist: "Band", Title: "First"}) || !ok {
		t.Fatalf("TakeTags = %+v, %v; want Band and First", got, ok)
	}
	if _, ok := tr.TakeTags(); ok {
		t.Error("TakeTags returned the same tags twice")
	}
	next(oggtest.Page(1, 3, oggtest.EOS, 960, false, []byte{0xFC}))

	// The next link has its own title; one without tags gives none.
	next(oggtest.Page(2, 0, oggtest.BOS, 0, false, opusHead))
	next(oggtest.Page(2, 1, 0, 0, false, tags("TITLE=Second")))
	if got, ok := tr.TakeTags(); got != (codec.Tags{Title: "Second"}) || !ok {
		t.Errorf("TakeTags in the second link = %+v, %v", got, ok)
	}
	next(oggtest.Page(2, 2, 0, 960, false, []byte{0xFC}))
	next(oggtest.Page(3, 0, oggtest.BOS, 0, false, opusHead))
	next(oggtest.Page(3, 1, 0, 0, false, tags("ALBUM=Only")))
	if got, ok := tr.TakeTags(); ok {
		t.Errorf("a link without an artist or title gave %+v", got)
	}
}

func TestTags(t *testing.T) {
	got, ok := Tags(comments("enc", "artist=", "Artist=Band", "ARTIST=Second", "TITLE=Song", "album=Record",
		"DATE=1997-05-20", "Genre=Rock", "ISRC=USRW29600007", "ORGANIZATION=Org", "COMMENT=ignored", "noequals"))
	want := codec.Tags{Artist: "Band", Title: "Song", Album: "Record", Date: "1997-05-20", Genre: "Rock", ISRC: "USRW29600007", Label: "Org"}
	if !ok || got != want {
		t.Errorf("Tags = %+v, %v; want %+v", got, ok, want)
	}
	got, _ = Tags(comments("enc", "ORGANIZATION=Org", "LABEL=Label"))
	if got.Label != "Label" {
		t.Errorf("Label = %q, want LABEL over ORGANIZATION", got.Label)
	}
	if _, ok := Tags([]byte{1, 0, 0, 0}); ok {
		t.Error("a malformed structure gave tags")
	}
}

func TestCommentBody(t *testing.T) {
	body := comments("enc", "TITLE=T")
	block := append([]byte{flacVorbisComment, 0, 0, byte(len(body))}, body...) //nolint:gosec // The body is short.
	for _, tt := range []struct {
		codec  string
		index  int
		packet []byte
		ok     bool
	}{
		{"opus", 1, append([]byte("OpusTags"), body...), true},
		{"opus", 1, append([]byte("OpusHead"), body...), false},
		{"vorbis", 1, append([]byte("\x03vorbis"), body...), true},
		{"flac", 1, block, true},
		{"flac", 2, append([]byte{0x80 | flacVorbisComment, 0, 0, byte(len(body))}, body...), true}, //nolint:gosec // The body is short.
		{"flac", 1, append([]byte{1, 0, 0, 0}, body...), false},
		{"flac", 0, block, false},
		{"speex", 1, body, true},
		{"speex", 2, body, false},
		{"skeleton", 1, body, false},
	} {
		got, ok := commentBody(tt.codec, tt.index, tt.packet)
		if ok != tt.ok || ok && !bytes.Equal(got, body) {
			t.Errorf("commentBody(%s, %d) = %v; want %v", tt.codec, tt.index, ok, tt.ok)
		}
	}
}

func FuzzTitle(f *testing.F) {
	f.Add(comments("enc", "TITLE=Song", "ARTIST=Band"))
	f.Add(comments("", "=", "ARTIST="))
	f.Add([]byte{1, 0, 0, 0})
	f.Fuzz(func(t *testing.T, body []byte) {
		if title, ok := Title(body); ok && title == "" {
			t.Fatal("Title reported a title but returned none")
		}
		if tags, ok := Tags(body); ok && len(tags.Artist)+len(tags.Title)+len(tags.Album)+len(tags.Date)+len(tags.Genre)+len(tags.ISRC)+len(tags.Label) > len(body) {
			t.Fatal("Tags returned more than the structure holds")
		}
	})
}
