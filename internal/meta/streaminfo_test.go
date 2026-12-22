// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package meta

import (
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"
)

func headerGetter(pairs ...string) func(string) string {
	h := http.Header{}
	for i := 0; i+1 < len(pairs); i += 2 {
		h.Set(pairs[i], pairs[i+1])
	}
	return h.Get
}

func TestParseStreamHeaders(t *testing.T) {
	for _, tt := range []struct {
		name  string
		pairs []string
		want  StreamInfo
	}{
		{
			name: "icecast source",
			pairs: []string{"Ice-Name", " Example FM ", "ice-description", "Music\r\nSet-Cookie: x", "ice-genre", "Jazz",
				"ice-url", "https://example.com/", "ice-public", "true", "ice-audio-info", "ice-samplerate=44100;ice-bitrate=128;ice-channels=2"},
			want: StreamInfo{Name: "Example FM", Description: "Music  Set-Cookie: x", Genre: "Jazz", URL: "https://example.com/",
				Public: "1", Bitrate: 128, SampleRate: 44100, Channels: 2},
		},
		{
			name:  "shoutcast source",
			pairs: []string{"icy-name", "Example", "icy-genre", "Rock", "icy-url", "http://example.net", "icy-pub", "0", "icy-br", "96"},
			want:  StreamInfo{Name: "Example", Genre: "Rock", URL: "http://example.net", Public: "0", Bitrate: 96},
		},
		{
			name:  "ice before icy",
			pairs: []string{"ice-name", "Ice", "icy-name", "Icy", "ice-bitrate", "64", "icy-br", "32"},
			want:  StreamInfo{Name: "Ice", Bitrate: 64},
		},
		{
			name:  "declared bitrate before audio info",
			pairs: []string{"icy-br", "192", "ice-audio-info", "channels=1;samplerate=22050;bitrate=64"},
			want:  StreamInfo{Bitrate: 192, SampleRate: 22050, Channels: 1},
		},
		{
			name:  "server icy headers",
			pairs: []string{"icy-samplerate", "48000", "icy-channels", "2"},
			want:  StreamInfo{SampleRate: 48000, Channels: 2},
		},
		{
			name:  "nonsense numbers",
			pairs: []string{"icy-br", "128kbps", "ice-public", "maybe", "ice-audio-info", "bitrate=-1;samplerate=99999999;channels=0;quality=5;junk"},
			want:  StreamInfo{},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := ParseStreamHeaders(headerGetter(tt.pairs...)); got != tt.want {
				t.Errorf("ParseStreamHeaders = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestCleanInfoLimit(t *testing.T) {
	got := CleanInfo(strings.Repeat("é", MaxInfoField))
	if len(got) > MaxInfoField || !utf8.ValidString(got) {
		t.Errorf("CleanInfo kept %d bytes, valid UTF-8 %v; want at most %d bytes of valid UTF-8", len(got), utf8.ValidString(got), MaxInfoField)
	}
}

func TestOverride(t *testing.T) {
	base := StreamInfo{Name: "Source", Genre: "Rock", Public: "1", Bitrate: 128, SampleRate: 44100, Channels: 2}
	got := base.Override(StreamInfo{Name: "Configured", Public: "0", Bitrate: 96})
	want := StreamInfo{Name: "Configured", Genre: "Rock", Public: "0", Bitrate: 96, SampleRate: 44100, Channels: 2}
	if got != want {
		t.Errorf("Override = %+v, want %+v", got, want)
	}
}

func TestAudioInfo(t *testing.T) {
	for _, tt := range []struct {
		info StreamInfo
		want string
	}{
		{StreamInfo{Channels: 2, SampleRate: 44100, Bitrate: 192}, "channels=2;samplerate=44100;bitrate=192"},
		{StreamInfo{SampleRate: 48000}, "samplerate=48000"},
		{StreamInfo{}, ""},
	} {
		if got := tt.info.AudioInfo(); got != tt.want {
			t.Errorf("AudioInfo of %+v = %q, want %q", tt.info, got, tt.want)
		}
	}
}

// FuzzParseStreamHeaders checks that header values from a source never
// make the parser panic, and that every text it keeps is safe to write
// into a response header.
func FuzzParseStreamHeaders(f *testing.F) {
	f.Add("Example FM", "ice-samplerate=44100;ice-bitrate=128;ice-channels=2", "1", "128")
	f.Add("a\r\nb", "channels=2;;=;bitrate", "yes", "-5")
	f.Add("\xff\xfe\u202e", "samplerate=9999999999999999999999", "", "00128")
	f.Fuzz(func(t *testing.T, text, audio, public, bitrate string) {
		info := ParseStreamHeaders(headerGetter("ice-name", text, "icy-genre", text, "ice-description", text, "icy-url", text,
			"ice-audio-info", audio, "ice-public", public, "icy-br", bitrate))
		for _, s := range []string{info.Name, info.Description, info.Genre, info.URL, info.Public, info.AudioInfo()} {
			if len(s) > MaxInfoField || !utf8.ValidString(s) {
				t.Fatalf("kept %q: longer than %d bytes or not UTF-8", s, MaxInfoField)
			}
			for _, r := range s {
				if r < 0x20 || r == 0x7f {
					t.Fatalf("kept %q, which holds a control character", s)
				}
			}
		}
		if info.Bitrate < 0 || info.SampleRate < 0 || info.Channels < 0 {
			t.Fatalf("negative number in %+v", info)
		}
	})
}

// TestParseStreamHeadersCharset checks that names which are not UTF-8 are
// read as windows-1252, like titles.
func TestParseStreamHeadersCharset(t *testing.T) {
	info := ParseStreamHeaders(headerGetter("ice-name", "Radio Montr\xe9al", "icy-genre", "Vari\xe9t\xe9s", "ice-description", "Déjà vu"))
	if info.Name != "Radio Montréal" || info.Genre != "Variétés" || info.Description != "Déjà vu" {
		t.Errorf("the headers were read as %q, %q and %q", info.Name, info.Genre, info.Description)
	}
}
