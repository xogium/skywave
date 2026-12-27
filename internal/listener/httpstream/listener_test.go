// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package httpstream

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/audiofile/audiofiletest"
	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/auth/authtest"
	"github.com/xogium/skywave/internal/codec/mp3"
	"github.com/xogium/skywave/internal/codec/ogg"
	"github.com/xogium/skywave/internal/codec/ogg/oggtest"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/eventually"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/observe/observetest"
	"github.com/xogium/skywave/internal/stream"
)

// testMount returns a mount at /live with the given ring size, burst and
// listener limit.
func testMount(t *testing.T, bufferSize, burst, maxListeners int) *mount.Mount {
	t.Helper()
	return testMountWith(t, func(mc *config.Mount) {
		mc.BufferSize, mc.BurstSize, mc.MaxListeners = bufferSize, burst, maxListeners
	})
}

// testMountWith returns a mount at /live with the default settings as
// changed by change.
func testMountWith(t testing.TB, change func(*config.Mount)) *mount.Mount {
	t.Helper()
	hash := authtest.Hash(t, "secret")
	mc := config.Mount{MountSettings: config.DefaultMountSettings()}
	mc.Path, mc.SourcePasswordHash = "/live", hash
	change(&mc)
	reg, err := mount.NewRegistry(mc.MountSettings, []config.Mount{mc}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if mc.HLSRewind > 0 && mc.HLSRewindStorage == config.StorageDisk {
		cache := reg.HLSCache()
		if err := cache.Open(t.TempDir(), slog.New(slog.DiscardHandler)); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := cache.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	return reg.Lookup("/live")
}

// harness serves one mount's listeners over loopback TCP.
type harness struct {
	handler *Handler
	mount   *mount.Mount
	addr    string
	logs    *observetest.Logs
	cancel  context.CancelFunc
	// counters are the handler's counts.
	counters *observe.Counters
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	return newLimitedHarness(t, 100, 0)
}

// newLimitedHarness is newHarness with the given server and mount
// listener limits.
func newLimitedHarness(t *testing.T, serverMax, mountMax int) *harness {
	t.Helper()
	return newHarnessFor(t, testMount(t, 1<<20, 4, mountMax), serverMax)
}

// newHarnessFor serves m with a server-wide limit of serverMax listeners.
func newHarnessFor(t *testing.T, m *mount.Mount, serverMax int) *harness {
	t.Helper()
	h := &harness{mount: m, logs: &observetest.Logs{}, counters: &observe.Counters{}}
	log := observe.NewLogger(h.logs, observe.Options{Level: slog.LevelDebug})
	handler := NewHandler(Options{WriteTimeout: 5 * time.Second, SendBuffer: 8192, MaxListeners: serverMax}, auth.NewVerifier(2), h.counters, log)
	h.handler = handler
	life, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	var lc net.ListenConfig
	ln, err := lc.Listen(life, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	h.addr = ln.Addr().String()
	var handlers sync.WaitGroup
	srv := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			handlers.Add(1)
			defer handlers.Done()
			if remote := r.Header.Get(testRemoteHeader); remote != "" {
				r.RemoteAddr = remote
			}
			handler.Serve(life, w, r, h.mount)
		}),
	}
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = srv.Serve(ln) // Returns ErrServerClosed at cleanup.
	}()
	t.Cleanup(func() {
		cancel()
		_ = srv.Close() // Test cleanup.
		<-served
		handlers.Wait()
		handler.Wait()
	})
	return h
}

// get sends a request line for /live and returns the connection and a
// reader positioned after the response head, with the head.
func (h *harness) get(t *testing.T, requestLine string) (net.Conn, *bufio.Reader, string) {
	t.Helper()
	return h.getFrom(t, requestLine, "")
}

// testRemoteHeader, in a request to the harness, replaces the request's
// remote address, so that a test can send requests from many addresses
// over loopback.
const testRemoteHeader = "X-Test-Remote"

// getFrom is get, with the request coming from remote, an address and
// port, unless it is empty.
func (h *harness) getFrom(t *testing.T, requestLine, remote string) (net.Conn, *bufio.Reader, string) {
	t.Helper()
	var d net.Dialer
	c, err := d.DialContext(context.Background(), "tcp", h.addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if err := c.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	extra := ""
	if remote != "" {
		extra = testRemoteHeader + ": " + remote + "\r\n"
	}
	if _, err := fmt.Fprintf(c, "%s\r\nHost: example.com\r\nUser-Agent: test-player\r\n%s\r\n", requestLine, extra); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(c)
	var head strings.Builder
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("reading the response head failed after %q: %v", head.String(), err)
		}
		head.WriteString(line)
		if line == "\r\n" {
			return c, br, head.String()
		}
	}
}

func readN(t *testing.T, br *bufio.Reader, n int) string {
	t.Helper()
	buf := make([]byte, n)
	if _, err := io.ReadFull(br, buf); err != nil {
		t.Fatalf("reading %d bytes of stream failed: %v", n, err)
	}
	return string(buf)
}

func TestNoSource(t *testing.T) {
	h := newHarness(t)
	_, br, head := h.get(t, "GET /live HTTP/1.1")
	if !strings.HasPrefix(head, "HTTP/1.1 404 Not Found\r\n") {
		t.Fatalf("head = %q, want 404", head)
	}
	if body := readN(t, br, len("This mount has no source.\n")); body != "This mount has no source.\n" {
		t.Errorf("body = %q", body)
	}
}

func TestStream(t *testing.T) {
	h := newHarness(t)
	src, err := h.mount.Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	// The burst is 4 bytes, so the listener starts at the newest chunk
	// that brings it to at least 4 bytes: "cd" and "ef".
	src.Write([]byte("ab"))
	src.Write([]byte("cd"))
	src.Write([]byte("ef"))

	_, br, head := h.get(t, "GET /live HTTP/1.1")
	for _, want := range []string{"HTTP/1.1 200 OK\r\n", "Content-Type: audio/mpeg\r\n", "X-Content-Type-Options: nosniff\r\n", "Content-Security-Policy: default-src 'none'; media-src 'self'; form-action 'none'; base-uri 'none'\r\n", "Cache-Control: max-age=0, no-cache, no-store\r\n", "Connection: close\r\n", "Date: "} {
		if !strings.Contains(head, want) {
			t.Errorf("head lacks %q:\n%s", want, head)
		}
	}
	if strings.Contains(head, "\r\nicy-metaint:") {
		t.Errorf("a listener that did not ask for metadata is told to expect it:\n%s", head)
	}
	if got := readN(t, br, 4); got != "cdef" {
		t.Errorf("burst = %q, want cdef", got)
	}
	src.Write([]byte("live"))
	if got := readN(t, br, 4); got != "live" {
		t.Errorf("live data = %q, want live", got)
	}
	src.Close()
	if rest, err := io.ReadAll(br); err != nil || len(rest) != 0 {
		t.Errorf("after the source ended, read %q, %v; want EOF", rest, err)
	}
	eventually.True(t, 5*time.Second, "the end to be logged", func() bool {
		return strings.Contains(h.logs.String(), "INFO A listener was disconnected because the stream it was playing ended. mount=/live")
	})
	if n := h.counters.ListenerConnections.Load(); n != 1 {
		t.Errorf("%d listener connections were counted, want 1", n)
	}
	if n := h.counters.ListenerSentBytes.Value(); n < uint64(len(head)+8) {
		t.Errorf("%d bytes sent were counted, want at least the head and 8 bytes of stream", n)
	}
	for _, want := range []string{"user_agent=test-player", "bytes="} {
		if !strings.Contains(h.logs.String(), want) {
			t.Errorf("logs lack %q:\n%s", want, h.logs.String())
		}
	}
}

func TestHTTP10AndHead(t *testing.T) {
	h := newHarness(t)
	src, err := h.mount.Attach("audio/ogg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	src.Write([]byte("data"))

	_, br, head := h.get(t, "GET /live HTTP/1.0")
	if !strings.HasPrefix(head, "HTTP/1.0 200 OK\r\n") {
		t.Errorf("head = %q, want an HTTP/1.0 status line", head)
	}
	if got := readN(t, br, 4); got != "data" {
		t.Errorf("stream = %q", got)
	}

	_, br, head = h.get(t, "HEAD /live HTTP/1.1")
	if !strings.Contains(head, "Content-Type: audio/ogg\r\n") {
		t.Errorf("HEAD head = %q", head)
	}
	if rest, err := io.ReadAll(br); err != nil || len(rest) != 0 {
		t.Errorf("HEAD body = %q, %v; want none", rest, err)
	}
}

func TestShutdownDisconnects(t *testing.T) {
	h := newHarness(t)
	src, err := h.mount.Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	_, br, _ := h.get(t, "GET /live HTTP/1.1")
	h.cancel()
	if _, err := io.ReadAll(br); err != nil {
		t.Errorf("reading after shutdown: %v, want EOF", err)
	}
	eventually.True(t, 5*time.Second, "the shutdown to be logged", func() bool {
		return strings.Contains(h.logs.String(), "A listener was disconnected because Skywave is shutting down.")
	})
}

// heldLog is a log that holds every line back until release is closed,
// and counts the goroutines that wait to write one.
type heldLog struct {
	slog.Handler
	release chan struct{}
	waiting atomic.Int32
}

func (l *heldLog) Handle(ctx context.Context, r slog.Record) error {
	l.waiting.Add(1)
	defer l.waiting.Add(-1)
	<-l.release
	return l.Handler.Handle(ctx, r)
}

// TestLeaveBeforeLog has many listeners leave while the log takes no
// lines: their connections must be closed and they must no longer count
// as listeners, only a few of them may wait within the logger, and every
// line must be written in the end.
func TestLeaveBeforeLog(t *testing.T) {
	const listeners = 5 * maxLogTurns
	h := newHarnessFor(t, testMountWith(t, func(mc *config.Mount) { mc.ReconnectGrace = 0 }), listeners)
	held := &heldLog{Handler: observe.NewTextHandler(h.logs, nil), release: make(chan struct{})}
	h.handler.log = slog.New(held)
	letGo := sync.OnceFunc(func() { close(held.release) })
	defer letGo()
	src, err := h.mount.Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	src.Write([]byte("data"))
	readers := make([]*bufio.Reader, listeners)
	for i := range readers {
		_, readers[i], _ = h.get(t, "GET /live HTTP/1.1")
	}
	eventually.True(t, 5*time.Second, "every listener to be counted", func() bool { return h.handler.Listeners() == listeners })
	src.Close()
	for _, br := range readers {
		if _, err := io.Copy(io.Discard, br); err != nil {
			t.Fatalf("a connection was not closed while the log took no lines: %v", err)
		}
	}
	eventually.True(t, 5*time.Second, "listeners who left to be uncounted while the log takes no lines", func() bool { return h.handler.Listeners() == 0 })
	eventually.True(t, 5*time.Second, "every turn at the log to be taken", func() bool { return held.waiting.Load() == maxLogTurns })
	time.Sleep(20 * time.Millisecond) // Time for one more than allowed to come.
	if n := held.waiting.Load(); n != maxLogTurns {
		t.Errorf("%d goroutines waited within the logger, want %d", n, maxLogTurns)
	}
	letGo()
	h.handler.Wait()
	if n := strings.Count(h.logs.String(), "the stream it was playing ended"); n != listeners {
		t.Errorf("%d lines say that a listener left, want %d", n, listeners)
	}
}

func TestListenerLimits(t *testing.T) {
	tests := []struct {
		name                            string
		serverMax, mountMax, addressMax int
		body, limit                     string
	}{
		{name: "server", serverMax: 1, mountMax: 0, body: "This server has reached its listener limit.\n", limit: "limit=server.max_listeners"},
		{name: "mount", serverMax: 100, mountMax: 1, body: "This mount has reached its listener limit.\n", limit: "limit=mount.max_listeners"},
		{name: "address", serverMax: 100, mountMax: 0, addressMax: 1, body: "This server has reached its listener limit for your address.\n", limit: "limit=server.max_listeners_per_address"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newLimitedHarness(t, tt.serverMax, tt.mountMax)
			h.handler.SetOptions(Options{WriteTimeout: 5 * time.Second, SendBuffer: 8192, MaxListeners: tt.serverMax, MaxListenersPerAddress: tt.addressMax})
			src, err := h.mount.Attach("audio/mpeg", func(error) {})
			if err != nil {
				t.Fatal(err)
			}
			defer src.Close()
			first, _, head := h.get(t, "GET /live HTTP/1.1")
			if !strings.HasPrefix(head, "HTTP/1.1 200 OK") {
				t.Fatalf("first listener head = %q", head)
			}
			_, br, head := h.get(t, "GET /live HTTP/1.1")
			if !strings.HasPrefix(head, "HTTP/1.1 503 Service Unavailable\r\n") {
				t.Fatalf("second listener head = %q, want 503", head)
			}
			if body := readN(t, br, len(tt.body)); body != tt.body {
				t.Errorf("body = %q, want %q", body, tt.body)
			}
			if !strings.Contains(h.logs.String(), "id=SW-LISTENER-LIMIT") || !strings.Contains(h.logs.String(), tt.limit) {
				t.Errorf("logs lack the refusal with %s:\n%s", tt.limit, h.logs.String())
			}
			// HEAD requests are not counted.
			if _, _, head := h.get(t, "HEAD /live HTTP/1.1"); !strings.HasPrefix(head, "HTTP/1.1 200 OK") {
				t.Errorf("HEAD at the limit = %q, want 200", head)
			}

			// Once the first listener leaves, its place is free.
			_ = first.Close()
			src.Write([]byte("x")) // The server notices the closed connection when it writes.
			eventually.True(t, 5*time.Second, "the first listener to be uncounted", func() bool {
				src.Write([]byte("x"))
				return h.handler.Listeners() == 0 && h.mount.Listeners() == 0
			})
			if _, _, head := h.get(t, "GET /live HTTP/1.1"); !strings.HasPrefix(head, "HTTP/1.1 200 OK") {
				t.Errorf("listener after a place was freed = %q, want 200", head)
			}
		})
	}
}

func TestSetOptions(t *testing.T) {
	h := newLimitedHarness(t, 1, 0)
	src, err := h.mount.Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if _, _, head := h.get(t, "GET /live HTTP/1.1"); !strings.HasPrefix(head, "HTTP/1.1 200 OK") {
		t.Fatalf("first listener head = %q", head)
	}
	h.handler.SetOptions(Options{WriteTimeout: time.Second, SendBuffer: 8192, MaxListeners: 2})
	if got := time.Duration(h.handler.writeTimeout.Load()); got != time.Second {
		t.Errorf("write timeout = %v, want 1s", got)
	}
	if _, _, head := h.get(t, "GET /live HTTP/1.1"); !strings.HasPrefix(head, "HTTP/1.1 200 OK") {
		t.Errorf("a listener within the raised limit got %q", head)
	}
	if _, _, head := h.get(t, "GET /live HTTP/1.1"); !strings.HasPrefix(head, "HTTP/1.1 503") {
		t.Errorf("a listener beyond the raised limit got %q", head)
	}
}

// timeoutOf returns a write timeout holder set to d.
func timeoutOf(d time.Duration) *atomic.Int64 {
	var t atomic.Int64
	t.Store(int64(d))
	return &t
}

// pipeListener returns a listener writing to one end of a pipe, and the
// other end.
func pipeListener(t *testing.T, timeout time.Duration) (*listener, net.Conn) {
	t.Helper()
	server, client := net.Pipe()
	t.Cleanup(func() {
		_ = server.Close()
		_ = client.Close()
	})
	return &listener{sent: &observe.Counter{}, mount: testMountWith(t, func(*config.Mount) {}), conn: server, timeout: timeoutOf(timeout), since: time.Now()}, client
}

func TestLaggedListener(t *testing.T) {
	ring := stream.NewRing(16, 4, time.Millisecond)
	ring.Append([]byte("aaaa"))
	l, client := pipeListener(t, 5*time.Second)
	reader := ring.NewReader(4)
	done := make(chan error, 1)
	l.reader = reader
	go func() { done <- l.run(context.Background(), 0, []byte("H")) }()

	// net.Pipe has no buffer. Once "H" has been read, the listener has
	// taken its first slices from the ring and is blocked sending
	// "aaaa"; the ring then moves past everything it has seen.
	if _, err := io.ReadFull(client, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	for i := range 8 {
		c := byte('b' + i)
		ring.Append([]byte{c, c, c, c})
	}
	go func() { _, _ = io.Copy(io.Discard, client) }()
	select {
	case err := <-done:
		if !errors.Is(err, stream.ErrLagged) {
			t.Errorf("run returned %v, want ErrLagged", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("run did not notice that the listener fell behind")
	}
}

func TestStalledListener(t *testing.T) {
	ring := stream.NewRing(1<<10, 16, time.Millisecond)
	ring.Append([]byte("data"))
	l, _ := pipeListener(t, 50*time.Millisecond)
	l.reader = ring.NewReader(4)
	err := l.run(context.Background(), 0, []byte("H"))
	if !errors.Is(err, errStalled) {
		t.Errorf("run returned %v, want errStalled", err)
	}
}

func TestRunStopsWhenLifeEnds(t *testing.T) {
	ring := stream.NewRing(1<<10, 16, time.Millisecond)
	l, client := pipeListener(t, 5*time.Second)
	life, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	l.reader = ring.NewReader(0)
	go func() { done <- l.run(life, 0, []byte("H")) }()
	if _, err := io.ReadFull(client, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("run returned %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("run did not stop when its context ended")
	}
}

func TestWriteReleasesChunks(t *testing.T) {
	ring := stream.NewRing(1<<10, 16, time.Millisecond)
	ring.Append([]byte("data"))
	ring.Close()
	l, client := pipeListener(t, 5*time.Second)
	go func() { _, _ = io.Copy(io.Discard, client) }()
	l.reader = ring.NewReader(4)
	if err := l.run(context.Background(), 0, []byte("H")); !errors.Is(err, stream.ErrEnded) {
		t.Fatalf("run returned %v, want ErrEnded", err)
	}
	if l.bytes != 5 {
		t.Errorf("bytes = %d, want 5", l.bytes)
	}
	for i, b := range l.vec[:cap(l.vec)] {
		if b != nil {
			t.Errorf("vec[%d] still refers to sent data", i)
		}
	}
}

// TestWriteDoesNotAllocate checks that sending ring data to a listener
// over TCP allocates nothing, since it happens for every listener on
// every wake-up.
func TestWriteDoesNotAllocate(t *testing.T) {
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close() //nolint:errcheck // Test cleanup.
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			close(accepted)
			return
		}
		accepted <- c
	}()
	var d net.Dialer
	client, err := d.DialContext(context.Background(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close() //nolint:errcheck // Test cleanup.
	go func() { _, _ = io.Copy(io.Discard, client) }()
	server, ok := <-accepted
	if !ok {
		t.Fatal("accept failed")
	}
	defer server.Close() //nolint:errcheck // Test cleanup.

	l := &listener{sent: &observe.Counter{}, conn: server, timeout: timeoutOf(5 * time.Second), vec: make([][]byte, 0, 8)}
	chunk := make([]byte, 1024)
	allocs := testing.AllocsPerRun(200, func() {
		l.vec = append(l.vec, chunk, chunk)
		if err := l.write(); err != nil {
			t.Fatal(err)
		}
	})
	if allocs != 0 {
		t.Errorf("listener.write allocates %.1f times per call, want 0", allocs)
	}
}

// TestWriteManySlices checks that a burst of more slices than one
// vectored write takes arrives whole and in order.
func TestWriteManySlices(t *testing.T) {
	for _, count := range []int{1, writeSlices - 1, writeSlices, writeSlices + 1, 5*writeSlices + 3} {
		client, server := net.Pipe()
		received := make(chan []byte, 1)
		go func() {
			data, _ := io.ReadAll(client) // What arrived is compared below.
			received <- data
		}()
		l := &listener{sent: &observe.Counter{}, conn: server, timeout: timeoutOf(5 * time.Second)}
		var want []byte
		for i := range count {
			piece := []byte{byte(i), byte(i >> 8)}
			want = append(want, piece...)
			l.vec = append(l.vec, piece)
		}
		if err := l.write(); err != nil {
			t.Fatal(err)
		}
		if err := server.Close(); err != nil {
			t.Fatal(err)
		}
		if got := <-received; !bytes.Equal(got, want) {
			t.Errorf("of %d slices, %d bytes arrived that differ from the %d sent", count, len(got), len(want))
		}
		if l.bytes != int64(len(want)) || len(l.vec) != 0 {
			t.Errorf("after %d slices, %d bytes are counted and %d slices are left, want %d and none", count, l.bytes, len(l.vec), len(want))
		}
	}
}

func TestRecoverPanic(t *testing.T) {
	var logs observetest.Logs
	h := NewHandler(Options{}, auth.NewVerifier(1), &observe.Counters{}, observe.NewLogger(&logs, observe.Options{}))
	m := testMount(t, 1<<20, 0, 0)
	h.active.Go(func() {
		defer h.recoverPanic(m, "192.0.2.1:5000")
		panic("broken")
	})
	h.Wait()
	for _, want := range []string{"ERROR A listener's stream panicked; its connection was closed.", "id=SW-HTTP-PANIC", "mount=/live", "remote=192.0.2.1:5000", "panic=broken", "stack="} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("logs lack %q:\n%s", want, logs.String())
		}
	}
}

func TestResponseHead(t *testing.T) {
	r, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://example.com/live", nil)
	if err != nil {
		t.Fatal(err)
	}
	head := string(responseHead(r, "audio/mpeg\r\nSet-Cookie: x=y", meta.StreamInfo{}, 0, place{}, ""))
	if strings.Contains(head, "Set-Cookie") || !strings.Contains(head, "Content-Type: application/octet-stream\r\n") {
		t.Errorf("a content type with a line break was written as it is:\n%s", head)
	}
	if !strings.HasSuffix(head, "\r\n\r\n") {
		t.Errorf("head does not end with an empty line: %q", head)
	}
}

// readBlock reads one ICY metadata block and returns its text without
// the zero padding.
func readBlock(t *testing.T, br *bufio.Reader) string {
	t.Helper()
	n, err := br.ReadByte()
	if err != nil {
		t.Fatalf("reading the metadata length byte failed: %v", err)
	}
	return strings.TrimRight(readN(t, br, int(n)*16), "\x00")
}

func TestICYMetadata(t *testing.T) {
	h := newHarnessFor(t, testMountWith(t, func(mc *config.Mount) { mc.BurstSize, mc.IcyMetaint = 0, 8 }), 100)
	src, err := h.mount.Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	_, br, head := h.get(t, "GET /live HTTP/1.1\r\nIcy-MetaData: 1")
	if !strings.Contains(head, "\r\nicy-metaint: 8\r\n") {
		t.Fatalf("head lacks icy-metaint: 8:\n%s", head)
	}
	src.Write([]byte("0123"))
	src.Write([]byte("4567abcdefgh"))
	if got := readN(t, br, 8); got != "01234567" {
		t.Errorf("first interval = %q", got)
	}
	if got := readBlock(t, br); got != "" {
		t.Errorf("block before any title = %q, want an empty block", got)
	}
	if got := readN(t, br, 4); got != "abcd" {
		t.Errorf("second interval starts %q", got)
	}

	// That interval's data is already sent, so its block was decided
	// before the title is set below; the title goes in the next block.
	if got := readN(t, br, 4); got != "efgh" {
		t.Errorf("second interval ends %q", got)
	}
	if got := readBlock(t, br); got != "" {
		t.Errorf("second block = %q, want an empty block", got)
	}
	h.mount.Feed().SetMetadata(meta.NewBlock("Artist - Song"))
	src.Write([]byte("ijklmnopqrstuvwx"))
	if got := readN(t, br, 8); got != "ijklmnop" {
		t.Errorf("third interval = %q", got)
	}
	if got := readBlock(t, br); got != "StreamTitle='Artist - Song';" {
		t.Errorf("block after the title was set = %q", got)
	}
	if got := readN(t, br, 8); got != "qrstuvwx" {
		t.Errorf("fourth interval = %q", got)
	}
	if got := readBlock(t, br); got != "StreamTitle='Artist - Song';" {
		t.Errorf("second block with the title = %q, want the title again", got)
	}
	src.Write([]byte("yz012345"))
	if got := readN(t, br, 8); got != "yz012345" {
		t.Errorf("fifth interval = %q", got)
	}
	if got := readBlock(t, br); got != "" {
		t.Errorf("third block with an unchanged title = %q, want an empty block", got)
	}
	h.mount.Feed().SetMetadata(meta.NewBlock("Artist - Next"))
	src.Write([]byte("6789ABCDEFGHIJKL"))
	for i := range 2 {
		readN(t, br, 8)
		if got := readBlock(t, br); got != "StreamTitle='Artist - Next';" {
			t.Errorf("block %d after a change = %q, want the new title", i+1, got)
		}
	}
}

// TestICYJoinMidSong checks that a listener joining in the middle of a
// song, at the start of the burst it is sent, receives that song's title
// in its first block, and the next song's once it reaches it.
// TestListenerRecord checks that a connected listener is listed on its
// mount with its address, user agent and the bytes sent to it, and is
// removed when it leaves.
func TestListenerRecord(t *testing.T) {
	h := newHarness(t)
	src, err := h.mount.Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	src.Write([]byte("abcd"))
	c, br, _ := h.get(t, "GET /live HTTP/1.1")
	readN(t, br, 4)
	var got []mount.ListenerInfo
	eventually.True(t, 5*time.Second, "the listener's record to count what was sent", func() bool {
		got = h.mount.ListListeners()
		return len(got) == 1 && got[0].Sent > 4
	})
	if got[0].UserAgent != "test-player" || got[0].Remote != c.LocalAddr().String() || got[0].ID == 0 {
		t.Errorf("the listener's record is %+v, want user agent test-player from %s", got[0], c.LocalAddr())
	}
	_ = c.Close()
	// The server notices the close when it next writes.
	eventually.True(t, 5*time.Second, "the listener's record to be removed", func() bool {
		src.Write([]byte("more"))
		return len(h.mount.ListListeners()) == 0
	})
}

// TestListenerKicked checks that a listener an administrator disconnects
// has its connection closed and is logged as such.
func TestListenerKicked(t *testing.T) {
	h := newHarness(t)
	src, err := h.mount.Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	src.Write([]byte("abcd"))
	_, br, _ := h.get(t, "GET /live HTTP/1.1")
	readN(t, br, 4)
	var listeners []mount.ListenerInfo
	eventually.True(t, 5*time.Second, "the listener's record", func() bool {
		listeners = h.mount.ListListeners()
		return len(listeners) == 1
	})
	if !h.mount.Kick(listeners[0].ID) {
		t.Fatal("Kick found no listener")
	}
	if rest, err := io.ReadAll(br); err != nil || len(rest) != 0 {
		t.Errorf("after the kick the listener read %q, %v; want the connection closed", rest, err)
	}
	eventually.True(t, 5*time.Second, "the kick to be logged", func() bool {
		return strings.Contains(h.logs.String(), "A listener was disconnected by an administrator.")
	})
	eventually.True(t, 5*time.Second, "the listener's record to be removed", func() bool { return len(h.mount.ListListeners()) == 0 })
	if h.mount.Kick(listeners[0].ID) {
		t.Error("Kick found the listener again after it left")
	}
}

// moveHarness serves listeners of /live from a registry that also has
// /other, both with no burst, and returns it with /other.
func moveHarness(t *testing.T) (*harness, *mount.Mount) {
	t.Helper()
	live := testMountWith(t, func(mc *config.Mount) { mc.BurstSize = 0 })
	other := live.Config()
	other.Path = "/other"
	reg, err := mount.NewRegistry(live.Config().MountSettings, []config.Mount{live.Config(), other}, 0)
	if err != nil {
		t.Fatal(err)
	}
	return newHarnessFor(t, reg.Lookup("/live"), 100), reg.Lookup("/other")
}

// attach attaches a source of contentType with key and setup to m.
func attach(t *testing.T, m *mount.Mount, contentType, key string, setup []byte) *mount.Source {
	t.Helper()
	src, err := m.Attach(contentType, func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(src.Close)
	src.SetKey(key)
	if setup != nil {
		src.SetSetup(stream.NewSetup(setup))
	}
	return src
}

// TestListenerMoves checks that a listener moved to another mount
// receives that mount's stream from its next chunk on, with what each
// format needs between the two: nothing for MPEG audio, no second
// STREAMINFO for native FLAC, and for Ogg a page ending the link the
// listener was receiving before the new link's header pages.
func TestListenerMoves(t *testing.T) {
	const opus = "codec=opus channels=2 mapping_family=0"
	oldPage := oggtest.Page(1, 2, 0, 960, false, []byte{1})
	newHead := oggtest.Page(2, 0, oggtest.BOS, 0, false, []byte("OpusHead"))
	newPage := oggtest.Page(2, 2, 0, 960, false, []byte{2})
	endPage := ogg.EndAfter(oldPage, opus)
	for _, tt := range []struct {
		name, contentType, key string
		setup                  [2][]byte
		before, after          [2][]byte
		// want is what the listener receives after the move.
		want []byte
	}{
		{"MPEG audio", "audio/mpeg", "codec=mpeg mpeg_version=1 layer=3 sample_rate=44100 channels=2",
			[2][]byte{}, [2][]byte{[]byte("L1"), []byte("O0")}, [2][]byte{[]byte("L2"), []byte("O1")}, []byte("O1")},
		{"native FLAC", "audio/flac", "codec=flac sample_rate=44100 channels=2 bits_per_sample=16",
			[2][]byte{[]byte("<L-info>"), []byte("<O-info>")}, [2][]byte{[]byte("L1"), []byte("O0")}, [2][]byte{[]byte("L2"), []byte("O1")}, []byte("O1")},
		{"Ogg", "audio/ogg", opus,
			[2][]byte{[]byte("<L-head>"), newHead}, [2][]byte{oldPage, oggtest.Page(2, 1, 0, 0, false, []byte{0})}, [2][]byte{[]byte("L2"), newPage},
			slices.Concat(endPage, newHead, newPage)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, other := moveHarness(t)
			live := attach(t, h.mount, tt.contentType, tt.key, tt.setup[0])
			dest := attach(t, other, tt.contentType, tt.key, tt.setup[1])
			dest.Write(tt.before[1])
			_, br, _ := h.get(t, "GET /live HTTP/1.1")
			live.Write(tt.before[0])
			first := append(append([]byte(nil), tt.setup[0]...), tt.before[0]...)
			if got := readN(t, br, len(first)); got != string(first) {
				t.Fatalf("before the move the listener read %q, want %q", got, first)
			}
			eventually.True(t, 5*time.Second, "the listener's record", func() bool { return h.mount.Listeners() == 1 })
			res, err := h.mount.MoveListeners(other)
			if err != nil || res.Moved != 1 {
				t.Fatalf("MoveListeners = %+v, %v", res, err)
			}
			eventually.True(t, 5*time.Second, "the move to be logged", func() bool {
				return strings.Contains(h.logs.String(), "A listener was moved to another mount.")
			})
			live.Write(tt.after[0])
			dest.Write(tt.after[1])
			if got := readN(t, br, len(tt.want)); got != string(tt.want) {
				t.Errorf("after the move the listener read %q, want %q", got, tt.want)
			}
			if other.Listeners() != 1 || h.mount.Listeners() != 0 {
				t.Errorf("after the move /other counts %d listeners and /live %d, want 1 and 0", other.Listeners(), h.mount.Listeners())
			}
		})
	}
}

func TestICYJoinMidSong(t *testing.T) {
	h := newHarnessFor(t, testMountWith(t, func(mc *config.Mount) { mc.BurstSize, mc.IcyMetaint = 8, 8 }), 100)
	src, err := h.mount.Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	src.SetMetadata(meta.NewBlock("One"))
	src.Write([]byte("11111111"))
	src.Write([]byte("1111111a"))
	_, br, _ := h.get(t, "GET /live HTTP/1.1\r\nIcy-MetaData: 1")
	if got := readN(t, br, 8); got != "1111111a" {
		t.Errorf("first interval = %q, want the burst from the middle of the song", got)
	}
	if got := readBlock(t, br); got != "StreamTitle='One';" {
		t.Errorf("first block = %q, want the title of the song the listener joined in", got)
	}
	src.SetMetadata(meta.NewBlock("Two"))
	src.Write([]byte("22222222"))
	if got := readN(t, br, 8); got != "22222222" {
		t.Errorf("second interval = %q", got)
	}
	if got := readBlock(t, br); got != "StreamTitle='Two';" {
		t.Errorf("second block = %q, want the next song's title", got)
	}
}

// TestICYBehindTitleChange checks that a listener behind the newest data
// when the title changes, here one that joined with a burst reaching
// back into the previous song, receives the previous song's title with
// that song's audio and the new title only with the new song's audio.
func TestICYBehindTitleChange(t *testing.T) {
	h := newHarnessFor(t, testMountWith(t, func(mc *config.Mount) { mc.BurstSize, mc.IcyMetaint = 24, 8 }), 100)
	src, err := h.mount.Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	src.SetMetadata(meta.NewBlock("One"))
	src.Write([]byte("1111aaaa"))
	src.Write([]byte("1111bbbb"))
	src.SetMetadata(meta.NewBlock("Two"))
	src.Write([]byte("2222aaaa"))
	_, br, _ := h.get(t, "GET /live HTTP/1.1\r\nIcy-MetaData: 1")
	// Each title goes in two blocks in a row, then empty blocks follow.
	for _, want := range []struct {
		data, block string
		write       bool
	}{
		{"1111aaaa", "StreamTitle='One';", false},
		{"1111bbbb", "StreamTitle='One';", false},
		{"2222aaaa", "StreamTitle='Two';", false},
		{"2222bbbb", "StreamTitle='Two';", true},
		{"2222cccc", "", true},
	} {
		if want.write {
			src.Write([]byte(want.data))
		}
		if got := readN(t, br, 8); got != want.data {
			t.Fatalf("interval = %q, want %q", got, want.data)
		}
		if got := readBlock(t, br); got != want.block {
			t.Errorf("block after %q = %q, want %q", want.data, got, want.block)
		}
	}
}

func TestICYOnHead(t *testing.T) {
	h := newHarnessFor(t, testMountWith(t, func(mc *config.Mount) { mc.IcyMetaint = 4096 }), 100)
	src, err := h.mount.Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	_, _, head := h.get(t, "HEAD /live HTTP/1.1\r\nIcy-MetaData: 1")
	if !strings.Contains(head, "\r\nicy-metaint: 4096\r\n") {
		t.Errorf("HEAD response lacks icy-metaint:\n%s", head)
	}
}

// TestMoveFLACBeforeFirstData checks that a listener moved while it was
// still waiting for its first chunk receives the STREAMINFO.
func TestMoveFLACBeforeFirstData(t *testing.T) {
	h, other := moveHarness(t)
	const key = "codec=flac sample_rate=44100 channels=2 bits_per_sample=16"
	live := attach(t, h.mount, "audio/flac", key, []byte("<live info>"))
	live.Write([]byte("L0"))
	dest := attach(t, other, "audio/flac", key, []byte("<other info>"))
	dest.Write([]byte("O0"))
	_, br, _ := h.get(t, "GET /live HTTP/1.1")
	if res, err := h.mount.MoveListeners(other); err != nil || res.Moved != 1 {
		t.Fatalf("MoveListeners = %+v, %v", res, err)
	}
	// Until the listener has switched, a chunk would be missed.
	const want = "<other info>O1"
	got := make(chan string, 1)
	go func() { got <- readN(t, br, len(want)) }()
	for {
		select {
		case s := <-got:
			if s != want {
				t.Errorf("the listener received %q first, want %q", s, want)
			}
			return
		case <-time.After(20 * time.Millisecond):
			dest.Write([]byte("O1"))
		}
	}
}

// TestMoveMP3Seam checks that the first MP3 frames a moved listener
// receives do not refer to data of frames it was never sent.
func TestMoveMP3Seam(t *testing.T) {
	h, other := moveHarness(t)
	live := newLiveSource(t, h.mount, audiofiletest.MP3(50))
	live.play(1)
	dest := newLiveSource(t, other, audiofiletest.MP3(100))
	dest.play(10)
	_, br, _ := h.get(t, "GET /live HTTP/1.1")
	live.play(1)
	readN(t, br, 417)
	if res, err := h.mount.MoveListeners(other); err != nil || res.Moved != 1 {
		t.Fatalf("MoveListeners = %+v, %v", res, err)
	}
	const frames = 4
	got := make(chan string, 1)
	go func() { got <- readN(t, br, frames*417) }()
	for {
		select {
		case s := <-got:
			b := []byte(s)
			if !mp3.Silent(b[:417]) || !mp3.Standalone(b[:417]) {
				t.Error("the first frame after the move refers to data the listener does not have")
			}
			whole := units(dest.file.Units)
			if at := bytes.Index(whole, b[40:417]) / 417 * 417; !bytes.Equal(b[2*417:], whole[at+2*417:at+frames*417]) {
				t.Error("the frames after the first two are not the stream's own")
			}
			return
		case <-time.After(20 * time.Millisecond):
			if dest.next < 95 {
				dest.play(1)
			}
		}
	}
}

// TestMoveToChangedStream checks that a listener still in a write when it
// is moved does not switch to a stream that took the place of the one the
// move was checked with and cannot follow its own.
func TestMoveToChangedStream(t *testing.T) {
	h, other := moveHarness(t)
	live := newLiveSource(t, h.mount, audiofiletest.MP3(50))
	live.play(1)
	dest := newLiveSource(t, other, audiofiletest.MP3(50))
	dest.play(1)
	l, client := pipeListener(t, 5*time.Second)
	l.log = slog.New(slog.DiscardHandler)
	l.mount, l.format = h.mount, "mpeg"
	l.rec = mount.NewListener("192.0.2.1:1", "player", func(error) {})
	if !h.mount.AddListener(l.rec) {
		t.Fatal("the mount refused the listener")
	}
	l.reader, _, _ = h.mount.Output().Join(1)
	done := make(chan error, 1)
	go func() { done <- l.run(context.Background(), 0, []byte("H")) }()
	if _, err := io.ReadFull(client, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	if res, err := h.mount.MoveListeners(other); err != nil || res.Moved != 1 {
		t.Fatalf("MoveListeners = %+v, %v", res, err)
	}
	dest.src.Close()
	aac := newLiveSource(t, other, audiofiletest.ADTS(50))
	aac.play(1)
	go func() { _, _ = io.Copy(io.Discard, client) }() // Ends with the test.
	select {
	case err := <-done:
		var refused *mount.MoveError
		if !errors.As(err, &refused) || !strings.Contains(err.Error(), "changed before it could switch") {
			t.Errorf("the listener ended with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("the listener went on with a stream in another format")
	}
}

func TestSplice(t *testing.T) {
	block := meta.NewBlock("T")
	s := &icyState{title: block, interval: 5, until: 5, none: []byte{0}}
	data := [][]byte{[]byte("abc"), []byte("defghijklmn"), []byte("o"), []byte("pqrst")}
	var got []byte
	for _, part := range s.splice(nil, data) {
		got = append(got, part...)
	}
	b := string(block.Bytes())
	// The title goes in two blocks, then empty ones follow.
	want := "abcde" + b + "fghij" + b + "klmno\x00pqrst\x00"
	if string(got) != want {
		t.Errorf("splice produced %q, want %q", got, want)
	}
	if s.until != 5 {
		t.Errorf("until = %d after a block, want 5", s.until)
	}

	untitled := &icyState{interval: 2, until: 2, none: []byte{0}}
	got = got[:0]
	for _, part := range untitled.splice(nil, [][]byte{[]byte("abcd")}) {
		got = append(got, part...)
	}
	if string(got) != "ab\x00cd\x00" {
		t.Errorf("splice without a title produced %q, want empty blocks", got)
	}

	// Data without metadata after data with some, as after a pre-roll,
	// clears the title that the player shows, once.
	s = &icyState{title: block, interval: 1, until: 1, none: []byte{0}}
	s.splice(nil, [][]byte{[]byte("abc")})
	s.title = nil
	got = got[:0]
	for _, part := range s.splice(nil, [][]byte{[]byte("defg")}) {
		got = append(got, part...)
	}
	clears := string(meta.NewBlock("").Bytes())
	if want := "d" + clears + "e" + clears + "f\x00g\x00"; !strings.Contains(clears, "StreamTitle='';") || string(got) != want {
		t.Errorf("splice after the metadata ended produced %q, want %q", got, want)
	}
}

func TestICYWriteDoesNotAllocate(t *testing.T) {
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close() //nolint:errcheck // Test cleanup.
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			close(accepted)
			return
		}
		accepted <- c
	}()
	var d net.Dialer
	client, err := d.DialContext(context.Background(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close() //nolint:errcheck // Test cleanup.
	go func() { _, _ = io.Copy(io.Discard, client) }()
	server, ok := <-accepted
	if !ok {
		t.Fatal("accept failed")
	}
	defer server.Close() //nolint:errcheck // Test cleanup.

	l := &listener{sent: &observe.Counter{}, conn: server, timeout: timeoutOf(5 * time.Second), vec: make([][]byte, 0, 8), spare: make([][]byte, 0, 8),
		icy: &icyState{title: meta.NewBlock("T"), interval: 1000, until: 1000, none: []byte{0}}}
	chunk := make([]byte, 1024)
	allocs := testing.AllocsPerRun(200, func() {
		l.vec = append(l.vec, chunk, chunk)
		l.spare = l.icy.splice(l.spare[:0], l.vec)
		clear(l.vec)
		l.vec, l.spare = l.spare, l.vec[:0]
		if err := l.write(); err != nil {
			t.Fatal(err)
		}
	})
	if allocs != 0 {
		t.Errorf("an ICY listener's write allocates %.1f times per call, want 0", allocs)
	}
}

func TestStreamInfoHeaders(t *testing.T) {
	h := newHarnessFor(t, testMountWith(t, func(mc *config.Mount) {
		mc.IcyMetaint = 16000
		mc.StreamGenre, mc.StreamPublic = "Configured genre", config.PublicNo
	}), 100)
	src, err := h.mount.Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	src.SetKey("codec=mpeg mpeg_version=1 layer=3 sample_rate=44100 channels=2")
	src.SetInfo(meta.StreamInfo{Name: "Example FM", Description: "All day", Genre: "Declared genre", URL: "https://example.com/", Public: "1", Bitrate: 128})
	src.Write([]byte("frame"))
	_, _, head := h.get(t, "GET /live HTTP/1.1\r\nIcy-MetaData: 1")
	lines := strings.Split(strings.TrimSuffix(head, "\r\n\r\n"), "\r\n")
	var names []string
	for _, l := range lines[1:] {
		name, _, _ := strings.Cut(l, ":")
		names = append(names, name)
	}
	wantOrder := []string{"Server", "Content-Type", "icy-br", "ice-audio-info", "icy-description", "icy-genre", "icy-name", "icy-pub",
		"icy-samplerate", "icy-channels", "icy-url", "Accept-Ranges", "X-Content-Type-Options", "Content-Security-Policy", "icy-metaint", "Skywave-Timeline", "Skywave-Position",
		"Cache-Control", "Pragma", "Access-Control-Allow-Origin", "Access-Control-Expose-Headers", "Connection", "Date", "Expires"}
	if !slices.Equal(names, wantOrder) {
		t.Errorf("header lines are\n%q\nwant\n%q", names, wantOrder)
	}
	for _, want := range []string{
		"\r\nServer: Skywave\r\n", "\r\nicy-br: 128\r\n", "\r\nice-audio-info: channels=2;samplerate=44100;bitrate=128\r\n", "\r\nicy-description: All day\r\n",
		"\r\nicy-genre: Configured genre\r\n", "\r\nicy-name: Example FM\r\n", "\r\nicy-pub: 0\r\n", "\r\nicy-samplerate: 44100\r\n",
		"\r\nicy-channels: 2\r\n", "\r\nicy-url: https://example.com/\r\n", "\r\nAccept-Ranges: none\r\n",
		"\r\nCache-Control: max-age=0, no-cache, no-store\r\n", "\r\nPragma: no-cache\r\n", "\r\nAccess-Control-Allow-Origin: *\r\n",
		"\r\nAccess-Control-Expose-Headers: " + exposedHeaders + "\r\n",
		"\r\nSkywave-Timeline: " + h.mount.Output().TimelineID() + "\r\n", "\r\nSkywave-Position: 0.000\r\n",
	} {
		if !strings.Contains(head, want) {
			t.Errorf("head lacks %q:\n%s", strings.TrimSpace(want), head)
		}
	}
}

// TestPositionHeaders checks that a listener is told where the first
// audio it receives is on its mount's timeline, unless the mount keeps
// no song log.
func TestPositionHeaders(t *testing.T) {
	for _, on := range []bool{true, false} {
		h := newHarnessFor(t, testMountWith(t, func(mc *config.Mount) {
			mc.BurstSize = 1
			if !on {
				mc.SongLog = 0
			}
		}), 100)
		src, err := h.mount.Attach("audio/mpeg", func(error) {})
		if err != nil {
			t.Fatal(err)
		}
		defer src.Close()
		for range 3 {
			src.WriteMedia([]byte("frame"), true, stream.Media{Samples: 11025, Rate: 44100})
		}
		_, _, head := h.get(t, "GET /live HTTP/1.1")
		if got := strings.Contains(head, "\r\nSkywave-Position: 0.500\r\n"); got != on || strings.Contains(head, "\r\nSkywave-Timeline: ") != on {
			t.Errorf("with the song log on %t, the head is\n%s", on, head)
		}
	}
}

func TestStreamInfoUnknownLeftOut(t *testing.T) {
	head := string(responseHead(httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/live", nil), "audio/aac", meta.StreamInfo{}, 0, place{}, ""))
	for _, absent := range []string{"\r\nicy-", "\r\nice-audio-info"} {
		if strings.Contains(head, absent) {
			t.Errorf("a stream that declares nothing has a %s header:\n%s", strings.TrimSpace(absent), head)
		}
	}
}

// TestResponseHeadAltSvc checks that the head of a stream on a
// connection taken over carries the Alt-Svc header the server set, and
// none when it set none or one that could end the line early.
func TestResponseHeadAltSvc(t *testing.T) {
	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/live", nil)
	head := string(responseHead(r, "audio/aac", meta.StreamInfo{}, 0, place{}, `h3=":8443"; ma=86400`))
	if !strings.Contains(head, "\r\nAlt-Svc: h3=\":8443\"; ma=86400\r\n") {
		t.Errorf("the head lacks the Alt-Svc header:\n%s", head)
	}
	for _, v := range []string{"", "h3=\":1\"\r\nSet-Cookie: x=y"} {
		if head := string(responseHead(r, "audio/aac", meta.StreamInfo{}, 0, place{}, v)); strings.Contains(head, "Alt-Svc") {
			t.Errorf("with Alt-Svc %q the head has one:\n%s", v, head)
		}
	}
}

// TestMoveFromReplacedStream checks that a listener still receiving a
// stream that another format has replaced on its mount is not moved to a
// stream of that format.
func TestMoveFromReplacedStream(t *testing.T) {
	h, other := moveHarness(t)
	live := newLiveSource(t, h.mount, audiofiletest.MP3(50))
	live.play(1)
	dest := newLiveSource(t, other, audiofiletest.ADTS(50))
	dest.play(1)
	l, client := pipeListener(t, 5*time.Second)
	l.log = slog.New(slog.DiscardHandler)
	l.mount, l.format = h.mount, "mpeg"
	l.rec = mount.NewListener("192.0.2.1:1", "player", func(error) {})
	if !h.mount.AddListener(l.rec) {
		t.Fatal("the mount refused the listener")
	}
	l.reader, _, _ = h.mount.Output().Join(1)
	done := make(chan error, 1)
	go func() { done <- l.run(context.Background(), 0, []byte("H")) }()
	if _, err := io.ReadFull(client, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	// The listener is in the write of its first frame.
	live.src.Close()
	aac := newLiveSource(t, h.mount, audiofiletest.ADTS(50))
	aac.play(1)
	if res, err := h.mount.MoveListeners(other); err != nil || res.Moved != 1 {
		t.Fatalf("MoveListeners = %+v, %v", res, err)
	}
	go func() { _, _ = io.Copy(io.Discard, client) }() // Ends with the test.
	select {
	case err := <-done:
		var refused *mount.MoveError
		if !errors.As(err, &refused) || !strings.Contains(err.Error(), "changed before it could switch") {
			t.Errorf("the listener ended with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("the listener went on with a stream in another format")
	}
}
