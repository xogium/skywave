// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package meta holds a mount's metadata and encodes it for listeners.
// In this version that is the stream title, sent to HTTP listeners in
// ICY metadata blocks.
package meta

import (
	"strings"
	"unicode/utf8"
)

// MaxTitle is the longest title accepted, in bytes of UTF-8.
const MaxTitle = 1024

// blockUnit is the unit ICY block lengths are counted in: a block's
// first byte gives its length in units of 16 bytes.
const blockUnit = 16

// Block is an encoded ICY metadata block: a length byte, then the
// StreamTitle field padded with zero bytes. A block is encoded once per
// title change and shared, read-only, by every listener.
type Block struct {
	title string
	data  []byte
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

// Title returns the title the block carries.
func (b *Block) Title() string { return b.title }

// Bytes returns the encoded block, length byte included. The caller
// must not modify it.
func (b *Block) Bytes() []byte { return b.data }
