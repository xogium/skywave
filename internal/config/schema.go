// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package config

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// Kind is the kind of value a configuration key takes.
type Kind int

// The kinds of value.
const (
	// KindString is a string.
	KindString Kind = iota
	// KindDuration is a string holding a duration, such as "10s".
	KindDuration
	// KindInt is an integer.
	KindInt
	// KindBool is true or false.
	KindBool
	// KindList is a list of strings.
	KindList
	// KindTable is a table of strings.
	KindTable
)

// Key describes one configuration key.
type Key struct {
	// Path is the dotted key, such as server.listen.
	Path string
	// Type describes the expected value in words, such as
	// "a list of strings".
	Type string
	// Kind is the kind of value Type describes.
	Kind Kind
	// Default is the default value written in TOML syntax, such as
	// ["0.0.0.0:8000", "[::]:8000"] or "10s". It is empty for a
	// required key.
	Default string
	// Required reports that the key has no default and must be given.
	Required bool
	// Array is the name of the array of tables the key belongs to, such
	// as "mount", or empty for a key outside any array.
	Array string
	// Inherits names the key whose value this key takes when it is left
	// out, such as mount_defaults.buffer_size for mount.buffer_size. It
	// is empty for keys with a fixed default.
	Inherits string
	// field is the index path of the key's struct field: in Config, or
	// in the element type when Array is set.
	field []int
	// array is the index path of the array's slice field in Config.
	array []int
}

// Keys returns every configuration key in schema order.
func Keys() []Key {
	var keys []Key
	walk(reflect.TypeFor[Config](), nil, nil, nil, &keys)
	cfg := Defaults()
	defaults := reflect.ValueOf(cfg)
	topLevel := make(map[string]bool, len(keys))
	for _, k := range keys {
		if k.Array == "" {
			topLevel[k.Path] = true
		}
	}
	for i := range keys {
		k := &keys[i]
		if k.Array != "" {
			// A key of an array of tables inherits the key of the same
			// name in the table its tables start from, if there is one.
			name := strings.TrimPrefix(k.Path, k.Array+".")
			if from := inheritedFrom(k.Array); from != "" && topLevel[from+"."+name] {
				k.Inherits = from + "." + name
			} else if !k.Required {
				k.Default = formatTOML(reflect.ValueOf(elementDefaults(&cfg, k.Array)).FieldByIndex(k.field).Interface())
			}
			continue
		}
		if !k.Required {
			k.Default = formatTOML(defaults.FieldByIndex(k.field).Interface())
		}
	}
	return keys
}

// LeftOut returns the value the key has in cfg when the file does not set
// it: the value it inherits from another table of cfg, or its default.
// It is a string, a Duration, an int, a bool, a []string or a
// map[string]string.
func (k Key) LeftOut(cfg *Config) any {
	if k.Array != "" {
		return reflect.ValueOf(elementDefaults(cfg, k.Array)).FieldByIndex(k.field).Interface()
	}
	return reflect.ValueOf(Defaults()).FieldByIndex(k.field).Interface()
}

// inheritedFrom names the table whose values the tables of the named
// array start from, or returns an empty string.
func inheritedFrom(array string) string {
	if array == "mount" {
		return "mount_defaults"
	}
	return ""
}

// elementDefaults returns the starting value of one table of the named
// array, given the configuration assigned so far.
func elementDefaults(cfg *Config, array string) any {
	switch array {
	case "mount":
		return Mount{MountSettings: cfg.MountDefaults}
	case "server.listener":
		return Listener{}
	case "server.srt":
		return SRT{Latency: Duration(DefaultSRTLatency)}
	case "tls.certificate":
		return Certificate{}
	case "event_webhook":
		return EventWebhook{}
	}
	panic("config: no defaults for the array of tables " + array)
}

// walk appends the keys of struct type t to keys. array and arrayIndex
// describe the enclosing array of tables, if any.
func walk(t reflect.Type, prefix []string, index []int, array *Key, keys *[]Key) {
	for i := range t.NumField() {
		f := t.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("toml"), ",")
		if name == "-" || name == "" && !f.Anonymous {
			continue
		}
		path := append(append([]string{}, prefix...), name)
		idx := append(append([]int{}, index...), i)
		if name == "" && f.Anonymous && f.Type.Kind() == reflect.Struct {
			// An embedded struct's keys belong to the enclosing table.
			walk(f.Type, prefix, idx, array, keys)
			continue
		}
		switch {
		case f.Type.Kind() == reflect.Struct && f.Type != reflect.TypeFor[Duration]():
			walk(f.Type, path, idx, array, keys)
			continue
		case f.Type.Kind() == reflect.Slice && f.Type.Elem().Kind() == reflect.Struct && array == nil:
			// An array of tables: its keys are relative to one element.
			walk(f.Type.Elem(), path, nil, &Key{Array: strings.Join(path, "."), array: idx}, keys)
			continue
		}
		// required:"true" makes a key required wherever it appears;
		// required:"table" only outside an array of tables, whose
		// tables inherit the key's value.
		req := f.Tag.Get("required")
		k := Key{Path: strings.Join(path, "."), Type: describe(f.Type), Kind: kindOf(f.Type), Required: req == "true" || req == "table" && array == nil, field: idx}
		if array != nil {
			k.Array, k.array = array.Array, array.array
		}
		*keys = append(*keys, k)
	}
}

// kindOf returns the kind of value a Go field type holds.
func kindOf(t reflect.Type) Kind {
	switch {
	case t == reflect.TypeFor[Duration]():
		return KindDuration
	case t.Kind() == reflect.Int:
		return KindInt
	case t.Kind() == reflect.Bool:
		return KindBool
	case t.Kind() == reflect.Slice:
		return KindList
	case t.Kind() == reflect.Map:
		return KindTable
	}
	return KindString
}

// describe names a Go field type in configuration terms.
func describe(t reflect.Type) string {
	switch {
	case t == reflect.TypeFor[Duration]():
		return `a duration string such as "10s"`
	case t.Kind() == reflect.String:
		return "a string"
	case t.Kind() == reflect.Int:
		return "an integer"
	case t.Kind() == reflect.Bool:
		return "a boolean"
	case t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.String:
		return "a list of strings"
	case t.Kind() == reflect.Map && t.Key().Kind() == reflect.String && t.Elem().Kind() == reflect.String:
		return "a table of strings"
	}
	return "a value of type " + t.String()
}

// formatTOML writes a configuration value in TOML syntax.
func formatTOML(v any) string {
	switch v := v.(type) {
	case Duration:
		return strconv.Quote(v.Std().String())
	case string:
		return strconv.Quote(v)
	case []string:
		quoted := make([]string, len(v))
		for i, s := range v {
			quoted[i] = strconv.Quote(s)
		}
		return "[" + strings.Join(quoted, ", ") + "]"
	case map[string]string:
		if len(v) == 0 {
			return "{}"
		}
		pairs := make([]string, 0, len(v))
		for _, k := range slices.Sorted(maps.Keys(v)) {
			pairs = append(pairs, strconv.Quote(k)+" = "+strconv.Quote(v[k]))
		}
		return "{ " + strings.Join(pairs, ", ") + " }"
	default:
		return fmt.Sprint(v)
	}
}
