// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build interop

package interop

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// icyVariant is one way of serving the same MP3 data with ICY metadata.
type icyVariant struct {
	name string
	// proto is the response's protocol, HTTP/1.1 when empty.
	proto string
	// headers are extra response header lines, each ending in CRLF.
	headers string
	// titled reports whether block number n, counting from 1, carries
	// the title; the others are empty.
	titled func(n int) bool
}

// TestMPVICYVariants serves a tone with ICY metadata in several ways
// and logs which of them give mpv an icy-title. It never fails: it
// records how the installed mpv behaves.
func TestMPVICYVariants(t *testing.T) {
	ffmpeg := need(t, "ffmpeg")
	mpv := optional(t, "mpv")
	if mpv == "" {
		t.Skip("mpv is not installed")
	}
	out, err := exec.CommandContext(context.Background(), mpv, "--version").Output() //nolint:gosec // mpv is found by optional.
	if err == nil {
		t.Logf("%s", strings.SplitN(string(out), "\n", 2)[0])
	}
	file := filepath.Join(t.TempDir(), "tone.mp3")
	gen := exec.CommandContext(context.Background(), ffmpeg, "-nostdin", "-loglevel", "error", //nolint:gosec // ffmpeg is found by need; the output is in the test's directory.
		"-f", "lavfi", "-i", "sine=frequency=440:duration=20", "-c:a", "libmp3lame", "-b:a", "128k",
		"-write_xing", "0", "-id3v2_version", "0", file)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg could not make the tone: %v\n%s", err, out)
	}
	audio, err := os.ReadFile(file) //nolint:gosec // A file in the test's directory.
	if err != nil {
		t.Fatal(err)
	}
	const icyHeaders = "icy-name: Test\r\nicy-br: 128\r\nicy-pub: 0\r\n"
	variants := []icyVariant{
		{"first block only", "", "", func(n int) bool { return n == 1 }},
		{"every block", "", "", func(int) bool { return true }},
		{"third block only", "", "", func(n int) bool { return n == 3 }},
		{"from the third block on", "", "", func(n int) bool { return n >= 3 }},
		{"first block only, with icy-name", "", icyHeaders, func(n int) bool { return n == 1 }},
		{"every block, with icy-name", "", icyHeaders, func(int) bool { return true }},
		{"first block only, HTTP/1.0", "HTTP/1.0", "", func(n int) bool { return n == 1 }},
	}
	for _, v := range variants {
		title := serveVariant(t, mpv, audio, v)
		t.Logf("%s: mpv's icy-title is %q", v.name, title)
	}
}

// serveVariant serves audio once as v describes and returns the title
// mpv reports.
func serveVariant(t *testing.T, mpv string, audio []byte, v icyVariant) string {
	t.Helper()
	const metaint = 16000
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }() // Only mpv's output matters.
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }() // mpv is told the stream ended.
		br := bufio.NewReader(c)
		for {
			line, err := br.ReadString('\n')
			if err != nil || strings.TrimSpace(line) == "" {
				break
			}
		}
		w := bufio.NewWriter(c)
		proto := v.proto
		if proto == "" {
			proto = "HTTP/1.1"
		}
		_, _ = fmt.Fprintf(w, "%s 200 OK\r\nContent-Type: audio/mpeg\r\nCache-Control: no-cache, no-store\r\nConnection: close\r\n%sicy-metaint: %d\r\n\r\n", proto, v.headers, metaint) // A failed write shows in the next one.
		field := "StreamTitle='Variant title';"
		units := (len(field) + 15) / 16
		block := make([]byte, 1+units*16)
		block[0] = byte(units) //nolint:gosec // A short fixed field: two units.
		copy(block[1:], field)
		for n := 1; len(audio) > 0; n++ {
			k := min(metaint, len(audio))
			if _, err := w.Write(audio[:k]); err != nil {
				return
			}
			audio = audio[k:]
			b := []byte{0}
			if v.titled(n) {
				b = block
			}
			if _, err := w.Write(b); err != nil {
				return
			}
			if n%8 == 0 {
				if w.Flush() != nil {
					return
				}
				time.Sleep(200 * time.Millisecond) // Roughly real time, so mpv keeps reading as it plays.
			}
		}
		_ = w.Flush() // mpv may have stopped reading.
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(ctx, mpv, "--no-config", "--no-video", "--ao=null", "--length=6", //nolint:gosec // mpv is found by optional; the URL is the test's own server.
		"--term-status-msg="+mpvStatusPrefix+"${metadata/by-key/icy-title:}",
		"http://"+ln.Addr().String()+"/variant").CombinedOutput() // The output is what counts.
	title := ""
	for line := range strings.Lines(strings.ReplaceAll(string(out), "\r", "\n")) {
		line = strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(line, mpvStatusPrefix); ok && v != "" {
			title = v
		} else if v, ok := strings.CutPrefix(line, "icy-title: "); ok && title == "" {
			title = v
		}
	}
	return title
}
