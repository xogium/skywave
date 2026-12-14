// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package icecastxml

import (
	"strings"
	"unicode"

	"github.com/xogium/skywave/internal/config"
)

// table is one TOML table of the output, written in the order it was
// made: its notes as comments, its header, then its keys.
type table struct {
	header string
	notes  []string
	keys   []keyValue
}

// keyValue is one key of a table. val is a string, an int, a bool, a
// []string or a time.Duration. line is the line of the input it comes
// from, or 0 when it does not come from one line.
type keyValue struct {
	key  string
	val  any
	line int
}

// set adds key to t, or replaces its value.
func (t *table) set(key string, val any) { t.put(keyValue{key: key, val: val}) }

// setAt adds key to t, or replaces its value, recording the line of the
// input it comes from.
func (t *table) setAt(key string, val any, line int) {
	t.put(keyValue{key: key, val: val, line: line})
}

// put adds kv to t, or replaces the key of the same name.
func (t *table) put(kv keyValue) {
	for i := range t.keys {
		if t.keys[i].key == kv.key {
			t.keys[i] = kv
			return
		}
	}
	t.keys = append(t.keys, kv)
}

// lookup returns the key of t named key.
func (t *table) lookup(key string) (keyValue, bool) {
	for _, kv := range t.keys {
		if kv.key == key {
			return kv, true
		}
	}
	return keyValue{}, false
}

// get returns the value of key in t.
func (t *table) get(key string) (any, bool) {
	for _, kv := range t.keys {
		if kv.key == key {
			return kv.val, true
		}
	}
	return nil, false
}

// note adds a comment above t.
func (t *table) note(text string) { t.notes = append(t.notes, text) }

// write appends t to b. A table with neither keys nor notes is left out;
// a table header that names a table of tables is always written, since
// its presence is what adds the entry.
func (t *table) write(b *strings.Builder) {
	array := strings.HasPrefix(t.header, "[[")
	if len(t.keys) == 0 && len(t.notes) == 0 && !array {
		return
	}
	b.WriteString("\n")
	for _, n := range t.notes {
		comment(b, n)
	}
	if len(t.keys) == 0 && !array {
		return
	}
	b.WriteString(t.header)
	b.WriteString("\n")
	for _, kv := range t.keys {
		b.WriteString(kv.key)
		b.WriteString(" = ")
		b.WriteString(config.TOMLValue(kv.val))
		b.WriteString("\n")
	}
}

// comment writes text as TOML comment lines, wrapped near 72 columns. A
// control character, which TOML forbids in a comment and which the text
// may quote from the XML, becomes U+FFFD.
func comment(b *strings.Builder, text string) {
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && !unicode.IsSpace(r) {
			return unicode.ReplacementChar
		}
		return r
	}, text)
	line := "#"
	for word := range strings.FieldsSeq(text) {
		if len(line) > 1 && len(line)+1+len(word) > 72 {
			b.WriteString(line)
			b.WriteString("\n")
			line = "#"
		}
		line += " " + word
	}
	b.WriteString(line)
	b.WriteString("\n")
}
