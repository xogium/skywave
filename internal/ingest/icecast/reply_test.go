// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package icecast

import (
	"bytes"
	"fmt"
	"net/http/httputil"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/eventually"
)

// TestSourceUploadsAndCloses has sources send a whole stream at once,
// without waiting for the 200, and close their connection with the reply
// unread, as ffmpeg does with a short file. A reply that reached the
// closed connection would reset it, and what the source's system had yet
// to send would be lost.
func TestSourceUploadsAndCloses(t *testing.T) {
	body := bytes.Repeat([]byte("0123456789abcdef"), 2<<20/16)
	var chunked bytes.Buffer
	cw := httputil.NewChunkedWriter(&chunked)
	for part := body; len(part) > 0; part = part[32<<10:] {
		if _, err := cw.Write(part[:32<<10]); err != nil {
			t.Fatal(err)
		}
	}
	if err := cw.Close(); err != nil {
		t.Fatal(err)
	}
	chunked.WriteString("\r\n")
	const head = "Host: example.com\r\nContent-Type: application/octet-stream\r\nAuthorization: "
	for _, tt := range []struct {
		name, line, extra string
		body              []byte
	}{
		{"put_until_close", "PUT /live HTTP/1.1", "", body},
		{"put_expect_until_close", "PUT /live HTTP/1.1", "Expect: 100-continue\r\n", body},
		{"put_chunked", "PUT /live HTTP/1.1", "Transfer-Encoding: chunked\r\n", chunked.Bytes()},
		{"put_length", "PUT /live HTTP/1.1", fmt.Sprintf("Content-Length: %d\r\n", len(body)), body},
		{"source", "SOURCE /live HTTP/1.0", "", body},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t, 5*time.Second)
			c, br := h.dial(t)
			send(t, c, "%s\r\n%s%s\r\n%s\r\n", tt.line, head, basic("source", password), tt.extra)
			if strings.Contains(tt.extra, "Expect") {
				if got := readStatus(t, br); got != "HTTP/1.1 100 Continue" {
					t.Fatalf("first status = %q, want 100 Continue", got)
				}
				_, _ = br.ReadString('\n') // Blank line ending the interim response.
			}
			if _, err := c.Write(tt.body); err != nil {
				t.Fatalf("the source could not send its stream: %v", err)
			}
			_ = c.Close()
			eventually.True(t, 5*time.Second, "the end to be logged", func() bool { return strings.Contains(h.logs.String(), " duration=") })
			if logs := h.logs.String(); !strings.Contains(logs, "The source ended its stream. mount=/live") || !strings.Contains(logs, fmt.Sprintf("bytes=%d ", len(body))) {
				t.Errorf("the stream did not arrive whole, want %d bytes:\n%s", len(body), logs)
			}
		})
	}
}

// TestLiveSourceGetsReply has a source send small pieces of its stream
// steadily from the start, as a live one does. It never pauses for long,
// and must get its 200 all the same.
func TestLiveSourceGetsReply(t *testing.T) {
	for _, tt := range []struct{ name, line, extra, piece, want string }{
		{"put_until_close", "PUT /live HTTP/1.1", "", "data", "HTTP/1.1 200 OK"},
		{"put_chunked", "PUT /live HTTP/1.1", "Transfer-Encoding: chunked\r\n", "4\r\ndata\r\n", "HTTP/1.1 200 OK"},
		{"source", "SOURCE /live HTTP/1.0", "", "data", "HTTP/1.0 200 OK"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, 5*time.Second)
			c, br := h.dial(t)
			send(t, c, "%s\r\nHost: example.com\r\nContent-Type: application/octet-stream\r\nAuthorization: %s\r\n%s\r\n%s", tt.line, basic("source", password), tt.extra, tt.piece)
			stop := make(chan struct{})
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				tick := time.NewTicker(20 * time.Millisecond)
				defer tick.Stop()
				for {
					select {
					case <-stop:
						return
					case <-tick.C:
						if _, err := c.Write([]byte(tt.piece)); err != nil {
							return
						}
					}
				}
			}()
			if got := readStatus(t, br); got != tt.want {
				t.Errorf("status = %q, want %s", got, tt.want)
			}
			before := len(received(h))
			eventually.True(t, 5*time.Second, "the stream to go on after the reply", func() bool { return len(received(h)) > before })
			close(stop)
			<-stopped
		})
	}
}
