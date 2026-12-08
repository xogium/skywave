// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package meta holds a mount's metadata and encodes it for listeners:
// the song, the display string sent to HTTP listeners in ICY metadata
// blocks, and extended fields such as artist, album and artwork_url.
package meta

import (
	"slices"
	"strings"
	"unicode/utf8"
)

// MaxTitle is the longest title accepted, in bytes of UTF-8.
const MaxTitle = 1024

// blockUnit is the unit ICY block lengths are counted in: a block's
// first byte gives its length in units of 16 bytes.
const blockUnit = 16

// Block is one state of a mount's metadata: its song, its extended
// fields, and the song encoded as an ICY metadata block, a length byte
// then the StreamTitle field padded with zero bytes. A block is made
// once per change and shared, read-only, by every listener.
type Block struct {
	title string
	// fields holds the extended fields other than the song, sorted by
	// name.
	fields []Field
	data   []byte
	// held is kept alive for as long as the block, such as the cover
	// art its artwork_url field names.
	held any
}

// Hold makes b keep v alive for as long as b itself, such as the cover
// art b's artwork_url field names, so that v stays while the current
// metadata, a history entry or buffered audio refers to b. It must be
// called before b is shared. Equal ignores it.
func (b *Block) Hold(v any) { b.held = v }

// NewEntry returns the block for song with the extended fields f holds,
// leaving out a song field, since song is the block's own.
func NewEntry(song string, f *Fields) *Block {
	b := NewBlock(song)
	if f != nil {
		b.fields = slices.DeleteFunc(slices.Clone(f.list), func(x Field) bool { return x.Name == FieldSong })
		slices.SortFunc(b.fields, func(x, y Field) int { return strings.Compare(x.Name, y.Name) })
	}
	return b
}

// Fields returns the block's extended fields other than the song,
// sorted by name. The caller must not modify them.
func (b *Block) Fields() []Field { return b.fields }

// Equal reports whether b and o hold the same song and fields. Two nil
// blocks are equal.
func (b *Block) Equal(o *Block) bool {
	if b == nil || o == nil {
		return b == o
	}
	return b.title == o.title && slices.Equal(b.fields, o.fields)
}

// NewBlock encodes title as an ICY metadata block. The title is sent as
// UTF-8 without escaping, as players read it that way; invalid UTF-8 is
// replaced, control characters become spaces, and an apostrophe followed
// by a semicolon becomes a right single quotation mark, because players
// end the field at the first "';". A title longer than MaxTitle bytes is
// cut at a character boundary.
func NewBlock(title string) *Block {
	title = Clean(title)
	field := "StreamTitle='" + strings.ReplaceAll(title, "';", "’;") + "';"
	units := (len(field) + blockUnit - 1) / blockUnit
	data := make([]byte, 1+units*blockUnit)
	data[0] = byte(units) //nolint:gosec // MaxTitle bounds units: at most 2*MaxTitle+15 bytes of field, 130 units of 16.
	copy(data[1:], field)
	return &Block{title: title, data: data}
}

// Clean returns title as NewBlock stores it, without the apostrophe
// change: valid UTF-8, at most MaxTitle bytes, without control
// characters.
func Clean(title string) string {
	title = strings.ToValidUTF8(title, "�")
	title = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7F || r >= 0x80 && r < 0xA0 {
			return ' '
		}
		return r
	}, title)
	if len(title) > MaxTitle {
		cut := MaxTitle
		for cut > 0 && !utf8.RuneStart(title[cut]) {
			cut--
		}
		title = title[:cut]
	}
	return title
}

// Title returns the song the block carries, the display string.
func (b *Block) Title() string { return b.title }

// Bytes returns the encoded block, length byte included. The caller
// must not modify it.
func (b *Block) Bytes() []byte { return b.data }
