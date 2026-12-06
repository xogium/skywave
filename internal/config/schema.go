// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package config

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"
)

// Key describes one configuration key.
type Key struct {
	// Path is the dotted key, such as server.listen.
	Path string
	// Type describes the expected value in words, such as
	// "a list of strings".
	Type string
	// Default is the default value written in TOML syntax, such as
	// ["0.0.0.0:8000", "[::]:8000"] or "10s".
	Default string
	// field is the index path of the key's struct field in Config.
	field []int
}

// Keys returns every configuration key in schema order.
func Keys() []Key {
	var keys []Key
	walk(reflect.TypeFor[Config](), nil, nil, &keys)
	defaults := reflect.ValueOf(Defaults())
	for i := range keys {
		keys[i].Default = formatTOML(defaults.FieldByIndex(keys[i].field).Interface())
	}
	return keys
}

// walk appends the keys of struct type t to keys.
func walk(t reflect.Type, prefix []string, index []int, keys *[]Key) {
	for i := range t.NumField() {
		f := t.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("toml"), ",")
		if name == "" || name == "-" {
			continue
		}
		path := append(append([]string{}, prefix...), name)
		idx := append(append([]int{}, index...), i)
		if f.Type.Kind() == reflect.Struct && f.Type != reflect.TypeFor[Duration]() {
			walk(f.Type, path, idx, keys)
			continue
		}
		*keys = append(*keys, Key{Path: strings.Join(path, "."), Type: describe(f.Type), field: idx})
	}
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
	default:
		return fmt.Sprint(v)
	}
}
