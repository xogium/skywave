// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package icecast

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/flac/flactest"
	"github.com/xogium/skywave/internal/codec/ogg/oggtest"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/observe"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// harness runs a Handler for one mount, /live, behind an HTTP server.
type harness struct {
	addr   string
	mount  *mount.Mount
	logs   *syncBuffer
	events *eventLog
	cancel context.CancelFunc
}

// eventLog records the events it receives.
type eventLog struct {
	mu     sync.Mutex
	events []observe.Event
}

func (l *eventLog) Emit(e observe.Event) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, e)
}

// get returns the events received so far.
func (l *eventLog) get() []observe.Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]observe.Event(nil), l.events...)
}

// field returns the value of e's field name.
func field(e observe.Event, name string) string {
	for _, f := range e.Fields {
		if f.Name == name {
			return f.Value
		}
	}
	return ""
}

const password = "hackme"

func newHarness(t *testing.T, timeout time.Duration) *harness {
	t.Helper()
	return newHarnessWith(t, timeout, func(*config.Mount) {})
}

// newHarnessWith is newHarness with a change to the mount's settings.
func newHarnessWith(t *testing.T, timeout time.Duration, change func(*config.Mount)) *harness {
	t.Helper()
	hash, err := auth.HashPassword([]byte(password), auth.Params{Memory: 64, Time: 1, Threads: 1, SaltLen: 16, KeyLen: 32}, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	mc := config.Mount{MountSettings: config.DefaultMountSettings()}
	mc.Path, mc.SourcePasswordHash, mc.SourceTimeout = "/live", hash, config.Duration(timeout)
	change(&mc)
	reg, err := mount.NewRegistry(mc.MountSettings, []config.Mount{mc}, 0)
	if err != nil {
		t.Fatal(err)
	}
	logs := &syncBuffer{}
	events := &eventLog{}
	h := NewHandler(auth.NewVerifier(2), &observe.Counters{}, events, observe.NewLogger(logs, observe.Options{}))
	m := reg.Lookup("/live")
	ctx, cancel := context.WithCancel(context.Background())
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/live" && IsSourceMethod(r.Method) {
				h.Serve(ctx, w, r, m)
				return
			}
			http.NotFound(w, r)
		}),
		ReadHeaderTimeout: 5 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { cancel(); _ = srv.Close() })
	return &harness{addr: ln.Addr().String(), mount: m, logs: logs, events: events, cancel: cancel}
}

func (h *harness) dial(t *testing.T) (net.Conn, *bufio.Reader) {
	t.Helper()
	var d net.Dialer
	c, err := d.DialContext(context.Background(), "tcp", h.addr)
	if err != nil {
		t.Fatal(err)
	}
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	t.Cleanup(func() { _ = c.Close() })
	return c, bufio.NewReader(c)
}

// send writes a formatted string to w and fails the test if the write
// fails.
func send(t *testing.T, w io.Writer, format string, args ...any) {
	t.Helper()
	if _, err := fmt.Fprintf(w, format, args...); err != nil {
		t.Fatalf("could not write to the test connection: %v", err)
	}
}

func basic(user, pass string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
}

// waitFor polls cond for up to five seconds.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// received returns everything buffered in the mount's running stream.
func received(h *harness) string {
	return string(bytes.Join(chunks(h), nil))
}

func readStatus(t *testing.T, br *bufio.Reader) string {
	t.Helper()
	line, err := br.ReadString('\n')
	if err != nil {
		t.Fatalf("reading the status line: %v", err)
	}
	return strings.TrimRight(line, "\r\n")
}

func TestPutChunked(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c, br := h.dial(t)
	send(t, c, "PUT /live HTTP/1.1\r\nHost: example.com\r\nAuthorization: %s\r\nContent-Type: application/octet-stream\r\nTransfer-Encoding: chunked\r\n\r\n", basic("source", password))
	if got := readStatus(t, br); got != "HTTP/1.1 200 OK" {
		t.Fatalf("status = %q, want 200 before any data is sent", got)
	}
	send(t, c, "5\r\nhello\r\n6\r\n world\r\n")
	waitFor(t, "the data to reach the ring", func() bool { return received(h) == "hello world" })
	if ct, _ := h.mount.Output().ContentType(); ct != "application/octet-stream" {
		t.Errorf("content type = %q", ct)
	}
	send(t, c, "0\r\n\r\n")
	waitFor(t, "the session to end", func() bool { return h.mount.Feed() == nil })
	waitFor(t, "the end to be logged", func() bool { return strings.Contains(h.logs.String(), "The source ended its stream. mount=/live") })
	if !strings.Contains(h.logs.String(), "bytes=11") {
		t.Errorf("logs lack the byte count:\n%s", h.logs.String())
	}
	events := h.events.get()
	if len(events) != 2 {
		t.Fatalf("%d events, want 2: %+v", len(events), events)
	}
	if e := events[0]; e.Name != observe.EventSourceConnected || e.Mount != "/live" || e.Message != "A source connected." ||
		field(e, "content_type") != "application/octet-stream" || field(e, "format") != "passthrough" || field(e, "remote") == "" {
		t.Errorf("the connect event is %+v", e)
	}
	if e := events[1]; e.Name != observe.EventSourceEnded || e.Message != "The source ended its stream." ||
		field(e, "reason") != "ended" || field(e, "bytes") != "11" || field(e, "duration") == "" {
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
	waitFor(t, "the session to end at Content-Length", func() bool { return h.mount.Feed() == nil })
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
	waitFor(t, "both writes to reach the ring", func() bool { return received(h) == "raw-stream" })
	_ = c.Close()
	waitFor(t, "the session to end", func() bool { return h.mount.Feed() == nil })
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
	waitFor(t, "both writes to reach the ring", func() bool { return received(h) == "early-late" })
	_ = c.Close()
	waitFor(t, "the session to end", func() bool { return h.mount.Feed() == nil })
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

func TestSecondSourceRefused(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c1, br1 := h.dial(t)
	send(t, c1, "SOURCE /live HTTP/1.0\r\nAuthorization: %s\r\n\r\n", basic("source", password))
	if got := readStatus(t, br1); got != "HTTP/1.0 200 OK" {
		t.Fatalf("first source status = %q", got)
	}
	c2, br2 := h.dial(t)
	send(t, c2, "PUT /live HTTP/1.1\r\nHost: example.com\r\nAuthorization: %s\r\nContent-Length: 1\r\n\r\nx", basic("source", password))
	if got := readStatus(t, br2); got != "HTTP/1.1 403 Forbidden" {
		t.Errorf("second source status = %q, want 403", got)
	}
	if !strings.Contains(h.logs.String(), "id=SW-SOURCE-BUSY") {
		t.Errorf("logs lack SW-SOURCE-BUSY:\n%s", h.logs.String())
	}
	if h.mount.Feed() == nil {
		t.Error("the first source lost the mount")
	}
}

func TestSourceTakeover(t *testing.T) {
	h := newHarnessWith(t, 5*time.Second, func(mc *config.Mount) { mc.OnSourceConflict = config.ConflictReplace })
	c1, br1 := h.dial(t)
	send(t, c1, "SOURCE /live HTTP/1.0\r\nAuthorization: %s\r\n\r\nold", basic("source", password))
	if got := readStatus(t, br1); got != "HTTP/1.0 200 OK" {
		t.Fatalf("first source status = %q", got)
	}
	waitFor(t, "the first source's data", func() bool { return received(h) == "old" })
	listener, _, _ := h.mount.Output().Join(1 << 20)
	if bufs, err := listener.Read(nil, 100); err != nil || string(bytes.Join(bufs, nil)) != "old" {
		t.Fatalf("a listener read %q, %v; want \"old\"", bufs, err)
	}

	c2, br2 := h.dial(t)
	send(t, c2, "SOURCE /live HTTP/1.0\r\nAuthorization: %s\r\n\r\nnew", basic("source", password))
	if got := readStatus(t, br2); got != "HTTP/1.0 200 OK" {
		t.Fatalf("second source status = %q, want 200", got)
	}
	// The first source's connection is closed by the server.
	if rest, err := io.ReadAll(br1); err != nil || string(rest) != "\r\n" {
		t.Errorf("first source read %q, %v after the takeover; want the end of the head, then EOF", rest, err)
	}
	// The second source's stream is of the same type, so the listener
	// keeps playing: it receives the new data after a boundary.
	var got []byte
	waitFor(t, "the listener to receive the second source's data", func() bool {
		bufs, err := listener.Read(nil, 100)
		if err != nil {
			t.Fatalf("the listener read %v, want the second source's data", err)
		}
		if len(bufs) > 0 && !listener.Boundary() {
			t.Fatalf("the listener received %q without a boundary", bufs)
		}
		got = append(got, bytes.Join(bufs, nil)...)
		return string(got) == "new"
	})
	waitFor(t, "the takeover to be logged", func() bool {
		return strings.Contains(h.logs.String(), "The source was disconnected because another source took over the mount.")
	})
	if !strings.Contains(h.logs.String(), "A source connected and took over the mount from the source that was connected.") {
		t.Errorf("logs lack the takeover line:\n%s", h.logs.String())
	}
	waitFor(t, "the listeners staying to be logged", func() bool {
		return strings.Contains(h.logs.String(), "so they stayed connected")
	})
}

// TestSourceKilled checks that a source an administrator disconnects is
// closed and logged as such, and that the API reports its address.
func TestSourceKilled(t *testing.T) {
	h := newHarnessWith(t, 5*time.Second, func(*config.Mount) {})
	c, br := h.dial(t)
	send(t, c, "SOURCE /live HTTP/1.0\r\nAuthorization: %s\r\nUser-Agent: encoder/2\r\n\r\ndata", basic("source", password))
	if got := readStatus(t, br); got != "HTTP/1.0 200 OK" {
		t.Fatalf("source status = %q", got)
	}
	waitFor(t, "the source's data", func() bool { return received(h) == "data" })
	if st := h.mount.Status(); st.Source == nil || st.Source.Remote != c.LocalAddr().String() || st.Source.UserAgent != "encoder/2" {
		t.Errorf("the mount reports its source as %+v, want %s with encoder/2", st.Source, c.LocalAddr())
	}
	if !h.mount.KillSource() {
		t.Fatal("KillSource found no source")
	}
	if rest, err := io.ReadAll(br); err != nil || string(rest) != "\r\n" {
		t.Errorf("the source read %q, %v after it was disconnected; want the end of the head, then EOF", rest, err)
	}
	waitFor(t, "the disconnection to be logged", func() bool {
		return strings.Contains(h.logs.String(), "The source was disconnected by an administrator.")
	})
}

// TestSourceTakeoverIncompatible checks that a takeover by a stream
// that cannot continue the running one is logged as
// SW-SOURCE-INCOMPATIBLE, naming what differs.
func TestSourceTakeoverIncompatible(t *testing.T) {
	h := newHarnessWith(t, 5*time.Second, func(mc *config.Mount) { mc.OnSourceConflict = config.ConflictReplace })
	c1, br1 := h.dial(t)
	send(t, c1, "SOURCE /live HTTP/1.0\r\nAuthorization: %s\r\nContent-Type: audio/x-one\r\n\r\nold", basic("source", password))
	if got := readStatus(t, br1); got != "HTTP/1.0 200 OK" {
		t.Fatalf("first source status = %q", got)
	}
	waitFor(t, "the first source's data", func() bool { return received(h) == "old" })
	c2, br2 := h.dial(t)
	send(t, c2, "SOURCE /live HTTP/1.0\r\nAuthorization: %s\r\nContent-Type: audio/x-two\r\n\r\nnew", basic("source", password))
	if got := readStatus(t, br2); got != "HTTP/1.0 200 OK" {
		t.Fatalf("second source status = %q, want 200", got)
	}
	waitFor(t, "the incompatible takeover to be logged", func() bool {
		return strings.Contains(h.logs.String(), "id=SW-SOURCE-INCOMPATIBLE")
	})
	if !strings.Contains(h.logs.String(), "type audio/x-two instead of audio/x-one") {
		t.Errorf("the warning does not name the differing content types:\n%s", h.logs.String())
	}
}

// TestSourceTakeoverFrameParameters checks that an MPEG audio stream
// continues another only when their frames have the same parameters.
func TestSourceTakeoverFrameParameters(t *testing.T) {
	for _, tt := range []struct {
		name  string
		frame []byte
		log   string
	}{
		{"same", mp3Frame(2), "so they stayed connected"},
		// 48 kHz instead of 44.1 kHz: 384 bytes at 128 kbit/s.
		{"other rate", append([]byte{0xFF, 0xFB, 0x94, 0x00}, bytes.Repeat([]byte{2}, 380)...), "sample rate 48000 instead of 44100"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarnessWith(t, 5*time.Second, func(mc *config.Mount) { mc.OnSourceConflict = config.ConflictReplace })
			c1 := sourceConn(t, h, "audio/mpeg")
			if _, err := c1.Write(bytes.Repeat(mp3Frame(1), 4)); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the first source's frames", func() bool { return len(chunks(h)) > 0 })
			c2 := sourceConn(t, h, "audio/mpeg")
			if _, err := c2.Write(bytes.Repeat(tt.frame, 4)); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the takeover's effect on listeners to be logged", func() bool {
				return strings.Contains(h.logs.String(), tt.log)
			})
			if incompatible := strings.Contains(h.logs.String(), "id=SW-SOURCE-INCOMPATIBLE"); incompatible != (tt.name != "same") {
				t.Errorf("SW-SOURCE-INCOMPATIBLE logged: %t, want %t:\n%s", incompatible, tt.name != "same", h.logs.String())
			}
		})
	}
}

func TestSourceReconnectsWithinGrace(t *testing.T) {
	h := newHarnessWith(t, 5*time.Second, func(mc *config.Mount) { mc.ReconnectGrace = config.Duration(time.Hour) })
	c1 := sourceConn(t, h, "audio/mpeg")
	if _, err := c1.Write(bytes.Repeat(mp3Frame(1), 4)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the first source's frames", func() bool { return len(chunks(h)) > 0 })
	_ = c1.Close()
	waitFor(t, "the first source to leave", func() bool { return h.mount.Feed() == nil })
	c2 := sourceConn(t, h, "audio/mpeg")
	if _, err := c2.Write(bytes.Repeat(mp3Frame(2), 4)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the listeners staying to be logged", func() bool {
		return strings.Contains(h.logs.String(), "so they stayed connected")
	})
	if !strings.Contains(h.logs.String(), "A source connected to the mount within its reconnect_grace") {
		t.Errorf("logs lack the line for a source that came back:\n%s", h.logs.String())
	}
}

func TestSourceTimeout(t *testing.T) {
	h := newHarness(t, 200*time.Millisecond)
	c, br := h.dial(t)
	send(t, c, "SOURCE /live HTTP/1.0\r\nAuthorization: %s\r\n\r\nabc", basic("source", password))
	_ = readStatus(t, br)
	waitFor(t, "the silent source to be dropped", func() bool { return h.mount.Feed() == nil })
	waitFor(t, "the timeout to be logged", func() bool { return strings.Contains(h.logs.String(), "id=SW-SOURCE-TIMEOUT timeout=200ms") })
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
	waitFor(t, "the source to attach", func() bool { return h.mount.Feed() != nil })
	h.cancel()
	waitFor(t, "the source to be dropped on shutdown", func() bool { return h.mount.Feed() == nil })
	waitFor(t, "the shutdown to be logged", func() bool {
		return strings.Contains(h.logs.String(), "The source was disconnected because Skywave is shutting down.")
	})
}

// mp3Frame returns a 417-byte MPEG-1 layer III frame at 128 kbit/s and
// 44.1 kHz, whose payload is filled with fill.
func mp3Frame(fill byte) []byte {
	f := bytes.Repeat([]byte{fill}, 417)
	copy(f, []byte{0xFF, 0xFB, 0x90, 0x00})
	return f
}

// chunks returns the chunks buffered in the mount's running stream, up
// to the first boundary.
func chunks(h *harness) [][]byte {
	rd, _, ok := h.mount.Output().Join(1 << 30)
	if !ok {
		return nil
	}
	bufs, _ := rd.Read(nil, 1<<30)
	return bufs
}

// sourceConn connects a SOURCE client sending contentType and returns
// the connection once the source is accepted.
func sourceConn(t *testing.T, h *harness, contentType string) net.Conn {
	t.Helper()
	c, br := h.dial(t)
	send(t, c, "SOURCE /live HTTP/1.0\r\nAuthorization: %s\r\nContent-Type: %s\r\n\r\n", basic("source", password), contentType)
	if got := readStatus(t, br); got != "HTTP/1.0 200 OK" {
		t.Fatalf("status = %q, want HTTP/1.0 200 OK", got)
	}
	return c
}

func TestFramedSourceWritesWholeFrames(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c := sourceConn(t, h, "audio/mpeg")
	tag := []byte("ID3\x04\x00\x00\x00\x00\x00\x05tag!!")
	var frames []byte
	for i := range 6 {
		frames = append(frames, mp3Frame(byte(i+1))...)
	}
	stream := bytes.Join([][]byte{tag, frames, mp3Frame(9)[:100]}, nil)
	// Send in pieces that cut frames at odd places.
	for len(stream) > 0 {
		n := min(301, len(stream))
		if _, err := c.Write(stream[:n]); err != nil {
			t.Fatal(err)
		}
		stream = stream[n:]
		time.Sleep(2 * time.Millisecond)
	}
	waitFor(t, "every whole frame to reach the ring", func() bool { return len(bytes.Join(chunks(h), nil)) == len(frames) })
	for i, ch := range chunks(h) {
		if len(ch)%417 != 0 || ch[0] != 0xFF {
			t.Errorf("chunk %d has %d bytes starting with %#x; want whole frames", i, len(ch), ch[0])
		}
	}
	if got := bytes.Join(chunks(h), nil); !bytes.Equal(got, frames) {
		t.Error("the ring does not hold exactly the whole frames, without the tag")
	}
	// Six frames of 1152 samples at 44100 Hz.
	if got, want := h.mount.Output().MediaTime(), 6*1152*time.Second/44100; got != want {
		t.Errorf("the mount's media time is %s after six frames, want %s", got, want)
	}
	_ = c.Close()
	waitFor(t, "the session to end", func() bool { return h.mount.Feed() == nil })
	logs := h.logs.String()
	if !strings.Contains(logs, "format=mpeg") || strings.Contains(logs, "dropped_bytes") || strings.Contains(logs, "SW-SOURCE-RESYNC") {
		t.Errorf("a clean stream with a tag and a partial last frame was logged as corrupt, or without its format:\n%s", logs)
	}
}

func TestFramedSourceResyncs(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c := sourceConn(t, h, "audio/mpeg")
	three := bytes.Repeat(mp3Frame(1), 3)
	send(t, c, "%s", three)
	send(t, c, "%s", "garbage, not a frame")
	send(t, c, "%s", three)
	waitFor(t, "both runs of frames to reach the ring", func() bool { return len(bytes.Join(chunks(h), nil)) == 2*len(three) })
	_ = c.Close()
	waitFor(t, "the end to be logged", func() bool { return strings.Contains(h.logs.String(), "The source ended its stream.") })
	logs := h.logs.String()
	if !strings.Contains(logs, "id=SW-SOURCE-RESYNC") || !strings.Contains(logs, "dropped_bytes=20 lost_sync=1") {
		t.Errorf("logs lack the resync warning or the dropped byte count:\n%s", logs)
	}
}

func TestFramedSourceWithoutFrames(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c := sourceConn(t, h, "audio/aac")
	junk := bytes.Repeat([]byte{0x42}, 4096)
	for range noFramesLimit/len(junk) + 1 {
		if _, err := c.Write(junk); err != nil {
			break // Disconnected, as expected.
		}
	}
	waitFor(t, "the source to be disconnected", func() bool {
		return strings.Contains(h.logs.String(), "id=SW-SOURCE-NO-FRAMES")
	})
	if !strings.Contains(h.logs.String(), "content_type=audio/aac limit=65536") {
		t.Errorf("the warning lacks the content type or limit:\n%s", h.logs.String())
	}
}

// TestFramedSourceOnlyTags checks that a source sending only ID3v2
// tags, which are dropped, is disconnected once noAudioLimit bytes of
// them came without a frame, and that frames between tags start the
// count again.
func TestFramedSourceOnlyTags(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c := sourceConn(t, h, "audio/mpeg")
	// A tag of 1 MiB: the ID3v2 header gives the size after the header
	// in four bytes of seven bits each.
	const body = 1 << 20
	tag := append([]byte("ID3\x04\x00\x00"), byte(body>>21&0x7F), byte(body>>14&0x7F), byte(body>>7&0x7F), byte(body&0x7F))
	tag = append(tag, make([]byte, body)...)
	three := bytes.Repeat(mp3Frame(1), 3)
	for range noAudioLimit/len(tag) - 1 {
		send(t, c, "%s", tag)
	}
	send(t, c, "%s", three)
	for range noAudioLimit/len(tag) - 1 {
		send(t, c, "%s", tag)
	}
	send(t, c, "%s", three)
	waitFor(t, "both runs of frames to reach the ring", func() bool { return len(bytes.Join(chunks(h), nil)) == 2*len(three) })
	if strings.Contains(h.logs.String(), "id=SW-SOURCE-NO-FRAMES") {
		t.Fatalf("a source with frames between its tags was disconnected:\n%s", h.logs.String())
	}
	for range noAudioLimit/len(tag) + 1 {
		if _, err := c.Write(tag); err != nil {
			break // Disconnected, as expected.
		}
	}
	waitFor(t, "the source to be disconnected", func() bool {
		return strings.Contains(h.logs.String(), "id=SW-SOURCE-NO-FRAMES")
	})
	if !strings.Contains(h.logs.String(), "skipped_limit=16777216") {
		t.Errorf("the warning lacks the limit on dropped data:\n%s", h.logs.String())
	}
}

func TestPassthroughWarns(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c := sourceConn(t, h, "application/octet-stream")
	send(t, c, "%s", "any bytes")
	waitFor(t, "the data to reach the ring", func() bool { return received(h) == "any bytes" })
	if logs := h.logs.String(); !strings.Contains(logs, "id=SW-SOURCE-PASSTHROUGH") || !strings.Contains(logs, "format=passthrough") {
		t.Errorf("logs lack the passthrough warning:\n%s", logs)
	}
}

// joined returns what a listener joining now with burst receives first:
// everything the mount's running stream has from its start point, up to
// the first boundary.
func joined(h *harness, burst int) []byte {
	rd, _, ok := h.mount.Output().Join(burst)
	if !ok {
		return nil
	}
	bufs, _ := rd.Read(nil, 1<<30)
	return bytes.Join(bufs, nil)
}

func TestOggSourceJoins(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c := sourceConn(t, h, "audio/ogg")
	head := oggtest.Page(1, 0, oggtest.BOS, 0, false, []byte("OpusHead\x01\x02\x38\x01\x80\xbb\x00\x00\x00\x00\x00"))
	tags := oggtest.Page(1, 1, 0, 0, false, []byte("OpusTags\x00\x00\x00\x00\x00\x00\x00\x00"))
	a := oggtest.Page(1, 2, 0, 960, false, []byte{0xFC, 'a'})
	b1 := oggtest.Page(1, 3, 0, -1, true, bytes.Repeat([]byte{'b'}, 255))
	b2 := oggtest.Page(1, 4, oggtest.Continued, 1920, false, []byte{'b'})
	cc := oggtest.Page(1, 5, 0, 2880, false, []byte{0xFC, 'c'})
	send(t, c, "%s", bytes.Join([][]byte{[]byte("junk"), head, tags, a, b1, b2, cc}, nil))
	setup := bytes.Join([][]byte{head, tags}, nil)
	waitFor(t, "every page to reach the ring", func() bool { return bytes.HasSuffix(joined(h, 1<<30), cc) })
	for _, tt := range []struct {
		burst int
		want  [][]byte
	}{
		{1 << 30, [][]byte{setup, a, b1, b2, cc}},
		{len(cc), [][]byte{setup, cc}},
		// The page before the last continues a packet, so a listener
		// wanting more starts one page earlier.
		{len(cc) + 1, [][]byte{setup, b1, b2, cc}},
	} {
		if got := joined(h, tt.burst); !bytes.Equal(got, bytes.Join(tt.want, nil)) {
			t.Errorf("a listener joining with a burst of %d gets %d bytes, want %d", tt.burst, len(got), len(bytes.Join(tt.want, nil)))
		}
	}

	// A new link of the chain: a listener joining in it receives its
	// header pages, not the first link's.
	head2 := oggtest.Page(2, 0, oggtest.BOS, 0, false, []byte("OpusHead\x01\x01\x38\x01\x80\xbb\x00\x00\x00\x00\x00"))
	tags2 := oggtest.Page(2, 1, 0, 0, false, []byte("OpusTags\x00\x00\x00\x00\x01\x00\x00\x00"))
	d := oggtest.Page(2, 2, 0, 960, false, []byte{0xFC, 'd'})
	send(t, c, "%s", bytes.Join([][]byte{head2, tags2, d}, nil))
	waitFor(t, "the second link to reach the ring", func() bool { return bytes.HasSuffix(joined(h, 1<<30), d) })
	if got, want := joined(h, len(d)), bytes.Join([][]byte{head2, tags2, d}, nil); !bytes.Equal(got, want) {
		t.Errorf("a listener joining in the second link gets %q, want its header pages and its audio", got)
	}
	if got, want := joined(h, len(d)+1), bytes.Join([][]byte{setup, cc, head2, tags2, d}, nil); !bytes.Equal(got, want) {
		t.Errorf("a listener joining in the first link gets %d bytes, want %d: that link's headers, then the rest", len(got), len(want))
	}
	_ = c.Close()
	waitFor(t, "the session to end", func() bool { return h.mount.Feed() == nil })
	if logs := h.logs.String(); !strings.Contains(logs, "format=ogg") {
		t.Errorf("the source's format is not logged as ogg:\n%s", logs)
	}
}

func TestOggSourceRefused(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c := sourceConn(t, h, "application/ogg")
	page := oggtest.Page(1, 0, oggtest.BOS, 0, false, []byte("Unknown codec header"))
	send(t, c, "%s", bytes.Repeat(page, 3))
	waitFor(t, "the source to be disconnected", func() bool {
		return strings.Contains(h.logs.String(), "id=SW-SOURCE-STREAM-REFUSED")
	})
	if logs := h.logs.String(); !strings.Contains(logs, `reason="a logical stream uses a codec Skywave does not know"`) {
		t.Errorf("the refusal does not give its reason:\n%s", logs)
	}
	waitFor(t, "the session to end", func() bool { return h.mount.Feed() == nil })
}

func TestOggSourceTitles(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c := sourceConn(t, h, "audio/ogg")
	link := func(serial uint32, title string) []byte {
		tags := []byte("OpusTags\x03\x00\x00\x00enc\x01\x00\x00\x00")
		field := "TITLE=" + title
		tags = append(tags, byte(len(field)), 0, 0, 0) //nolint:gosec // Test titles are short.
		tags = append(tags, field...)
		return bytes.Join([][]byte{
			oggtest.Page(serial, 0, oggtest.BOS, 0, false, []byte("OpusHead\x01\x02\x38\x01\x80\xbb\x00\x00\x00\x00\x00")),
			oggtest.Page(serial, 1, 0, 0, false, tags),
			oggtest.Page(serial, 2, oggtest.EOS, 960, false, []byte{0xFC}),
		}, nil)
	}
	title := func() string {
		if b := h.mount.Output().Metadata(); b != nil {
			return b.Title()
		}
		return ""
	}
	send(t, c, "%s", link(1, "First"))
	waitFor(t, "the first link's title", func() bool { return title() == "First" })
	send(t, c, "%s", link(2, "Second\ttrack"))
	waitFor(t, "the second link's title", func() bool { return title() == "Second track" })
	if logs := h.logs.String(); !strings.Contains(logs, `The source's stream set the mount's title. mount=/live`) || !strings.Contains(logs, `title="Second track"`) {
		t.Errorf("the title changes are not logged:\n%s", logs)
	}
}

func TestFLACSourceJoins(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c := sourceConn(t, h, "audio/flac")
	var frames [][]byte
	for i := range 5 {
		frames = append(frames, flactest.Frame(byte(i), 300, byte(i)))
	}
	stream := bytes.Join([][]byte{
		[]byte("fLaC"), flactest.StreamInfo(false),
		flactest.Block(4, false, []byte("a comment")),
		flactest.Block(6, true, make([]byte, 5000)), // A picture, dropped.
		bytes.Join(frames, nil),
	}, nil)
	send(t, c, "%s", stream)
	setup := append([]byte("fLaC"), flactest.StreamInfo(true)...)
	// The last frame waits for the next frame's header, which confirms
	// where it ends.
	waitFor(t, "four frames to reach the ring", func() bool { return bytes.HasSuffix(joined(h, 1<<30), frames[3]) })
	if got, want := joined(h, 1<<30), bytes.Join([][]byte{setup, frames[0], frames[1], frames[2], frames[3]}, nil); !bytes.Equal(got, want) {
		t.Errorf("a listener joining at the start gets %d bytes, want %d: fLaC, STREAMINFO marked last, then the frames", len(got), len(want))
	}
	if got, want := joined(h, 1), bytes.Join([][]byte{setup, frames[3]}, nil); !bytes.Equal(got, want) {
		t.Errorf("a listener joining at the end gets %d bytes, want %d: the setup, then the newest frame", len(got), len(want))
	}
	_ = c.Close()
	waitFor(t, "the session to end", func() bool { return h.mount.Feed() == nil })
	if logs := h.logs.String(); !strings.Contains(logs, "format=flac") || strings.Contains(logs, "SW-SOURCE-RESYNC") {
		t.Errorf("the FLAC source was not framed, or its header was taken for corrupt data:\n%s", logs)
	}
}

// TestSourceReportsItsAudio checks that the line logged when a framed
// source ends gives the audio it sent and its peak burst.
func TestSourceReportsItsAudio(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c := sourceConn(t, h, "audio/mpeg")
	if _, err := c.Write(bytes.Repeat(mp3Frame(1), 10)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the frames to arrive", func() bool { return len(chunks(h)) > 0 })
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the end of the stream to be logged", func() bool { return strings.Contains(h.logs.String(), "The source ended its stream.") })
	// Ten frames of 1152 samples at 44100 Hz.
	if !strings.Contains(h.logs.String(), "audio=261ms peak_burst=261ms") {
		t.Errorf("the end of the stream does not give the audio sent:\n%s", h.logs.String())
	}
}

// TestSourceTimingRecorded checks that a framed source's measurement is
// recorded on its mount for the administration interfaces, at most once
// a second.
func TestSourceTimingRecorded(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c := sourceConn(t, h, "audio/mpeg")
	if _, err := c.Write(bytes.Repeat(mp3Frame(1), 10)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the frames to arrive", func() bool { return len(chunks(h)) > 0 })
	time.Sleep(1100 * time.Millisecond)
	if _, err := c.Write(bytes.Repeat(mp3Frame(1), 10)); err != nil {
		t.Fatal(err)
	}
	var timing *mount.Timing
	waitFor(t, "the timing to be recorded", func() bool {
		if st := h.mount.Status(); st.Source != nil {
			timing = st.Source.Timing
		}
		return timing != nil
	})
	// Twenty frames of 1152 samples at 44100 Hz.
	if want := time.Duration(20*1152) * time.Second / 44100; timing.Audio != want || timing.Speed <= 0 || timing.Estimated {
		t.Errorf("timing = %+v, want %s of audio, a speed and no drift estimate yet", *timing, want)
	}
}

func TestReportDrift(t *testing.T) {
	var logs bytes.Buffer
	events := &eventLog{}
	st := &streamer{log: slog.New(slog.NewTextHandler(&logs, nil)), driftLimit: 500, events: events, mount: "/live", remote: "192.0.2.1:5000"}
	st.reportDrift(800, 0, false)
	if logs.Len() != 0 {
		t.Errorf("a drift without an estimate was logged: %s", logs.String())
	}
	st.reportDrift(650, 12*time.Millisecond, true)
	if !strings.Contains(logs.String(), "it sends audio faster than real time, about 2.3 seconds per hour.") ||
		!strings.Contains(logs.String(), "id=SW-SOURCE-DRIFT drift_ppm=650 drift_warning_ppm=500 jitter=12ms") {
		t.Errorf("a drift of 650 ppm was logged as:\n%s", logs.String())
	}
	if got := events.get(); len(got) != 1 || got[0].Name != observe.EventSourceDrift || got[0].Mount != "/live" ||
		field(got[0], "remote") != "192.0.2.1:5000" || field(got[0], "drift_ppm") != "650" || field(got[0], "jitter") != "12ms" ||
		!strings.Contains(got[0].Message, "about 2.3 seconds per hour") {
		t.Errorf("a drift of 650 ppm sent the events %+v", got)
	}
	logs.Reset()
	st.reportDrift(700, 0, true)
	st.reportDrift(450, 0, true) // Above four fifths of the limit.
	if logs.Len() != 0 {
		t.Errorf("a drift that stayed high was logged again: %s", logs.String())
	}
	st.reportDrift(300, 0, true)
	if !strings.Contains(logs.String(), "back within drift_warning_ppm") {
		t.Errorf("the return within the limit was not logged: %s", logs.String())
	}
	logs.Reset()
	st.reportDrift(-900, 0, true)
	if !strings.Contains(logs.String(), "it sends audio slower than real time, about 3.2 seconds per hour.") {
		t.Errorf("a slow clock was logged as:\n%s", logs.String())
	}
}

// unpacedFrames returns seconds of MPEG audio frames, about 38 a second.
func unpacedFrames(seconds int) []byte {
	return bytes.Repeat(mp3Frame(1), seconds*44100/1152)
}

// TestSourceUnpacedThrottled checks that a source sending audio more
// than unpaced_allowance ahead of real time is read at real-time pace.
func TestSourceUnpacedThrottled(t *testing.T) {
	h := newHarnessWith(t, 10*time.Second, func(mc *config.Mount) { mc.UnpacedAllowance = config.Duration(time.Second) })
	c := sourceConn(t, h, "audio/mpeg")
	start := time.Now()
	audio := unpacedFrames(6)
	go func() { _, _ = c.Write(audio) }() // The write blocks once Skywave throttles.
	total := len(audio) - 417             // The last frame waits for the next header.
	waitFor5s(t, "all the audio to be read", func() bool { return len(bytes.Join(chunks(h), nil)) >= total })
	// Six seconds of audio with a one-second allowance: reads after the
	// first wait until the audio is back within it. A read takes at most
	// frameBufferSize, about four seconds of this audio, so the last
	// one comes at least a second after the first.
	if d := time.Since(start); d < 900*time.Millisecond {
		t.Errorf("six seconds of audio were read within %s, despite a one-second allowance", d)
	}
	if !strings.Contains(h.logs.String(), "id=SW-SOURCE-UNPACED") || !strings.Contains(h.logs.String(), "reads it at real-time pace") {
		t.Errorf("the throttle was not logged:\n%s", h.logs.String())
	}
	if !slices.ContainsFunc(h.events.get(), func(e observe.Event) bool {
		return e.Name == observe.EventSourceUnpaced && field(e, "speed") != ""
	}) {
		t.Errorf("the throttle sent no source_unpaced event: %+v", h.events.get())
	}
}

// TestSourceUnpacedRefused checks that a mount whose unpaced_source is
// refuse disconnects a source that runs too far ahead.
func TestSourceUnpacedRefused(t *testing.T) {
	h := newHarnessWith(t, 10*time.Second, func(mc *config.Mount) {
		mc.UnpacedAllowance, mc.UnpacedSource = config.Duration(time.Second), config.UnpacedRefuse
	})
	c := sourceConn(t, h, "audio/mpeg")
	if _, err := c.Write(unpacedFrames(3)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the source to be refused", func() bool {
		return strings.Contains(h.logs.String(), "the mount's unpaced_source is refuse.")
	})
	if !strings.Contains(h.logs.String(), "id=SW-SOURCE-UNPACED") {
		t.Errorf("the refusal has no message ID:\n%s", h.logs.String())
	}
	waitFor(t, "the source to be detached", func() bool { return h.mount.Feed() == nil })
	waitFor(t, "the end event", func() bool {
		return slices.ContainsFunc(h.events.get(), func(e observe.Event) bool {
			return e.Name == observe.EventSourceEnded && field(e, "reason") == "unpaced"
		})
	})
}

// waitFor5s is waitFor with a five-second limit.
func waitFor5s(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestOggSourceTags checks that the tags of a chained Ogg stream's
// comment header become the mount's extended metadata.
func TestOggSourceTags(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c := sourceConn(t, h, "audio/ogg")
	tags := []byte("OpusTags\x03\x00\x00\x00enc")
	fields := []string{"ARTIST=Example Artist", "TITLE=Example Song", "ALBUM=Example Album", "DATE=1997-05-20",
		"GENRE=Rock", "ISRC=USRW29600007", "ORGANIZATION=Example Label", "COMMENT=not kept"}
	tags = append(tags, byte(len(fields)), 0, 0, 0) //nolint:gosec // Eight fields.
	for _, f := range fields {
		tags = append(tags, byte(len(f)), 0, 0, 0) //nolint:gosec // Test fields are short.
		tags = append(tags, f...)
	}
	send(t, c, "%s", bytes.Join([][]byte{
		oggtest.Page(1, 0, oggtest.BOS, 0, false, []byte("OpusHead\x01\x02\x38\x01\x80\xbb\x00\x00\x00\x00\x00")),
		oggtest.Page(1, 1, 0, 0, false, tags),
		oggtest.Page(1, 2, oggtest.EOS, 960, false, []byte{0xFC}),
	}, nil))
	waitFor(t, "the link's metadata", func() bool { return h.mount.Output().Metadata() != nil })
	b := h.mount.Output().Metadata()
	want := []meta.Field{{Name: "album", Value: "Example Album"}, {Name: "artist", Value: "Example Artist"}, {Name: "genre", Value: "Rock"},
		{Name: "isrc", Value: "USRW29600007"}, {Name: "label", Value: "Example Label"}, {Name: "title", Value: "Example Song"}, {Name: "year", Value: "1997"}}
	if b.Title() != "Example Artist - Example Song" || !slices.Equal(b.Fields(), want) {
		t.Errorf("metadata = %q %v, want %v", b.Title(), b.Fields(), want)
	}
	if !strings.Contains(h.logs.String(), "fields=7") {
		t.Errorf("the field count was not logged:\n%s", h.logs.String())
	}
}

func TestTagsBlockYear(t *testing.T) {
	for date, want := range map[string]string{"1997-05-20": "1997", "2001": "2001", "97": "", "c. 1997": "", "": ""} {
		b, err := tagsBlock(codec.Tags{Title: "T", Date: date})
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		for _, f := range b.Fields() {
			if f.Name == "year" {
				got = f.Value
			}
		}
		if got != want {
			t.Errorf("DATE=%q gave year %q, want %q", date, got, want)
		}
	}
}

// TestSourceTypeRefused checks that a source declaring a Content-Type
// that listeners must not receive, such as a web page, is refused with
// status 415 before anything is attached, and logged.
func TestSourceTypeRefused(t *testing.T) {
	for _, ct := range []string{"text/html", "image/svg+xml", "application/javascript", "text/plain; charset=utf-8", "audio", "audio/"} {
		t.Run(ct, func(t *testing.T) {
			h := newHarness(t, 5*time.Second)
			c, br := h.dial(t)
			send(t, c, "SOURCE /live HTTP/1.0\r\nAuthorization: %s\r\nContent-Type: %s\r\n\r\n<script>", basic("source", password), ct)
			if got := readStatus(t, br); got != "HTTP/1.0 415 Unsupported Media Type" {
				t.Fatalf("a source declaring %q got %q, want 415", ct, got)
			}
			if ev := h.events.get(); len(ev) != 0 || received(h) != "" {
				t.Errorf("the refused source was attached to the mount: events %v, data %q", ev, received(h))
			}
			if !strings.Contains(h.logs.String(), "SW-SOURCE-TYPE-REFUSED") {
				t.Errorf("the refusal was not logged: %s", h.logs.String())
			}
		})
	}
}

// TestSourceSetupLimit checks that a source whose setup data, here fLaC
// markers without end, grows past maxSetup before any audio is
// disconnected instead of being collected for every listener to come.
func TestSourceSetupLimit(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c := sourceConn(t, h, "audio/flac")
	defer func() { _ = c.Close() }() // The server may have closed it first.
	if _, err := c.Write(bytes.Repeat([]byte("fLaC"), maxSetup/4+1)); err != nil {
		t.Logf("the server stopped reading the setup flood: %v", err)
	}
	waitFor(t, "the source to be disconnected", func() bool { return strings.Contains(h.logs.String(), "SW-SOURCE-STREAM-REFUSED") })
	if logs := h.logs.String(); !strings.Contains(logs, "setup data before its first audio takes more than 262144 bytes") {
		t.Errorf("the refusal does not give the reason:\n%s", logs)
	}
}
