// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package formats

import "testing"

func TestByContentType(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"audio/mpeg", "mpeg"},
		{"Audio/MPEG", "mpeg"},
		{"audio/mpeg; charset=binary", "mpeg"},
		{"audio/mp3", "mpeg"},
		{"audio/aac", "aac"},
		{"audio/aacp", "aac"},
		{"audio/x-aac", "aac"},
		{"application/ogg", "ogg"},
		{"audio/ogg; codecs=opus", "ogg"},
		{"audio/opus", "ogg"},
		{"audio/vorbis", "ogg"},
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
