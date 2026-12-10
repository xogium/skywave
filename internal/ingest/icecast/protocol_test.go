// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package icecast

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/eventually"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/observe/observetest"
)

func TestPutChunked(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c, br := h.dial(t)
	send(t, c, "PUT /live HTTP/1.1\r\nHost: example.com\r\nAuthorization: %s\r\nContent-Type: application/octet-stream\r\nTransfer-Encoding: chunked\r\n\r\n", basic("source", password))
	if got := readStatus(t, br); got != "HTTP/1.1 200 OK" {
		t.Fatalf("status = %q, want 200 before any data is sent", got)
	}
	send(t, c, "5\r\nhello\r\n6\r\n world\r\n")
	eventually.True(t, 5*time.Second, "the data to reach the ring", func() bool { return received(h) == "hello world" })
	if ct, _ := h.mount.Output().ContentType(); ct != "application/octet-stream" {
		t.Errorf("content type = %q", ct)
	}
	send(t, c, "0\r\n\r\n")
	eventually.True(t, 5*time.Second, "the session to end", func() bool { return h.mount.Feed() == nil })
	eventually.True(t, 5*time.Second, "the end to be logged", func() bool { return strings.Contains(h.logs.String(), "The source ended its stream. mount=/live") })
	if !strings.Contains(h.logs.String(), "bytes=11") {
		t.Errorf("logs lack the byte count:\n%s", h.logs.String())
	}
	events := h.events.Get()
	if len(events) != 2 {
		t.Fatalf("%d events, want 2: %+v", len(events), events)
	}
	if e := events[0]; e.Name != observe.EventSourceConnected || e.Mount != "/live" || e.Message != "A source connected." ||
		observetest.Field(e, "content_type") != "application/octet-stream" || observetest.Field(e, "format") != "passthrough" || observetest.Field(e, "remote") == "" {
		t.Errorf("the connect event is %+v", e)
	}
	if e := events[1]; e.Name != observe.EventSourceEnded || e.Message != "The source ended its stream." ||
		observetest.Field(e, "reason") != "ended" || observetest.Field(e, "bytes") != "11" || observetest.Field(e, "duration") == "" {
		t.Errorf("the end event is %+v", e)
	}
}

func TestPutExpectContinue(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c, br := h.dial(t)
	send(t, c, "PUT /live HTTP/1.1\r\nHost: example.com\r\nAuthorization: %s\r\nExpect: 100-continue\r\nContent-Length: 4\r\n\r\n", basic("source", password))
	if got := readStatus(t, br); got != "HTTP/1.1 100 Continue" {
		t.Fatalf("first status = %q, want 100 Continue", got)
	}
	_, _ = br.ReadString('\n') // Blank line ending the interim response.
	send(t, c, "da")
	if got := readStatus(t, br); got != "HTTP/1.1 200 OK" {
		t.Fatalf("second status = %q, want 200 after the first data", got)
	}
	send(t, c, "ta")
	eventually.True(t, 5*time.Second, "the session to end at Content-Length", func() bool { return h.mount.Feed() == nil })
	if !strings.Contains(h.logs.String(), "bytes=4") {
		t.Errorf("logs lack bytes=4:\n%s", h.logs.String())
	}
}

// TestPutWithoutLength covers a PUT with neither Content-Length nor
// Transfer-Encoding, which ffmpeg sends: the body runs until the source
// closes the connection, and 100 Continue precedes the 200.
func TestPutWithoutLength(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c, br := h.dial(t)
	send(t, c, "PUT /live HTTP/1.1\r\nHost: example.com\r\nAuthorization: %s\r\nExpect: 100-continue\r\nConnection: close\r\nContent-Type: application/octet-stream\r\n\r\n", basic("source", password))
	if got := readStatus(t, br); got != "HTTP/1.1 100 Continue" {
		t.Fatalf("first status = %q, want 100 Continue", got)
	}
	_, _ = br.ReadString('\n') // Blank line ending the interim response.
	if got := readStatus(t, br); got != "HTTP/1.1 200 OK" {
		t.Fatalf("second status = %q, want 200 OK", got)
	}
	send(t, c, "raw-")
	send(t, c, "stream")
	eventually.True(t, 5*time.Second, "both writes to reach the ring", func() bool { return received(h) == "raw-stream" })
	_ = c.Close()
	eventually.True(t, 5*time.Second, "the session to end", func() bool { return h.mount.Feed() == nil })
	if !strings.Contains(h.logs.String(), "bytes=10") {
		t.Errorf("logs lack bytes=10:\n%s", h.logs.String())
	}
}

func TestSourceMethod(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c, br := h.dial(t)
	send(t, c, "SOURCE /live HTTP/1.0\r\nAuthorization: %s\r\nContent-Type: application/octet-stream\r\n\r\nearly", basic("source", password))
	if got := readStatus(t, br); got != "HTTP/1.0 200 OK" {
		t.Fatalf("status = %q, want HTTP/1.0 200 OK", got)
	}
	send(t, c, "-late")
	eventually.True(t, 5*time.Second, "both writes to reach the ring", func() bool { return received(h) == "early-late" })
	_ = c.Close()
	eventually.True(t, 5*time.Second, "the session to end", func() bool { return h.mount.Feed() == nil })
}

func TestSourceRefused(t *testing.T) {
	tests := []struct {
		name, auth, want, logID string
	}{
		{name: "no credentials", auth: "", want: "HTTP/1.1 401 Unauthorized", logID: "id=SW-SOURCE-AUTH-FAILED"},
		{name: "wrong password", auth: basic("source", "nope"), want: "HTTP/1.1 401 Unauthorized", logID: "id=SW-SOURCE-AUTH-FAILED"},
		{name: "wrong user", auth: basic("admin", password), want: "HTTP/1.1 401 Unauthorized", logID: "id=SW-SOURCE-AUTH-FAILED"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t, 5*time.Second)
			c, br := h.dial(t)
			header := ""
			if tt.auth != "" {
				header = "Authorization: " + tt.auth + "\r\n"
			}
			send(t, c, "PUT /live HTTP/1.1\r\nHost: example.com\r\n%sContent-Length: 3\r\n\r\nabc", header)
			resp, err := http.ReadResponse(br, nil)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.Status != strings.TrimPrefix(tt.want, "HTTP/1.1 ") {
				t.Errorf("status = %q, want %q", resp.Status, tt.want)
			}
			if got := resp.Header.Get("WWW-Authenticate"); !strings.HasPrefix(got, `Basic realm="Skywave"`) {
				t.Errorf("WWW-Authenticate = %q", got)
			}
			if !strings.Contains(h.logs.String(), tt.logID) {
				t.Errorf("logs lack %s:\n%s", tt.logID, h.logs.String())
			}
			if strings.Contains(h.logs.String(), password) || strings.Contains(h.logs.String(), "nope") {
				t.Error("a password appears in the logs")
			}
			if h.mount.Feed() != nil {
				t.Error("a refused source attached to the mount")
			}
		})
	}
}

func TestSourceBackedOff(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	// put sends a source request and returns the response's status and
	// Retry-After header.
	put := func(auth string) (int, string) {
		t.Helper()
		c, br := h.dial(t)
		defer func() { _ = c.Close() }() // Only the response matters.
		send(t, c, "PUT /live HTTP/1.1\r\nHost: example.com\r\nAuthorization: %s\r\nContent-Length: 3\r\n\r\nabc", auth)
		resp, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode, resp.Header.Get("Retry-After")
	}
	for range 3 {
		if status, _ := put(basic("source", "nope")); status != http.StatusUnauthorized {
			t.Fatalf("a wrong password got status %d, want 401", status)
		}
	}
	// The address is now backed off, so even the right password is
	// refused without a check.
	if status, retry := put(basic("source", password)); status != http.StatusTooManyRequests || retry != "2" {
		t.Errorf("status %d with Retry-After %q, want 429 with 2", status, retry)
	}
	if n := strings.Count(h.logs.String(), "id=SW-AUTH-BACKOFF"); n != 1 {
		t.Errorf("SW-AUTH-BACKOFF logged %d times, want once:\n%s", n, h.logs.String())
	}
	if h.mount.Feed() != nil {
		t.Error("a backed-off source attached to the mount")
	}
}

func TestSourceTimeout(t *testing.T) {
	h := newHarness(t, 200*time.Millisecond)
	c, br := h.dial(t)
	send(t, c, "SOURCE /live HTTP/1.0\r\nAuthorization: %s\r\n\r\nabc", basic("source", password))
	_ = readStatus(t, br)
	eventually.True(t, 5*time.Second, "the silent source to be dropped", func() bool { return h.mount.Feed() == nil })
	eventually.True(t, 5*time.Second, "the timeout to be logged", func() bool { return strings.Contains(h.logs.String(), "id=SW-SOURCE-TIMEOUT timeout=200ms") })
	// After the status line only its blank line remains, then EOF.
	rest, err := io.ReadAll(br)
	if err != nil || string(rest) != "\r\n" {
		t.Errorf("after the timeout the connection gave %q, %v; want the blank line and then EOF", rest, err)
	}
}

func TestSourceStopsOnShutdown(t *testing.T) {
	h := newHarness(t, time.Minute)
	c, br := h.dial(t)
	send(t, c, "PUT /live HTTP/1.1\r\nHost: example.com\r\nAuthorization: %s\r\nTransfer-Encoding: chunked\r\n\r\n", basic("source", password))
	_ = readStatus(t, br)
	eventually.True(t, 5*time.Second, "the source to attach", func() bool { return h.mount.Feed() != nil })
	h.cancel()
	eventually.True(t, 5*time.Second, "the source to be dropped on shutdown", func() bool { return h.mount.Feed() == nil })
	eventually.True(t, 5*time.Second, "the shutdown to be logged", func() bool {
		return strings.Contains(h.logs.String(), "The source was disconnected because Skywave is shutting down.")
	})
}
