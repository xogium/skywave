// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package shoutcast

import (
	"bufio"
	"bytes"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/xogium/skywave/internal/meta"
)

func TestParseLogin(t *testing.T) {
	tests := []struct {
		line  string
		want  Login
		valid bool
	}{
		{line: "hackme", want: Login{Credentials: "hackme"}, valid: true},
		{line: "hackme:#2", want: Login{Credentials: "hackme", StreamID: 2}, valid: true},
		{line: "dj:hackme:#65535", want: Login{Credentials: "dj:hackme", StreamID: 65535}, valid: true},
		{line: "pass:#word", want: Login{Credentials: "pass:#word"}, valid: true},
		{line: "pass:#", want: Login{Credentials: "pass:#"}, valid: true},
		{line: "with\ttab", want: Login{Credentials: "with\ttab"}, valid: true},
		{line: "hackme:#0"},
		{line: "hackme:#65536"},
		{line: "hackme:#99999999999999999999999"},
		{line: ":#2"},
		{line: ""},
		{line: "nul\x00byte"},
		{line: "del\x7f"},
	}
	for _, tt := range tests {
		got, err := ParseLogin([]byte(tt.line))
		if (err == nil) != tt.valid || got != tt.want {
			t.Errorf("ParseLogin(%q) = %+v, %v; want %+v, valid %v", tt.line, got, err, tt.want, tt.valid)
		}
	}
}

func TestLoginSplit(t *testing.T) {
	tests := []struct{ credentials, user, wantUser, wantPassword string }{
		{"hackme", "source", "source", "hackme"},
		{"source:hackme", "source", "source", "hackme"},
		{"dj:hackme", "dj", "dj", "hackme"},
		// Not the mount's user name, so the whole line is the password.
		{"other:hackme", "source", "source", "other:hackme"},
		{"source:a:b", "source", "source", "a:b"},
	}
	for _, tt := range tests {
		user, password := Login{Credentials: tt.credentials}.Split(tt.user)
		if user != tt.wantUser || password != tt.wantPassword {
			t.Errorf("Split(%q, %q) = %q, %q; want %q, %q", tt.credentials, tt.user, user, password, tt.wantUser, tt.wantPassword)
		}
	}
}

func TestReadLine(t *testing.T) {
	br := bufio.NewReaderSize(iotest.OneByteReader(strings.NewReader("one\r\ntwo\nthree")), 16)
	for _, want := range []string{"one", "two"} {
		line, err := ReadLine(br, 64)
		if err != nil || string(line) != want {
			t.Fatalf("ReadLine = %q, %v; want %q", line, err, want)
		}
	}
	if _, err := ReadLine(br, 64); err == nil {
		t.Error("a line without an end was returned")
	}
	long := bufio.NewReaderSize(strings.NewReader(strings.Repeat("x", 100)+"\n"), 16)
	if _, err := ReadLine(long, 50); err == nil {
		t.Error("a line over the limit was returned")
	}
}

func TestReadHead(t *testing.T) {
	in := "icy-name: Test radio\r\nicy-genre:Jazz\r\nICY-URL: http://example.com\r\nicy-pub: 1\r\nicy-br: 128\r\nContent-Type: audio/aacp\r\nUSER-AGENT: encoder/1.0\r\nno colon here\r\n\r\nAUDIO"
	br := bufio.NewReader(strings.NewReader(in))
	head, err := ReadHead(br, 4096)
	if err != nil {
		t.Fatal(err)
	}
	info := meta.StreamInfo{Name: "Test radio", Genre: "Jazz", URL: "http://example.com", Public: "1", Bitrate: 128}
	if want := (Head{ContentType: "audio/aacp", UserAgent: "encoder/1.0", Info: info}); head != want {
		t.Errorf("ReadHead = %+v, want %+v", head, want)
	}
	if rest, _ := br.ReadString(0); rest != "AUDIO" {
		t.Errorf("after the headers the reader holds %q, want the stream", rest)
	}

	for name, in := range map[string]string{
		"too large":      strings.Repeat("icy-name: x\r\n", 50) + "\r\n",
		"too many lines": strings.Repeat("a:b\n", maxHeaderLines+1) + "\n",
		"control":        "icy-name: a\x01b\r\n\r\n",
		"no end":         "icy-name: x\r\n",
	} {
		limit := 4096
		if name == "too large" {
			limit = 100
		}
		if _, err := ReadHead(bufio.NewReader(strings.NewReader(in)), limit); err == nil {
			t.Errorf("%s: ReadHead accepted %q", name, in)
		}
	}
}

// FuzzParseLogin checks that ParseLogin never panics, that a stream ID
// it returns is in range, and that the credentials and ID give back the
// line.
func FuzzParseLogin(f *testing.F) {
	for _, s := range []string{"hackme", "hackme:#2", "dj:pass:#1", ":#", "a:#0", "x:#65536", "pass:#word", "\x00", ""} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, line []byte) {
		l, err := ParseLogin(line)
		if err != nil {
			return
		}
		if l.StreamID < 0 || l.StreamID > 65535 || l.Credentials == "" {
			t.Fatalf("ParseLogin(%q) = %+v", line, l)
		}
		if l.StreamID == 0 && l.Credentials != string(line) {
			t.Fatalf("ParseLogin(%q) lost part of the line: %+v", line, l)
		}
		if l.StreamID != 0 && !strings.HasPrefix(string(line), l.Credentials+":#") {
			t.Fatalf("ParseLogin(%q) = %+v, which does not give back the line", line, l)
		}
	})
}

// FuzzReadHead checks that reading a login and header lines from any
// bytes never panics and never reads more than the limits allow.
func FuzzReadHead(f *testing.F) {
	for _, s := range []string{
		"hackme\r\ncontent-type: audio/mpeg\r\nicy-name: x\r\n\r\n",
		"pw\n\n",
		"pw:#3\r\nicy-br:128\r\n",
		"\r\n\r\n",
		strings.Repeat("a", 5000) + "\n",
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		r := bytes.NewReader(data)
		br := bufio.NewReaderSize(r, readBufferSize)
		line, err := ReadLine(br, MaxLoginBytes)
		if err != nil {
			return
		}
		if len(line) >= MaxLoginBytes {
			t.Fatalf("ReadLine returned %d bytes, over the limit", len(line))
		}
		_, _ = ParseLogin(line)
		const limit = 1024
		before := int(r.Size()) - r.Len() - br.Buffered()
		if _, err := ReadHead(br, limit); err != nil {
			return
		}
		if used := int(r.Size()) - r.Len() - br.Buffered() - before; used > limit {
			t.Fatalf("ReadHead consumed %d bytes, over its limit of %d", used, limit)
		}
	})
}
