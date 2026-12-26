// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package icecast

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/auth/authtest"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/netx"
	"github.com/xogium/skywave/internal/netx/netxtest"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/observe/observetest"
)

// harness runs a Handler for one mount, /live, behind an HTTP server.
type harness struct {
	addr   string
	reg    *mount.Registry
	mount  *mount.Mount
	logs   *observetest.Logs
	events *observetest.Events
	cancel context.CancelFunc
	// reads counts the reads of every connection that returned data.
	reads *atomic.Int64
}

// countingListener accepts connections as Skywave's server hands them to
// net/http, and counts their reads.
type countingListener struct {
	net.Listener
	reads *atomic.Int64
}

func (l countingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return netx.NewCountedConn(netxtest.CountReads(c, l.reads), func() {}), nil
}

const password = "hackme"

func newHarness(t *testing.T, timeout time.Duration) *harness {
	t.Helper()
	return newHarnessWith(t, timeout, func(*config.Mount) {})
}

// newHarnessWith is newHarness with a change to the mount's settings.
func newHarnessWith(t *testing.T, timeout time.Duration, change func(*config.Mount)) *harness {
	t.Helper()
	return newHarnessServer(t, timeout, change, func(*http.Server) {})
}

// newHarnessServer is newHarnessWith with a change to the HTTP server.
func newHarnessServer(t *testing.T, timeout time.Duration, change func(*config.Mount), server func(*http.Server)) *harness {
	t.Helper()
	hash := authtest.Hash(t, password)
	mc := config.Mount{MountSettings: config.DefaultMountSettings()}
	mc.Path, mc.SourcePasswordHash, mc.SourceTimeout = "/live", hash, config.Duration(timeout)
	change(&mc)
	reg, err := mount.NewRegistry(mc.MountSettings, []config.Mount{mc}, 0)
	if err != nil {
		t.Fatal(err)
	}
	logs := &observetest.Logs{}
	events := &observetest.Events{}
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
		ConnContext:       netx.WithConn,
	}
	server(srv)
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	reads := new(atomic.Int64)
	go func() { _ = srv.Serve(countingListener{ln, reads}) }()
	t.Cleanup(func() { cancel(); _ = srv.Close() })
	return &harness{addr: ln.Addr().String(), reg: reg, mount: m, logs: logs, events: events, cancel: cancel, reads: reads}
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
