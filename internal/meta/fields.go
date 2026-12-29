// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package meta

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Limits on extended metadata.
const (
	// MaxFields is the most extended fields one update may hold.
	MaxFields = 32
	// MaxName is the longest field name, in bytes, once normalised.
	MaxName = 64
	// MaxValue is the longest field value, in bytes of UTF-8; longer
	// values are cut like a title.
	MaxValue = MaxTitle
	// MaxFieldBytes is the most bytes an update's fields may take as
	// sent: the json parameter, or the names and values of a POST.
	MaxFieldBytes = 16 << 10
)

// Names of fields with a meaning of their own.
const (
	FieldSong       = "song"
	FieldArtist     = "artist"
	FieldTitle      = "title"
	FieldArtworkURL = "artwork_url"
	FieldDuration   = "duration"
)

// Field is one extended metadata field: a normalised name and a clean
// value.
type Field struct {
	Name, Value string
}

// NormalizeName returns name in the form Skywave stores field names in:
// snake case, so that "ArtworkUrl", "artwork-url" and "ARTWORK_URL" all
// become "artwork_url". Letters are lowercased, a capital that starts a
// word in camel case starts a new word, and hyphens, spaces, dots and
// underscores separate words. It reports false when the result is empty,
// longer than MaxName bytes, or holds anything but a to z, 0 to 9 and
// underscores.
func NormalizeName(name string) (string, bool) {
	runes := []rune(name)
	var b strings.Builder
	sep := false
	for i, r := range runes {
		switch {
		case r == '-' || r == ' ' || r == '.' || r == '_':
			sep = b.Len() > 0
			continue
		case unicode.IsUpper(r):
			prevLower := i > 0 && (unicode.IsLower(runes[i-1]) || unicode.IsDigit(runes[i-1]))
			nextLower := i+1 < len(runes) && unicode.IsLower(runes[i+1])
			prevUpper := i > 0 && unicode.IsUpper(runes[i-1])
			if b.Len() > 0 && (prevLower || prevUpper && nextLower) {
				sep = true
			}
			r = unicode.ToLower(r)
		}
		if !nameChar(r) {
			return "", false
		}
		if sep {
			b.WriteByte('_')
			sep = false
		}
		b.WriteRune(r)
	}
	out := b.String()
	if out == "" || len(out) > MaxName {
		return "", false
	}
	return out, true
}

// nameChar reports whether r may appear in a normalised field name.
func nameChar(r rune) bool { return r >= 'a' && r <= 'z' || r >= '0' && r <= '9' }

// Fields collects the fields of one update, normalising names and
// cleaning values. A later field with the same normalised name replaces
// an earlier one. The zero Fields is empty and ready to use.
type Fields struct {
	list []Field
	// artwork says why the update's artwork was left out, or is nil.
	artwork error
}

// Set adds the field name with value, or replaces it, and returns an
// error saying why the field was refused: a name that does not
// normalise, or one field too many. An artwork_url that CheckArtworkURL
// refuses is left out instead, for the reason that LeftOutArtwork then
// gives, so that a bad image does not cost listeners the title. Every
// update a client sends goes through Set, so players that show the
// artwork_url, through StreamUrl or an HLS ID3 frame, only ever get an
// http or https address.
func (f *Fields) Set(name, value string) error {
	n, ok := NormalizeName(name)
	if !ok {
		return fmt.Errorf("the field name %q is not usable: names must be 1 to %d letters, digits, hyphens or underscores", truncate(name, MaxName), MaxName)
	}
	if n == FieldArtworkURL {
		// The whole address is checked, since one that was cut leads
		// nowhere.
		if value = strings.TrimSpace(value); value != "" {
			if err := CheckArtworkURL(value); err != nil {
				f.LeaveOutArtwork(err)
				return nil
			}
		}
	}
	return f.set(n, Clean(value))
}

// LeaveOutArtwork records err as the reason why artwork that the update
// carries is left out of f.
func (f *Fields) LeaveOutArtwork(err error) { f.artwork = err }

// LeftOutArtwork returns why artwork that the update carries was left
// out of f, or nil when none was.
func (f *Fields) LeftOutArtwork() error { return f.artwork }

// SetStoredArtwork sets the artwork_url field to address, the address of
// cover art Skywave stored, which is a path on Skywave's own server
// unless server.public_url is set.
func (f *Fields) SetStoredArtwork(address string) error {
	if err := f.set(FieldArtworkURL, Clean(address)); err != nil {
		return err
	}
	f.artwork = nil // Whatever address the update named, this one replaces it.
	return nil
}

// set adds the field n, normalised, with value, cleaned, or replaces it.
func (f *Fields) set(n, value string) error {
	if i := slices.IndexFunc(f.list, func(x Field) bool { return x.Name == n }); i >= 0 {
		f.list[i].Value = value
		return nil
	}
	if len(f.list) == MaxFields {
		return fmt.Errorf("the update has more than %d fields", MaxFields)
	}
	f.list = append(f.list, Field{Name: n, Value: value})
	return nil
}

// Delete removes the field name, given normalised, if present.
func (f *Fields) Delete(name string) {
	f.list = slices.DeleteFunc(f.list, func(x Field) bool { return x.Name == name })
}

// Get returns the value of the field name, given normalised, and
// whether it is present.
func (f *Fields) Get(name string) (string, bool) {
	for _, x := range f.list {
		if x.Name == name {
			return x.Value, true
		}
	}
	return "", false
}

// Len returns the number of fields.
func (f *Fields) Len() int { return len(f.list) }

// Song returns the display string for the fields: the song field when
// present and not empty, otherwise "Artist - Title" or whichever of the
// two is present. It reports false when none of them is.
func (f *Fields) Song() (string, bool) {
	if s, ok := f.Get(FieldSong); ok && s != "" {
		return s, true
	}
	artist, _ := f.Get(FieldArtist)
	title, _ := f.Get(FieldTitle)
	switch {
	case artist != "" && title != "":
		return artist + " - " + title, true
	case artist != "":
		return artist, true
	case title != "":
		return title, true
	}
	return "", false
}

// ErrTooLarge reports fields larger than MaxFieldBytes as sent.
var ErrTooLarge = fmt.Errorf("the fields take more than %d bytes", MaxFieldBytes)

// ParseJSON adds to f the fields of data, a JSON object such as the json
// parameter of /admin/metadata carries. String values are kept, numbers
// and booleans become their JSON text, and null removes the field. It
// returns an error saying what is wrong when data is larger than
// MaxFieldBytes, is not a single JSON object, holds a nested object or
// array, or holds a field f refuses. f is left as it was on error.
func ParseJSON(f *Fields, data []byte) error { return parseJSON(f, data, "") }

// ParseEntryJSON is ParseJSON for the json field of an ICY block that
// NewEntry made here or on another server. It leaves the song out, which
// the block's StreamTitle gives as well: NewEntry adds it to an update's
// fields, so that it does not count toward MaxFields.
func ParseEntryJSON(f *Fields, data []byte) error { return parseJSON(f, data, FieldSong) }

// parseJSON is ParseJSON, leaving out the field skip, given normalised,
// unless skip is empty.
func parseJSON(f *Fields, data []byte, skip string) error {
	if len(data) > MaxFieldBytes {
		return ErrTooLarge
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil || obj == nil {
		return errors.New("the JSON is not an object of fields")
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("the JSON has more after its object")
	}
	// Apply in a stable order, so that two names that normalise alike
	// resolve the same way every time.
	names := make([]string, 0, len(obj))
	for name := range obj {
		names = append(names, name)
	}
	slices.Sort(names)
	next := Fields{list: slices.Clone(f.list), artwork: f.artwork}
	for _, name := range names {
		if n, ok := NormalizeName(name); ok && n == skip {
			continue
		}
		var value string
		switch v := obj[name].(type) {
		case nil:
			n, ok := NormalizeName(name)
			if !ok {
				return fmt.Errorf("the field name %q is not usable", truncate(name, MaxName))
			}
			next.Delete(n)
			continue
		case string:
			value = v
		case json.Number:
			value = v.String()
		case bool:
			value = fmt.Sprint(v)
		default:
			return fmt.Errorf("the field %q holds an object or a list; fields must be strings, numbers or booleans", truncate(name, MaxName))
		}
		if err := next.Set(name, value); err != nil {
			return err
		}
	}
	*f = next
	return nil
}

// CheckArtworkURL returns an error when s is not an absolute http or
// https URL with a host, as the url parameter of /admin/metadata must
// be.
func CheckArtworkURL(s string) error {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("the artwork URL must be an absolute http or https URL")
	}
	if len(s) > MaxValue {
		return fmt.Errorf("the artwork URL is longer than %d bytes", MaxValue)
	}
	return nil
}

// truncate cuts s to at most n bytes at a character boundary, for
// quoting untrusted names in messages.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}
