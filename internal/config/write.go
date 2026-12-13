// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package config

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// TOMLValue writes v, a string, an int, a bool, a []string or a
// time.Duration, as the value of a key in a TOML document. A value of
// any other type is written as a string.
func TOMLValue(v any) string {
	switch v := v.(type) {
	case string:
		return quoteTOML(v)
	case int:
		return strconv.Itoa(v)
	case bool:
		return strconv.FormatBool(v)
	case time.Duration:
		text, err := Duration(v).MarshalText()
		if err != nil {
			return quoteTOML(v.String())
		}
		return quoteTOML(string(text))
	case []string:
		parts := make([]string, len(v))
		for i, s := range v {
			parts[i] = quoteTOML(s)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	}
	return quoteTOML(fmt.Sprint(v))
}

// quoteTOML returns s as a TOML basic string.
func quoteTOML(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r == utf8.RuneError:
			b.WriteString(`�`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\u%04X`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}
