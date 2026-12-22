// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package meta holds a mount's metadata and encodes it for listeners:
// the song, the display string sent to HTTP listeners in ICY metadata
// blocks, and extended fields such as artist, album and artwork_url.
package meta

import (
	"bytes"
	"encoding/json"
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
	// leftOut names the ICY fields left out of data.
	leftOut []string
	// held is kept alive for as long as the block, such as the cover
	// art its artwork_url field names.
	held any
	// unlisted is set when the block is no song of the stream's own.
	unlisted bool
}

// Unlist marks b as describing something put in the stream's place, such
// as a station's announcement, which is shown while it plays and is no
// song for the history or the song log. It must be called before b is
// shared. Equal ignores it.
func (b *Block) Unlist() { b.unlisted = true }

// Unlisted reports whether Unlist was called. b may be nil.
func (b *Block) Unlisted() bool { return b != nil && b.unlisted }

// Hold makes b keep v alive for as long as b itself, such as the cover
// art b's artwork_url field names, so that v stays while the current
// metadata, a history entry or buffered audio refers to b. A SongLog
// does not keep it. It must be called before b is shared. Equal ignores
// it.
func (b *Block) Hold(v any) { b.held = v }

// withoutHeld returns b, or when b holds a value, a copy that shares all
// but that value.
func (b *Block) withoutHeld() *Block {
	if b.held == nil {
		return b
	}
	c := *b
	c.held = nil
	return &c
}

// NewEntry returns the block for song with the extended fields f holds,
// leaving out a song field, since song is the block's own. When f holds
// other fields, the ICY block also carries them, as encode describes.
func NewEntry(song string, f *Fields) *Block {
	b := &Block{title: Clean(song)}
	if f != nil {
		b.fields = slices.DeleteFunc(slices.Clone(f.list), func(x Field) bool { return x.Name == FieldSong })
		slices.SortFunc(b.fields, func(x, y Field) int { return strings.Compare(x.Name, y.Name) })
	}
	b.data, b.leftOut = encode(b.title, b.fields)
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
	b := &Block{title: Clean(title)}
	b.data, b.leftOut = encode(b.title, nil)
	return b
}

// maxBlockData is the most bytes an ICY block's fields may take: its
// length byte counts units of blockUnit bytes.
const maxBlockData = 255 * blockUnit

// ICY field names a block may carry besides StreamTitle.
const (
	icyStreamURL = "StreamUrl"
	icyJSON      = "json"
)

// encode returns the ICY metadata block for title and the extended
// fields, sorted by name, as RSAS 1.0.8 sends it: a length byte, then
// StreamTitle='title'; and, when there are fields, StreamUrl='artwork
// URL'; if artwork_url is set and json='...'; holding every field and
// the song as compact JSON with sorted keys, padded with zero bytes.
// Values are not escaped, apart from "';", which ends a field in
// players and becomes "’;". When the fields would take the block past
// maxBlockData, json is left out, then StreamUrl; StreamTitle, at most
// MaxTitle bytes before that change, always fits. leftOut names the
// fields left out.
func encode(title string, fields []Field) (data []byte, leftOut []string) {
	parts := []string{icyField("StreamTitle", title)}
	if len(fields) > 0 {
		if i := slices.IndexFunc(fields, func(f Field) bool { return f.Name == FieldArtworkURL }); i >= 0 {
			parts = append(parts, icyField(icyStreamURL, fields[i].Value))
		}
		if js, ok := fieldsJSON(title, fields); ok {
			parts = append(parts, icyField(icyJSON, js))
		} else {
			leftOut = append(leftOut, icyJSON)
		}
	}
	for {
		size := 0
		for _, p := range parts {
			size += len(p)
		}
		if size <= maxBlockData || len(parts) == 1 {
			break
		}
		last := parts[len(parts)-1]
		name, _, _ := strings.Cut(last, "=")
		leftOut = append(leftOut, name)
		parts = parts[:len(parts)-1]
	}
	field := strings.Join(parts, "")
	units := (len(field) + blockUnit - 1) / blockUnit
	data = make([]byte, 1+units*blockUnit)
	data[0] = byte(units) //nolint:gosec // At most maxBlockData bytes of fields: 255 units; StreamTitle alone takes at most 2*MaxTitle+15 bytes, 130 units.
	copy(data[1:], field)
	return data, leftOut
}

// icyField returns name='value'; with "';" in value changed to "’;".
func icyField(name, value string) string {
	return name + "='" + strings.ReplaceAll(value, "';", "’;") + "';"
}

// fieldsJSON returns the fields and the song, under song when it is not
// empty, as compact JSON with sorted keys and without HTML escaping, as
// RSAS sends its json field. It reports false if they cannot be encoded.
func fieldsJSON(song string, fields []Field) (string, bool) {
	all := make(map[string]string, len(fields)+1)
	for _, f := range fields {
		all[f.Name] = f.Value
	}
	if song != "" {
		all[FieldSong] = song
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(all); err != nil {
		return "", false
	}
	return strings.TrimSuffix(buf.String(), "\n"), true
}

// LogAttrs returns the attributes that describe b in a log line: its
// song, the number of its other fields, and the ICY fields left out of
// its block, when any.
func (b *Block) LogAttrs() []any {
	attrs := []any{"title", b.title, "fields", len(b.fields)}
	if len(b.leftOut) > 0 {
		attrs = append(attrs, "icy_left_out", strings.Join(b.leftOut, ","))
	}
	return attrs
}

// LeftOut returns the names of the ICY fields left out of the block
// because they did not fit, json first, or nil. The block's other
// readers, such as GET /{mount}/metadata, still have every field.
func (b *Block) LeftOut() []string { return b.leftOut }

// Clean returns title as NewBlock stores it, without the apostrophe
// change: valid UTF-8, at most MaxTitle bytes, with control characters
// turned into spaces and without the bidirectional embedding, override
// and isolate controls, which could make a title display reversed or
// spill its direction into the text around it. The left-to-right and
// right-to-left marks and the zero-width joiners stay, since real titles
// need them.
func Clean(title string) string {
	title = strings.ToValidUTF8(title, "�")
	title = strings.Map(func(r rune) rune {
		switch {
		case r < 0x20 || r == 0x7F || r >= 0x80 && r < 0xA0:
			return ' '
		case r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069:
			return -1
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
