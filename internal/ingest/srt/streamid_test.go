// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package srt

import (
	"strings"
	"testing"
)

func TestParseStreamID(t *testing.T) {
	tests := []struct {
		in   string
		want StreamID
	}{
		{"/live", StreamID{Path: "/live"}},
		{"live", StreamID{Path: "/live"}},
		{"/radio/main.mp3", StreamID{Path: "/radio/main.mp3"}},
		{"#!::r=/live", StreamID{Path: "/live"}},
		{"#!::r=live,m=publish", StreamID{Path: "/live"}},
		{"#!::m=publish,r=/live,u=studio", StreamID{Path: "/live", User: "studio"}},
		{"#!::r=/live,t=stream,h=example.com,s=abc,x-custom=1", StreamID{Path: "/live"}},
	}
	for _, tt := range tests {
		got, err := ParseStreamID(tt.in)
		if err != nil || got != tt.want {
			t.Errorf("ParseStreamID(%q) = %+v, %v; want %+v", tt.in, got, err, tt.want)
		}
	}
}

func TestParseStreamIDRefuses(t *testing.T) {
	for _, in := range []string{
		"",
		"/" + strings.Repeat("a", MaxStreamIDBytes),
		"#!::",
		"#!::m=publish",
		"#!::r=",
		"#!::r=/live,m=request",
		"#!::r=/live,m=bidirectional",
		"#!::r=/live,t=file",
		"#!::r=/live,r=/other",
		"#!::r=/live,junk",
		"#!:{\"r\":\"/live\"}",
		"#!r=/live",
	} {
		if got, err := ParseStreamID(in); err == nil {
			t.Errorf("ParseStreamID(%q) = %+v, want an error", in, got)
		}
	}
}

// FuzzParseStreamID checks that ParseStreamID never panics and that what
// it accepts names a path starting with a slash; whether a mount may
// have that path is checked when the mount is looked up.
func FuzzParseStreamID(f *testing.F) {
	for _, s := range []string{"/live", "live", "#!::r=/live,m=publish,u=a", "#!::r=", "#!::,,=", "#!:{}"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		id, err := ParseStreamID(s)
		if err != nil {
			if id != (StreamID{}) {
				t.Fatalf("ParseStreamID(%q) returned %+v with an error", s, id)
			}
			return
		}
		if !strings.HasPrefix(id.Path, "/") {
			t.Fatalf("ParseStreamID(%q) returned the path %q", s, id.Path)
		}
		if len(s) > MaxStreamIDBytes {
			t.Fatalf("ParseStreamID accepted %d bytes", len(s))
		}
	})
}

// TestLoggedStreamID checks that only the values of the keys Skywave
// reads are logged.
func TestLoggedStreamID(t *testing.T) {
	for raw, want := range map[string]string{ //nolint:gosec // Made-up tokens, which the test checks are hidden.
		"/live":                                  "/live",
		"live":                                   "live",
		"#!::r=/live,m=publish,u=studio":         "#!::r=/live,m=publish,u=studio",
		"#!::r=/live,s=a-token,x=abc":            "#!::r=/live,s=hidden,x=hidden",
		"#!::r=/live,token-without-key,t=stream": "#!::r=/live,(hidden),t=stream",
		"#!::":                                   "#!::(hidden)",
	} {
		if got := LoggedStreamID(raw); got != want {
			t.Errorf("LoggedStreamID(%q) = %q, want %q", raw, got, want)
		}
	}
}
