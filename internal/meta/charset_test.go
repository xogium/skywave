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

func TestText(t *testing.T) {
	for in, want := range map[string]string{
		"plain":            "plain",
		"Café":             "Café",
		"Caf\xe9":          "Café",
		"Caf\xe9 cr\xe8me": "Café crème",
		"Café cr\xc3":      "Café cr",
		"Песня\xd0":        "Песня",
		"歌\xe6\xad":        "歌",
		"plain\xc3":        "plainÃ",
		"Café \xc3 x":      "CafÃ© Ã x",
		"\xe9":             "é",
		"":                 "",
	} {
		if got := Text(in); got != want {
			t.Errorf("Text(%q) = %q, want %q", in, got, want)
		}
	}
}

// FuzzText checks that Text always returns valid UTF-8 and leaves valid
// text as it is.
func FuzzText(f *testing.F) {
	for _, s := range []string{"plain", "Café", "Caf\xe9", "Café cr\xc3", "歌\xe6\xad", "\xf0\x9f\x8e"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got := Text(s)
		if !utf8.ValidString(got) || utf8.ValidString(s) && got != s {
			t.Fatalf("Text(%q) = %q", s, got)
		}
	})
}
