// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package formats

import (
	"strings"
	"testing"
)

func TestByContentType(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"audio/mpeg", "mpeg"},
		{"Audio/MPEG", "mpeg"},
		{"audio/mpeg; charset=binary", "mpeg"},
		{"audio/mp3", "mpeg"},
		{"audio/x-mpeg", "mpeg"},
		{"audio/x-mp3", "mpeg"},
		{"audio/mpeg3", "mpeg"},
		{"audio/aac", "aac"},
		{"audio/aacp", "aac"},
		{"audio/x-aac", "aac"},
		{"application/ogg", "ogg"},
		{"audio/ogg; codecs=opus", "ogg"},
		{"audio/opus", "ogg"},
		{"audio/vorbis", "ogg"},
		{"audio/speex", "ogg"},
		{"application/x-ogg", "ogg"},
		{"audio/x-ogg", "ogg"},
		{"audio/flac", "flac"},
		{"audio/x-flac", "flac"},
		{"application/octet-stream", ""},
		{"", ""},
		{"audio/mpeg;;", "mpeg"},
	}
	for _, tt := range tests {
		f, ok := ByContentType(tt.in)
		if ok != (tt.want != "") || f.Name != tt.want {
			t.Errorf("ByContentType(%q) = %q, %v; want %q", tt.in, f.Name, ok, tt.want)
		}
	}
}

func TestStreamable(t *testing.T) {
	for ct, want := range map[string]bool{
		"audio/mpeg":                  true,
		"Audio/AAC":                   true,
		"audio/ogg; codecs=opus":      true,
		"video/webm":                  true,
		"application/ogg":             true,
		"application/x-ogg":           true,
		"application/octet-stream":    true,
		"text/html":                   false,
		"text/html; charset=utf-8":    false,
		"image/svg+xml":               false,
		"application/xhtml+xml":       false,
		"application/javascript":      false,
		"text/plain":                  false,
		"multipart/x-mixed-replace":   false,
		"audio":                       false,
		"":                            false,
		"audio/mpeg\r\nX-Injected: 1": false,
		"audio/mpeg; a=\"\x00\"":      false,
	} {
		if got := Streamable(ct); got != want {
			t.Errorf("Streamable(%q) = %v, want %v", ct, got, want)
		}
	}
}

// FuzzStreamable checks that Streamable never panics and never accepts
// a value that could not be sent on as a header.
func FuzzStreamable(f *testing.F) {
	for _, s := range []string{"audio/mpeg", "text/html", "audio/ogg; codecs=opus", "audio/mpeg\r\nX: 1", "video/", ""} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, ct string) {
		if Streamable(ct) && strings.ContainsAny(ct, "\r\n\x00") {
			t.Fatalf("Streamable accepted %q", ct)
		}
	})
}
