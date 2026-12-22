// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package meta

import "bytes"

// ICYFields are the fields an ICY metadata block from another server
// carries that Skywave uses.
type ICYFields struct {
	// Title is StreamTitle's value.
	Title string
	// URL is StreamUrl's value, which RSAS and Skywave send as the
	// artwork URL.
	URL string
	// JSON is json's value, the extended fields RSAS and Skywave send as
	// a JSON object.
	JSON string
	// HasTitle, HasURL and HasJSON report which fields the block holds.
	HasTitle, HasURL, HasJSON bool
}

// ParseICY reads the fields of an ICY metadata block's data, the bytes
// after its length byte, padding included. A field is a name, "='", a
// value and "';", after which some servers put white space. Values are not
// escaped, so a value may itself hold "';": a field's value ends only at
// a "';" that ends the data, apart from padding and white space, or that
// a name and "='" follow. Fields Skywave does not
// use are skipped, and text that is not a field ends the parse. It never
// fails: a block without the fields gives none.
func ParseICY(data []byte) ICYFields {
	data = bytes.TrimRight(data, "\x00")
	var f ICYFields
	for len(data) > 0 {
		n := fieldName(data)
		if n == 0 || n+1 >= len(data) || data[n] != '=' || data[n+1] != '\'' {
			break
		}
		name := string(data[:n])
		rest := data[n+2:]
		end, next := valueEnd(rest)
		value := string(rest[:end])
		switch name {
		case "StreamTitle":
			f.Title, f.HasTitle = value, true
		case icyStreamURL:
			f.URL, f.HasURL = value, true
		case icyJSON:
			f.JSON, f.HasJSON = value, true
		}
		data = rest[next:]
	}
	return f
}

// fieldName returns the length of the field name data starts with:
// letters, digits and underscores.
func fieldName(data []byte) int {
	for i, c := range data {
		if !nameByte(c) {
			return i
		}
	}
	return len(data)
}

// nameByte reports whether c may appear in an ICY field name.
func nameByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_'
}

// valueEnd returns where the value that rest starts with ends, and where
// the next field starts: after the first "';" that ends rest or that a
// name and "='" follow, in both cases after any white space. A value without such an end runs to the end of
// rest, without a closing quote if it has one.
func valueEnd(rest []byte) (end, next int) {
	for i := 0; ; {
		j := bytes.Index(rest[i:], []byte("';"))
		if j < 0 {
			return len(bytes.TrimSuffix(rest, []byte("'"))), len(rest)
		}
		at := i + j
		after := bytes.TrimLeft(rest[at+2:], " \t\r\n")
		if len(after) == 0 {
			return at, len(rest)
		}
		if n := fieldName(after); n > 0 && n+1 < len(after) && after[n] == '=' && after[n+1] == '\'' {
			return at, len(rest) - len(after)
		}
		i = at + 1
	}
}
