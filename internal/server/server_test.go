// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/observe"
)

// syncBuffer is a bytes.Buffer safe for concurrent writes and reads.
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

func mustNew(t *testing.T, cfg *config.Config, log *slog.Logger) *Server {
	t.Helper()
	s, err := New(cfg, log, Options{})
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	return s
}

// testHash is a valid argon2id hash with tiny parameters; no test
// authenticates against it.
const testHash = "$argon2id$v=19$m=64,t=1,p=1$c2FsdHNhbHRzYWx0c2FsdA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

// testConfig listens on n loopback ports chosen by the OS.
func testConfig(n int) *config.Config {
	cfg := config.Defaults()
	cfg.MountDefaults.SourcePasswordHash = testHash
	cfg.Server.Listen = nil
	for range n {
		cfg.Server.Listen = append(cfg.Server.Listen, "127.0.0.1:0")
	}
	cfg.Server.ShutdownTimeout = config.Duration(2 * time.Second)
	return &cfg
}

// start runs s in the background and returns its bound addresses and a
// channel that receives Run's result.
func start(ctx context.Context, t *testing.T, s *Server) ([]net.Addr, <-chan error) {
	t.Helper()
	ready := make(chan []net.Addr, 1)
	s.onListen = func(a []net.Addr) { ready <- a }
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	select {
	case addrs := <-ready:
		return addrs, done
	case err := <-done:
		t.Fatalf("Run returned before listening: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("the server did not start listening within 5 seconds")
	}
	return nil, nil
}

func wait(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return within 10 seconds of cancellation")
		return nil
	}
}

func TestServeAndShutdown(t *testing.T) {
	var logs syncBuffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addrs, done := start(ctx, t, mustNew(t, testConfig(2), observe.NewLogger(&logs, observe.Options{})))
	if len(addrs) != 2 {
		t.Fatalf("got %d listeners, want 2", len(addrs))
	}
	for _, a := range addrs {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+a.String()+"/stream", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET on %s failed: %v", a, err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound || string(body) != "Not found.\n" {
			t.Errorf("GET on %s = %d %q, want 404 \"Not found.\\n\"", a, resp.StatusCode, body)
		}
	}

	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v after cancellation, want nil", err)
	}
	for _, a := range addrs {
		d := net.Dialer{Timeout: time.Second}
		if c, err := d.DialContext(context.Background(), "tcp", a.String()); err == nil {
			_ = c.Close()
			t.Errorf("%s still accepts connections after shutdown", a)
		}
	}
	for _, want := range []string{"INFO Listening for connections. address=127.0.0.1:", "INFO Shutting down; waiting for open connections to finish. timeout=2s"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("logs do not contain %q:\n%s", want, logs.String())
		}
	}
}

// TestShutdownTimeout holds a connection open with a partial request head
// and checks that shutdown gives up on it after the configured timeout.
func TestShutdownTimeout(t *testing.T) {
	var logs syncBuffer
	cfg := testConfig(1)
	cfg.Server.ShutdownTimeout = config.Duration(200 * time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addrs, done := start(ctx, t, mustNew(t, cfg, observe.NewLogger(&logs, observe.Options{})))

	var d net.Dialer
	conn, err := d.DialContext(context.Background(), "tcp", addrs[0].String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close() //nolint:errcheck // Test cleanup.
	if _, err := conn.Write([]byte("GET / HTTP/1.1\r\nHost: example.com\r\n")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond) // Let the server read the partial head.

	began := time.Now()
	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v, want nil", err)
	}
	if elapsed := time.Since(began); elapsed > 5*time.Second {
		t.Errorf("shutdown took %s, want about 200ms", elapsed)
	}
	if !strings.Contains(logs.String(), "WARN Open connections did not finish within the shutdown timeout and were closed. id=SW-SHUTDOWN-TIMEOUT timeout=200ms") {
		t.Errorf("logs lack the shutdown timeout warning:\n%s", logs.String())
	}
}

// TestShutdownWaitsForTakenOverConnections streams from a SOURCE
// connection, which net/http no longer tracks once it is taken over, and
// checks that Run returns only after its handler has finished.
func TestShutdownWaitsForTakenOverConnections(t *testing.T) {
	var logs syncBuffer
	cfg := testConfig(1)
	hash, err := auth.HashPassword([]byte("secret"), auth.Params{Memory: 64, Time: 1, Threads: 1, SaltLen: 16, KeyLen: 32}, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	mc := config.Mount{MountSettings: config.DefaultMountSettings()}
	mc.Path, mc.SourcePasswordHash = "/live", hash
	cfg.Mounts = []config.Mount{mc}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addrs, done := start(ctx, t, mustNew(t, cfg, observe.NewLogger(&logs, observe.Options{})))

	var d net.Dialer
	conn, err := d.DialContext(context.Background(), "tcp", addrs[0].String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close() //nolint:errcheck // Test cleanup.
	cred := base64.StdEncoding.EncodeToString([]byte("source:secret"))
	if _, err := fmt.Fprintf(conn, "SOURCE /live HTTP/1.0\r\nAuthorization: Basic %s\r\n\r\ndata", cred); err != nil {
		t.Fatal(err)
	}
	status, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil || status != "HTTP/1.0 200 OK\r\n" {
		t.Fatalf("source status = %q, %v; want HTTP/1.0 200 OK", status, err)
	}

	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v, want nil", err)
	}
	if !strings.Contains(logs.String(), "The source was disconnected because Skywave is shutting down.") {
		t.Errorf("Run returned before the source's handler finished:\n%s", logs.String())
	}
}

// TestShutdownWaitsForListenerStreams checks that Run returns only after
// a listener's stream, which runs outside any request handler, has
// ended and logged its end.
func TestShutdownWaitsForListenerStreams(t *testing.T) {
	var logs syncBuffer
	cfg := testConfig(1)
	mc := config.Mount{MountSettings: config.DefaultMountSettings()}
	mc.Path, mc.SourcePasswordHash = "/live", "$argon2id$v=19$m=64,t=1,p=1$c2FsdHNhbHRzYWx0c2FsdA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	cfg.Mounts = []config.Mount{mc}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := mustNew(t, cfg, observe.NewLogger(&logs, observe.Options{}))
	addrs, done := start(ctx, t, s)
	src, err := s.mounts.Lookup("/live").Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()

	var d net.Dialer
	conn, err := d.DialContext(context.Background(), "tcp", addrs[0].String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close() //nolint:errcheck // Test cleanup.
	if _, err := io.WriteString(conn, "GET /live HTTP/1.1\r\nHost: example.com\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	status, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil || status != "HTTP/1.1 200 OK\r\n" {
		t.Fatalf("listener status = %q, %v; want HTTP/1.1 200 OK", status, err)
	}

	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v, want nil", err)
	}
	if !strings.Contains(logs.String(), "A listener was disconnected because Skywave is shutting down.") {
		t.Errorf("Run returned before the listener's stream ended:\n%s", logs.String())
	}
}

func TestListenFailure(t *testing.T) {
	var lc net.ListenConfig
	busy, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close() //nolint:errcheck // Test cleanup.

	cfg := testConfig(1)
	cfg.Server.Listen = append(cfg.Server.Listen, busy.Addr().String())
	s := mustNew(t, cfg, observe.NewLogger(io.Discard, observe.Options{}))
	s.onListen = func([]net.Addr) { t.Error("onListen was called although a bind failed") }
	err = s.Run(context.Background())
	var lerr *ListenError
	if !errors.As(err, &lerr) || lerr.Address != busy.Addr().String() {
		t.Fatalf("Run error = %v (%T), want a *ListenError for %s", err, err, busy.Addr())
	}
	if !strings.HasPrefix(err.Error(), "could not listen on "+busy.Addr().String()+": ") {
		t.Errorf("error text = %q", err.Error())
	}
}

func TestRecoverPanics(t *testing.T) {
	var logs syncBuffer
	s := mustNew(t, testConfig(1), observe.NewLogger(&logs, observe.Options{}))
	ts := httptest.NewServer(s.recoverPanics(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/boom" {
			panic("boom")
		}
		notFound(w, r)
	})))
	ts.Config.ErrorLog = slog.NewLogLogger(slog.DiscardHandler, slog.LevelError)
	defer ts.Close()

	if resp, err := http.Get(ts.URL + "/boom"); err == nil { //nolint:noctx // Short-lived test request.
		_ = resp.Body.Close()
		t.Error("a panicking handler produced a response instead of a closed connection")
	}
	resp, err := http.Get(ts.URL + "/after") //nolint:noctx // Short-lived test request.
	if err != nil {
		t.Fatalf("the server stopped serving after a panic: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("status after a panic = %d, want 404", resp.StatusCode)
	}
	got := logs.String()
	for _, want := range []string{"ERROR A request handler panicked; its connection was closed. id=SW-HTTP-PANIC", "method=GET path=/boom panic=boom stack="} {
		if !strings.Contains(got, want) {
			t.Errorf("logs do not contain %q:\n%s", want, got)
		}
	}
}

func TestNetwork(t *testing.T) {
	tests := map[string]string{
		"0.0.0.0:8000":          "tcp4",
		"192.0.2.10:8000":       "tcp4",
		"[::ffff:192.0.2.10]:1": "tcp4",
		"[::]:8000":             "tcp6",
		"[2001:db8::1]:8000":    "tcp6",
		":8000":                 "tcp",
		"stream.example.com:80": "tcp",
		"not an address":        "tcp",
	}
	for addr, want := range tests {
		if got := network(addr); got != want {
			t.Errorf("network(%q) = %q, want %q", addr, got, want)
		}
	}
}

// TestWildcardsOfBothFamilies binds the IPv4 and IPv6 wildcards on one
// port, as the default configuration does, and reaches each over its own
// family.
func TestWildcardsOfBothFamilies(t *testing.T) {
	var lc net.ListenConfig
	probe, err := lc.Listen(context.Background(), "tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("IPv6 is not available on this machine: %v", err)
	}
	port := probe.Addr().(*net.TCPAddr).Port
	if err := probe.Close(); err != nil {
		t.Fatal(err)
	}

	cfg := testConfig(0)
	cfg.Server.Listen = []string{fmt.Sprintf("0.0.0.0:%d", port), fmt.Sprintf("[::]:%d", port)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addrs, done := start(ctx, t, mustNew(t, cfg, observe.NewLogger(io.Discard, observe.Options{})))
	if len(addrs) != 2 {
		t.Fatalf("got %d listeners, want 2", len(addrs))
	}
	for _, target := range []string{fmt.Sprintf("127.0.0.1:%d", port), fmt.Sprintf("[::1]:%d", port)} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+target+"/", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Errorf("GET on %s failed: %v", target, err)
			continue
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET on %s = %d, want 404", target, resp.StatusCode)
		}
	}
	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v, want nil", err)
	}
}

func TestCheckFileLimit(t *testing.T) {
	saved := fileLimit
	t.Cleanup(func() { fileLimit = saved })
	tests := []struct {
		name  string
		limit uint64
		ok    bool
		err   error
		want  string
	}{
		{name: "enough", limit: 10000 + 1 + 100 + 2 + reservedFiles, ok: true},
		{name: "too low", limit: 1024, ok: true, want: "WARN The open-file limit is too low for server.max_listeners; connections beyond it will fail. id=SW-FILE-LIMIT-LOW limit=1024 needed=10167 max_listeners=10000"},
		{name: "no limit on this platform", ok: false},
		{name: "unreadable", err: errors.New("denied"), want: "id=SW-FILE-LIMIT-LOW error=denied"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fileLimit = func() (uint64, bool, error) { return tt.limit, tt.ok, tt.err }
			var logs syncBuffer
			cfg := testConfig(2)
			cfg.Mounts = []config.Mount{{MountSettings: config.DefaultMountSettings()}}
			s := &Server{cfg: cfg, log: observe.NewLogger(&logs, observe.Options{})}
			s.checkFileLimit(2)
			got := logs.String()
			if tt.want == "" && got != "" {
				t.Errorf("unexpected log output:\n%s", got)
			}
			if tt.want != "" && !strings.Contains(got, tt.want) {
				t.Errorf("logs lack %q:\n%s", tt.want, got)
			}
		})
	}
}

func TestOpenFileLimit(t *testing.T) {
	limit, ok, err := openFileLimit()
	if err != nil {
		t.Fatalf("openFileLimit: %v", err)
	}
	if ok && limit == 0 {
		t.Error("openFileLimit reported a limit of 0")
	}
}

// TestMountCreatedOnTheFly streams from a source to a path with no
// [[mount]] table, plays it, and checks that the mount disappears when
// the source leaves.
func TestMountCreatedOnTheFly(t *testing.T) {
	var logs syncBuffer
	cfg := testConfig(1)
	hash, err := auth.HashPassword([]byte("secret"), auth.Params{Memory: 64, Time: 1, Threads: 1, SaltLen: 16, KeyLen: 32}, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MountDefaults.SourcePasswordHash = hash
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := mustNew(t, cfg, observe.NewLogger(&logs, observe.Options{}))
	addrs, done := start(ctx, t, s)
	addr := addrs[0].String()

	get := func() (*bufio.Reader, net.Conn, string) {
		t.Helper()
		var d net.Dialer
		c, err := d.DialContext(context.Background(), "tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(c, "GET /whatever HTTP/1.1\r\nHost: example.com\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		br := bufio.NewReader(c)
		status, err := br.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		return br, c, status
	}
	statusOnly := func() string {
		t.Helper()
		_, c, status := get()
		_ = c.Close() // Only the status matters.
		return status
	}
	if status := statusOnly(); status != "HTTP/1.1 404 Not Found\r\n" {
		t.Errorf("a listener before any source got %q, want 404", status)
	}

	var d net.Dialer
	source, err := d.DialContext(context.Background(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	cred := base64.StdEncoding.EncodeToString([]byte("source:secret"))
	if _, err := fmt.Fprintf(source, "SOURCE /whatever HTTP/1.0\r\nAuthorization: Basic %s\r\nContent-Type: application/octet-stream\r\n\r\n", cred); err != nil {
		t.Fatal(err)
	}
	status, err := bufio.NewReader(source).ReadString('\n')
	if err != nil || status != "HTTP/1.0 200 OK\r\n" {
		t.Fatalf("source status = %q, %v; want HTTP/1.0 200 OK", status, err)
	}

	br, listener, status := get()
	defer listener.Close() //nolint:errcheck // Test cleanup.
	if status != "HTTP/1.1 200 OK\r\n" {
		t.Fatalf("a listener on the new mount got %q, want 200", status)
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if line == "\r\n" {
			break
		}
	}
	if _, err := io.WriteString(source, "audio"); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 5)
	if _, err := io.ReadFull(br, got); err != nil || string(got) != "audio" {
		t.Fatalf("listener read %q, %v; want the source's data", got, err)
	}

	_ = source.Close()
	if _, err := io.Copy(io.Discard, br); err != nil {
		t.Fatalf("the listener's stream did not end cleanly: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for s.mounts.Lookup("/whatever") != nil {
		if time.Now().After(deadline) {
			t.Fatal("the mount still exists after its source left")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if status := statusOnly(); status != "HTTP/1.1 404 Not Found\r\n" {
		t.Errorf("a listener after the source left got %q, want 404", status)
	}

	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v, want nil", err)
	}
	for _, want := range []string{
		"A source connected and created the mount on the fly with the settings in mount_defaults.",
		"No source connected to the mount within its reconnect_grace, so its stream ended and the mount, created on the fly, was removed.",
	} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("logs lack %q:\n%s", want, logs.String())
		}
	}
}

// TestMountLimit checks that a source is refused when creating its mount
// would exceed server.max_mounts.
func TestMountLimit(t *testing.T) {
	var logs syncBuffer
	cfg := testConfig(1)
	hash, err := auth.HashPassword([]byte("secret"), auth.Params{Memory: 64, Time: 1, Threads: 1, SaltLen: 16, KeyLen: 32}, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MountDefaults.SourcePasswordHash = hash
	cfg.Server.MaxMounts = 1
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addrs, done := start(ctx, t, mustNew(t, cfg, observe.NewLogger(&logs, observe.Options{})))

	cred := base64.StdEncoding.EncodeToString([]byte("source:secret"))
	connect := func(path string) (net.Conn, string) {
		t.Helper()
		var d net.Dialer
		c, err := d.DialContext(context.Background(), "tcp", addrs[0].String())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fmt.Fprintf(c, "SOURCE %s HTTP/1.0\r\nAuthorization: Basic %s\r\n\r\n", path, cred); err != nil {
			t.Fatal(err)
		}
		status, err := bufio.NewReader(c).ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		return c, status
	}
	first, status := connect("/one")
	defer first.Close() //nolint:errcheck // Test cleanup.
	if status != "HTTP/1.0 200 OK\r\n" {
		t.Fatalf("the first source got %q, want 200", status)
	}
	second, status := connect("/two")
	defer second.Close() //nolint:errcheck // Test cleanup.
	if status != "HTTP/1.0 503 Service Unavailable\r\n" {
		t.Errorf("a source past server.max_mounts got %q, want 503", status)
	}

	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v, want nil", err)
	}
	if !strings.Contains(logs.String(), "WARN A source was refused because creating its mount would exceed server.max_mounts. mount=/two") || !strings.Contains(logs.String(), "id=SW-MOUNT-LIMIT") {
		t.Errorf("logs lack the mount limit warning:\n%s", logs.String())
	}
}

func TestAdminRouting(t *testing.T) {
	var logs syncBuffer
	s := mustNew(t, testConfig(1), observe.NewLogger(&logs, observe.Options{}))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ts := httptest.NewServer(s.router(ctx))
	defer ts.Close()
	tests := []struct {
		path   string
		status int
	}{
		// The test configuration has no mounts, so the metadata handler
		// refuses for the missing parameter; a mount path would be 404.
		{"/admin/metadata?mode=updinfo&song=x", http.StatusBadRequest},
		{"/admin/other", http.StatusNotFound},
	}
	for _, tt := range tests {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+tt.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close() // Only the status matters.
		if resp.StatusCode != tt.status {
			t.Errorf("GET %s answered %d, want %d", tt.path, resp.StatusCode, tt.status)
		}
	}
}

func TestNameServer(t *testing.T) {
	rec := httptest.NewRecorder()
	nameServer(http.NotFoundHandler()).ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/missing", nil))
	if got := rec.Header().Get("Server"); got != "Skywave" {
		t.Errorf("a 404 answer has Server %q, want Skywave", got)
	}
}
