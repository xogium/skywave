// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package codec

import (
	"fmt"
	"strconv"
	"strings"
)

// A stream's key describes the parameters that a stream following it,
// for the same listeners, must share with it. It is a list of fields
// separated by spaces, each written name=value, such as
// "codec=opus channels=2 mapping_family=0". A field without "=" is
// named "type"; a key that is only a content type is one such field.
//
// Fields must have the same value in both keys, except those whose name
// starts with "max_": those give a largest size a decoder may have
// prepared for, so the following stream's value must not be larger, and
// 0 means the value is unknown and is not compared.

// Mismatch is a field in which a stream cannot follow another.
type Mismatch struct {
	// Field is the field's name.
	Field string
	// Running and Next are its values in the running stream and in the
	// one that would follow it; "none" when a key lacks the field.
	Running, Next string
}

// String describes the mismatch in words.
func (m Mismatch) String() string {
	name := strings.ReplaceAll(m.Field, "_", " ")
	if strings.HasPrefix(m.Field, "max_") {
		return fmt.Sprintf("%s %s, larger than the %s the listeners' decoders were set up for", name, m.Next, m.Running)
	}
	return fmt.Sprintf("%s %s instead of %s", name, m.Next, m.Running)
}

// Mismatches returns the fields in which a stream with the key next
// cannot follow one with the key running for the same listeners, in the
// order of running's fields, then of the fields only next has; nil
// means it can.
func Mismatches(running, next string) []Mismatch {
	if running == next {
		return nil
	}
	r, rOrder := fields(running)
	n, nOrder := fields(next)
	var out []Mismatch
	for _, name := range rOrder {
		rv := r[name]
		nv, ok := n[name]
		switch {
		case !ok:
			out = append(out, Mismatch{Field: name, Running: rv, Next: "none"})
		case strings.HasPrefix(name, "max_"):
			rn, err1 := strconv.ParseUint(rv, 10, 64)
			nn, err2 := strconv.ParseUint(nv, 10, 64)
			if err1 != nil || err2 != nil {
				if rv != nv {
					out = append(out, Mismatch{Field: name, Running: rv, Next: nv})
				}
			} else if rn != 0 && nn != 0 && nn > rn {
				out = append(out, Mismatch{Field: name, Running: rv, Next: nv})
			}
		case rv != nv:
			out = append(out, Mismatch{Field: name, Running: rv, Next: nv})
		}
	}
	for _, name := range nOrder {
		if _, ok := r[name]; !ok {
			out = append(out, Mismatch{Field: name, Running: "none", Next: n[name]})
		}
	}
	return out
}

// Merge returns the key of a stream with the key running whose source
// has gone on with the parameters next: those of next, but of each
// "max_" field the larger value, since the decoders of listeners that
// joined earlier were set up for it and those of later ones are, as the
// setup data they get says. A maximum either key gives as 0, unknown,
// stays unknown.
func Merge(running, next string) string {
	if running == next {
		return next
	}
	r, _ := fields(running)
	n, order := fields(next)
	parts := make([]string, len(order))
	for i, name := range order {
		value := n[name]
		if name == "type" && !strings.Contains(next, "type=") {
			parts[i] = value
			continue
		}
		if strings.HasPrefix(name, "max_") {
			rn, err1 := strconv.ParseUint(r[name], 10, 64)
			nn, err2 := strconv.ParseUint(value, 10, 64)
			if err1 == nil && err2 == nil && nn != 0 && (rn == 0 || rn > nn) {
				value = r[name]
			}
		}
		parts[i] = name + "=" + value
	}
	return strings.Join(parts, " ")
}

// Maximum returns the value of the key's field name, one that starts
// with "max_", and false when the key has none.
func Maximum(key, name string) (int, bool) {
	f, _ := fields(key)
	n, err := strconv.Atoi(f[name])
	return n, err == nil && n >= 0
}

// Describe joins the descriptions of mismatches with semicolons.
func Describe(mismatches []Mismatch) string {
	parts := make([]string, len(mismatches))
	for i, m := range mismatches {
		parts[i] = m.String()
	}
	return strings.Join(parts, "; ")
}

// fields splits a key into its fields by name, and their names in order.
func fields(key string) (map[string]string, []string) {
	m := make(map[string]string)
	var order []string
	for f := range strings.FieldsSeq(key) {
		name, value, ok := strings.Cut(f, "=")
		if !ok {
			name, value = "type", f
		}
		if _, dup := m[name]; !dup {
			order = append(order, name)
		}
		m[name] = value
	}
	return m, order
}

// Audio returns the sample rate in Hz and the number of channels a key
// gives, each 0 when the key does not say. An Opus stream decodes at
// 48000 Hz (RFC 7845 section 5.1), and an AAC channel configuration of
// 7 is 8 channels (ISO/IEC 14496-3 table 1.19).
func Audio(key string) (sampleRate, channels int) {
	f, _ := fields(key)
	sampleRate, _ = strconv.Atoi(f["sample_rate"])
	if f["codec"] == "opus" {
		sampleRate = 48000
	}
	channels, _ = strconv.Atoi(f["channels"])
	if c, err := strconv.Atoi(f["channel_configuration"]); err == nil && c >= 1 && c <= 7 {
		channels = c
		if c == 7 {
			channels = 8
		}
	}
	if sampleRate < 0 {
		sampleRate = 0
	}
	if channels < 0 {
		channels = 0
	}
	return sampleRate, channels
}
