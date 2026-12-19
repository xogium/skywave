// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package shoutcast

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/codec/mp3/mp3test"
	"github.com/xogium/skywave/internal/eventually"
	//lint:ignore SA1019 Deprecated for new designs; Ultravox 2.1 requires XTEA.
	"golang.org/x/crypto/xtea" //nolint:staticcheck // Deprecated for new designs; Ultravox 2.1 requires XTEA.
)

// xteaEncipherHex enciphers text with key as a broadcaster does and
// returns it in hex.
func xteaEncipherHex(text, key string) string {
	c := xteaCipher(key)
	data := []byte(text)
	if r := len(data) % xtea.BlockSize; r != 0 {
		data = append(data, make([]byte, xtea.BlockSize-r)...)
	}
	for i := 0; i < len(data); i += xtea.BlockSize {
		c.Encrypt(data[i:], data[i:])
	}
	return hex.EncodeToString(data)
}

// uvoxMessage returns a message of kind k carrying payload as it is,
// without adding a NUL.
func uvoxMessage(k uint16, payload []byte) []byte {
	n := len(payload)
	out := []byte{uvoxSync, 0, byte(k >> 8), byte(k), byte(n >> 8), byte(n)} //nolint:gosec // Test payloads fit.
	out = append(out, payload...)
	return append(out, 0)
}

func TestReadUvox(t *testing.T) {
	buf := make([]byte, MaxUvoxPayload+1)
	read := func(data []byte) (uint16, []byte, error) {
		return ReadUvox(bufio.NewReader(bytes.NewReader(data)), buf)
	}
	kind, payload, err := read(AppendUvox(nil, uvoxMimeType, "audio/mpeg"))
	if err != nil || kind != uvoxMimeType || string(payload) != "audio/mpeg\x00" {
		t.Errorf("ReadUvox = 0x%04x, %q, %v", kind, payload, err)
	}
	bad := uvoxMessage(0x7000, []byte("abc"))
	bad[len(bad)-1] = 1
	long := uvoxMessage(0x7000, make([]byte, MaxUvoxPayload+1))
	for name, data := range map[string][]byte{
		"no sync":    append([]byte{0x5B}, uvoxMessage(0x7000, nil)[1:]...),
		"no trailer": bad,
		"too long":   long,
		"truncated":  uvoxMessage(0x7000, []byte("abcdef"))[:8],
		"short head": {uvoxSync, 0, 0x70},
	} {
		if _, _, err := read(data); err == nil {
			t.Errorf("%s: ReadUvox accepted %x", name, data[:min(len(data), 12)])
		}
	}
	if _, _, err := read(uvoxMessage(0x7000, []byte("abc"))[:9]); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("a message cut before its trailer gave %v, want io.ErrUnexpectedEOF", err)
	}
}

func TestIsUltravox(t *testing.T) {
	for in, want := range map[string]bool{
		string(AppendUvox(nil, uvoxRequestCipher, "2.1")): true,
		"Zpassword\r\n": false,
		"hackme\r\n":    false,
		"Z":             false,
	} {
		if got := IsUltravox(bufio.NewReader(strings.NewReader(in))); got != want {
			t.Errorf("IsUltravox(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestXTEARoundTrip(t *testing.T) {
	for _, text := range []string{"a", "source", "exactly8", "a password: with colons and more than sixteen bytes"} {
		for _, key := range []string{"k", "0123456789abcdef", "a key longer than sixteen bytes"} {
			enc := xteaEncipherHex(text, key)
			if len(enc)%16 != 0 || strings.ContainsRune(enc, ':') {
				t.Errorf("xteaEncipherHex(%q) = %q, want whole blocks of hex digits", text, enc)
			}
			got, err := xteaDecipherHex(enc, key)
			if err != nil || got != text {
				t.Errorf("xteaDecipherHex(xteaEncipherHex(%q, %q)) = %q, %v", text, key, got, err)
			}
		}
	}
	if got, _ := xteaDecipherHex(xteaEncipherHex("secret", "right"), "wrong"); got == "secret" {
		t.Error("a wrong key deciphered the text")
	}
	for _, bad := range []string{"", "abc", "0123456789abcdeg", "0123456789abcdef0"} {
		if _, err := xteaDecipherHex(bad, "k"); err == nil {
			t.Errorf("xteaDecipherHex(%q) accepted it", bad)
		}
	}
}

func TestParseUvoxAuth(t *testing.T) {
	const key = "0123456789abcdef"
	enc := func(s string) string { return xteaEncipherHex(s, key) }
	a, err := ParseUvoxAuth([]byte("2.1:3:"+enc("dj")+":"+enc("source:pass:word")+"\x00"), key)
	if err != nil || a.Version != "2.1" || a.StreamID != 3 || a.UID != "dj" || a.Password != "source:pass:word" {
		t.Errorf("ParseUvoxAuth = %+v, %v", a, err)
	}
	a, err = ParseUvoxAuth([]byte("2:1:dj:plain:text"), "")
	if err != nil || a.UID != "dj" || a.Password != "plain:text" {
		t.Errorf("ParseUvoxAuth of Ultravox 2.0 = %+v, %v", a, err)
	}
	for _, tt := range []struct {
		payload string
		want    error
	}{
		{"2.1:1:dj", errUvoxParse},
		{"x:1:dj:pw", errUvoxParse},
		{"2.1:x:dj:pw", errUvoxParse},
		{"2.2:1:dj:pw", errUvoxVersion},
		{"3:1:dj:pw", errUvoxVersion},
		{"2.1:0:dj:pw", errUvoxStreamID},
		{"2.1:2147483648:dj:pw", errUvoxStreamID},
		{"2.1:1:" + enc("dj") + ":zz", errUvoxParse},
		{"2.1:1:" + enc("dj") + ":" + enc("pw\x01"), errUvoxParse},
		{"2.1:1:" + enc(strings.Repeat("u", 65)) + ":" + enc("pw"), errUvoxParse},
	} {
		k := key
		if !strings.Contains(tt.payload, enc("dj")) {
			k = ""
		}
		if _, err := ParseUvoxAuth([]byte(tt.payload), k); !errors.Is(err, tt.want) {
			t.Errorf("ParseUvoxAuth(%q) = %v, want %v", tt.payload, err, tt.want)
		}
	}
}

func FuzzReadUvox(f *testing.F) {
	f.Add(AppendUvox(nil, uvoxAuthenticate, "2.1:1:abc:def"))
	f.Add(uvoxMessage(0x7000, bytes.Repeat([]byte{0xFF}, 40)))
	f.Add([]byte{uvoxSync, 0, 0x10, 0x09, 0xFF, 0xFF})
	buf := make([]byte, MaxUvoxPayload+1)
	f.Fuzz(func(t *testing.T, data []byte) {
		br := bufio.NewReader(bytes.NewReader(data))
		for {
			_, payload, err := ReadUvox(br, buf)
			if err != nil {
				return
			}
			if len(payload) > MaxUvoxPayload {
				t.Fatalf("a payload of %d bytes", len(payload))
			}
		}
	})
}

func FuzzParseUvoxAuth(f *testing.F) {
	const key = "0123456789abcdef"
	f.Add([]byte("2.1:1:"+xteaEncipherHex("dj", key)+":"+xteaEncipherHex("pw", key)+"\x00"), key)
	f.Add([]byte("2:65535:dj:pw"), "")
	f.Add([]byte(":::"), "k")
	f.Fuzz(func(t *testing.T, payload []byte, key string) {
		a, err := ParseUvoxAuth(payload, key)
		if err != nil {
			return
		}
		if a.StreamID < 1 || a.StreamID > MaxUvoxStreamID || a.Password == "" || len(a.UID) > maxUIDBytes {
			t.Fatalf("ParseUvoxAuth accepted %+v", a)
		}
	})
}

// uvoxClient is a broadcaster for tests.
type uvoxClient struct {
	t   *testing.T
	c   net.Conn
	br  *bufio.Reader
	buf []byte
}

func (h *harness) uvox(t *testing.T) *uvoxClient {
	t.Helper()
	var d net.Dialer
	c, err := d.DialContext(context.Background(), "tcp", h.addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	return &uvoxClient{t: t, c: c, br: bufio.NewReader(c), buf: make([]byte, MaxUvoxPayload+1)}
}

func (u *uvoxClient) send(k uint16, text string) {
	u.t.Helper()
	if _, err := u.c.Write(AppendUvox(nil, k, text)); err != nil {
		u.t.Fatal(err)
	}
}

// ask sends a message and returns the reply's text, or "closed".
func (u *uvoxClient) ask(k uint16, text string) string {
	u.t.Helper()
	u.send(k, text)
	kind, payload, err := ReadUvox(u.br, u.buf)
	if err != nil {
		return "closed"
	}
	if kind != k {
		u.t.Fatalf("a reply of type 0x%04x to 0x%04x", kind, k)
	}
	return cstring(payload)
}

// login requests the cipher and logs in to stream ID sid with password.
func (u *uvoxClient) login(sid, password string) string {
	u.t.Helper()
	r := u.ask(uvoxRequestCipher, "2.1")
	key, ok := strings.CutPrefix(r, "ACK:")
	if !ok || len(key) != uvoxKeyLen {
		u.t.Fatalf("the cipher request got %q", r)
	}
	return u.ask(uvoxAuthenticate, "2.1:"+sid+":"+xteaEncipherHex("dj", key)+":"+xteaEncipherHex(password, key))
}

func TestUltravoxSourceStreams(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	u := h.uvox(t)
	if r := u.login("1", password); r != "ACK:2.1:Allow" {
		t.Fatalf("the login got %q", r)
	}
	for _, step := range []struct {
		k          uint16
		text, want string
	}{
		{uvoxMimeType, "audio/mpeg", "ACK"},
		{uvoxSetup, "128:128", "ACK"},
		{uvoxBufferSize, "4096:64", "ACK:1024"},
		{uvoxMaxPayload, "20000:4000", "ACK:16377"},
		{uvoxICYName, "Example Radio", "ACK"},
		{uvoxICYPub, "1", "ACK"},
		{uvoxFileBegin, "intro:100", "NAK:Not Supported"},
		{uvoxStandby, "", "ACK:Data transfer mode"},
	} {
		if r := u.ask(step.k, step.text); r != step.want {
			t.Fatalf("0x%04x %q got %q, want %q", step.k, step.text, r, step.want)
		}
	}
	eventually.True(t, 5*time.Second, "the source's login to be recorded", func() bool {
		l := h.registry.Lookup("/live").SourceLogin()
		return l != nil && l.User == "source" && l.Hash != nil && l.Client.IsLoopback()
	})
	var stream []byte
	for i := range 6 {
		stream = append(stream, uvoxMessage(0x7000, mp3test.Frame(byte(i+1)))...)
		// Metadata is skipped.
		stream = append(stream, uvoxMessage(0x3902, []byte{0, 1, 0, 1, 0, 1, '<', 'x', '/', '>'})...)
	}
	if _, err := u.c.Write(stream); err != nil {
		t.Fatal(err)
	}
	m := h.registry.Lookup("/live")
	eventually.True(t, 5*time.Second, "the relayed frames", func() bool { return bytes.Contains(received(m), mp3test.Frame(5)) })
	if bytes.Contains(received(m), []byte("<x/>")) {
		t.Error("an Ultravox metadata message reached the stream")
	}
	if r := u.ask(uvoxFlushMetadata, ""); r != "ACK" {
		t.Errorf("Flush Cached Metadata while streaming got %q", r)
	}
	u.send(uvoxTerminate, "")
	eventually.True(t, 5*time.Second, "the end of the stream", func() bool { return strings.Contains(h.logs.String(), "The source ended its stream.") })
	logs := h.logs.String()
	for _, want := range []string{"protocol=ultravox", "version=2.1", `stream_name="Example Radio"`, "uid=dj"} {
		if !strings.Contains(logs, want) {
			t.Errorf("the logs lack %s:\n%s", want, logs)
		}
	}
	if strings.Contains(logs, password) {
		t.Error("the password was logged")
	}
}

func TestUltravoxStreamIDs(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	u := h.uvox(t)
	// The harness's /two has shoutcast_id 2 and source_user dj.
	if r := u.login("2", "dj:"+password); r != "ACK:2.1:Allow" {
		t.Fatalf("the login to stream ID 2 got %q", r)
	}
	if r := h.uvox(t).login("7", password); r != "NAK:2.1:Stream ID Error" {
		t.Errorf("an unknown stream ID got %q", r)
	}
}

func TestUltravoxRefused(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	if r := h.uvox(t).login("1", "wrong"); r != "NAK:2.1:Deny" {
		t.Errorf("a wrong password got %q", r)
	}
	if r := h.uvox(t).ask(uvoxMimeType, "audio/mpeg"); r != "NAK:Sequence Error" {
		t.Errorf("a message before the login got %q", r)
	}
	if r := h.uvox(t).ask(uvoxAuthenticate, "9.0:1:a:b"); r != "NAK:9.0:Version Error" {
		t.Errorf("a newer version got %q", r)
	}
	u := h.uvox(t)
	if r := u.login("1", password); r != "ACK:2.1:Allow" {
		t.Fatalf("the login got %q", r)
	}
	if r := u.ask(uvoxStandby, ""); r != "NAK:Configuration Error" {
		t.Errorf("Standby without a mime type got %q", r)
	}
	if r := u.ask(uvoxMimeType, "text/html"); r != "NAK:Mime Type Error" {
		t.Errorf("a text/html stream got %q", r)
	}

	first := h.uvox(t)
	first.login("1", password)
	first.ask(uvoxMimeType, "audio/mpeg")
	if r := first.ask(uvoxStandby, ""); r != "ACK:Data transfer mode" {
		t.Fatalf("the first source's Standby got %q", r)
	}
	second := h.uvox(t)
	second.login("1", password)
	second.ask(uvoxMimeType, "audio/mpeg")
	if r := second.ask(uvoxStandby, ""); r != "NAK:Stream In Use" {
		t.Errorf("a second source got %q", r)
	}
}
