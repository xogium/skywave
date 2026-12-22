// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package meta

import (
	"strings"
	"unicode/utf8"
)

// cp1252High maps the bytes 0x80 to 0x9F to their windows-1252
// characters, per the WHATWG index. The five bytes windows-1252 leaves
// undefined map to the C1 control with the same value. Every other byte
// is the Unicode character with the same value.
var cp1252High = [32]rune{
	'\u20AC', '\u0081', '\u201A', '\u0192', '\u201E', '\u2026', '\u2020', '\u2021',
	'\u02C6', '\u2030', '\u0160', '\u2039', '\u0152', '\u008D', '\u017D', '\u008F',
	'\u0090', '\u2018', '\u2019', '\u201C', '\u201D', '\u2022', '\u2013', '\u2014',
	'\u02DC', '\u2122', '\u0161', '\u203A', '\u0153', '\u009D', '\u017E', '\u0178',
}

// Windows1252 converts windows-1252 text to UTF-8. Older encoders send
// their system's code page, and text labeled Latin-1 is in practice
// windows-1252, as the WHATWG Encoding Standard reads the label.
func Windows1252(s string) string {
	var b strings.Builder
	b.Grow(len(s) * 2)
	for i := range len(s) {
		c := s[i]
		if c >= 0x80 && c <= 0x9F {
			b.WriteRune(cp1252High[c-0x80])
			continue
		}
		b.WriteRune(rune(c))
	}
	return b.String()
}

// Text returns s, text whose sender did not say or got wrong which
// character set it uses, as UTF-8: s itself when it is valid; s without
// its last character when that was cut in the middle, as by a sender that
// limits the bytes, and the rest holds others that show it is UTF-8; and
// otherwise s read as windows-1252.
func Text(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	for i := len(s) - 1; i >= max(0, len(s)-utf8.UTFMax); i-- {
		if !utf8.RuneStart(s[i]) {
			continue
		}
		rest := s[:i]
		if !utf8.FullRuneInString(s[i:]) && utf8.ValidString(rest) && utf8.RuneCountInString(rest) < len(rest) {
			return rest
		}
		break
	}
	return Windows1252(s)
}
