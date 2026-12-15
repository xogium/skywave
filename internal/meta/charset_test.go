// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package meta

import (
	"testing"
	"unicode/utf8"
)

func TestWindows1252(t *testing.T) {
	for in, want := range map[string]string{
		"plain":                    "plain",
		"Caf\xe9":                  "Café",
		"\x80 \x93quoted\x94 \x99": "€ “quoted” ™",
		"\x81\x8d\x8f\x90\x9d":     "\u0081\u008d\u008f\u0090\u009d",
		"\xff":                     "ÿ",
	} {
		if got := Windows1252(in); got != want {
			t.Errorf("Windows1252(%q) = %q, want %q", in, got, want)
		}
	}
}

func FuzzWindows1252(f *testing.F) {
	f.Add("Caf\xe9")
	f.Add("\x80\x9f")
	f.Fuzz(func(t *testing.T, in string) {
		out := Windows1252(in)
		if !utf8.ValidString(out) || utf8.RuneCountInString(out) != len(in) {
			t.Errorf("Windows1252(%q) = %q, not one valid character per byte", in, out)
		}
	})
}
