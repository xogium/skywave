// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/observe/observetest"
)

// wrongSource sends a source request with a wrong password and the extra
// header lines on c, after prefix, and returns the response's status.
func wrongSource(t *testing.T, c net.Conn, prefix []byte, extra ...string) int {
	t.Helper()
	req := "PUT /live HTTP/1.1\r\nHost: example.com\r\nAuthorization: Basic c291cmNlOndyb25n\r\nContent-Type: audio/mpeg\r\nContent-Length: 0\r\n"
	for _, h := range extra {
		req += h + "\r\n"
	}
	req += "\r\n"
	if _, err := c.Write(append(append([]byte(nil), prefix...), req...)); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// waitLog waits until logs contain want.
func waitLog(t *testing.T, logs *observetest.Logs, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(logs.String(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("the log does not contain %q:\n%s", want, logs.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// closedWithoutAnswer reports whether c is closed, or reset when the
// server closed it with data unread, without a response.
func closedWithoutAnswer(t *testing.T, c net.Conn) bool {
	t.Helper()
	if err := c.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(c)
	var ne net.Error
	timedOut := errors.As(err, &ne) && ne.Timeout()
	return len(b) == 0 && !timedOut
}

func TestProxyProtocolListener(t *testing.T) {
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr := freeAddr(t)
	extra := fmt.Sprintf("proxy_protocol_from = [\"127.0.0.0/8\"]\n[[server.listener]]\naddress = %q\nproxy_protocol = true\n", addr)
	s, _ := reloadable(t, &logs, "", extra)
	_, done := start(ctx, t, s)
	var d net.Dialer

	headers := map[string][]byte{
		"v1": []byte("PROXY TCP4 192.0.2.7 198.51.100.1 5000 80\r\n"),
		"v2": append([]byte("\r\n\r\n\x00\r\nQUIT\n\x21\x11\x00\x0c"), 192, 0, 2, 8, 198, 51, 100, 1, 0x13, 0x89, 0, 80),
	}
	for name, remote := range map[string]string{"v1": "192.0.2.7:5000", "v2": "192.0.2.8:5001"} {
		c, err := d.DialContext(ctx, "tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		if got := wrongSource(t, c, headers[name]); got != http.StatusUnauthorized {
			t.Errorf("%s: a wrong source password got status %d, want 401", name, got)
		}
		waitLog(t, &logs, "remote="+remote)
		_ = c.Close() // Test cleanup.
	}

	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Write([]byte("GET / HTTP/1.1\r\nHost: example.com\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	if !closedWithoutAnswer(t, c) {
		t.Error("a request without a PROXY header was answered")
	}
	waitLog(t, &logs, "SW-PROXY-HEADER-INVALID")
	_ = c.Close() // Test cleanup.

	// A connection that sends nothing is closed at shutdown, not waited for.
	idle, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = idle.Close() }() // Test cleanup.
	time.Sleep(50 * time.Millisecond)
	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v", err)
	}
}

func TestProxyProtocolFromOtherAddress(t *testing.T) {
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr := freeAddr(t)
	extra := fmt.Sprintf("proxy_protocol_from = [\"192.0.2.0/24\"]\n[[server.listener]]\naddress = %q\nproxy_protocol = true\n", addr)
	s, _ := reloadable(t, &logs, "", extra)
	_, done := start(ctx, t, s)
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }() // Test cleanup.
	if _, err := c.Write([]byte("PROXY TCP4 192.0.2.7 198.51.100.1 5000 80\r\n")); err != nil {
		t.Fatal(err)
	}
	if !closedWithoutAnswer(t, c) {
		t.Error("a PROXY header from an address outside proxy_protocol_from was accepted")
	}
	waitLog(t, &logs, "SW-PROXY-REFUSED")
	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v", err)
	}
}

func TestReloadTurnsOnProxyProtocol(t *testing.T) {
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr := freeAddr(t)
	table := "proxy_protocol_from = [\"127.0.0.1\"]\n[[server.listener]]\naddress = %q\nproxy_protocol = %v\n"
	s, path := reloadable(t, &logs, "", fmt.Sprintf(table, addr, false))
	_, done := start(ctx, t, s)
	var d net.Dialer
	old, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = old.Close() }() // Test cleanup.
	oldReader := bufio.NewReader(old)
	if got := request(t, old, oldReader, 10); got != http.StatusNotFound {
		t.Fatalf("status %d before the reload", got)
	}

	writeTOML(t, path, "", fmt.Sprintf(table, addr, true))
	if _, err := s.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	waitLog(t, &logs, "The listener now expects a PROXY header on every new connection.")
	// The open connection goes on without a header.
	if got := request(t, old, oldReader, 10); got != http.StatusNotFound {
		t.Errorf("the open connection got %d after the reload, want 404", got)
	}
	fresh, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fresh.Close() }() // Test cleanup.
	if got := wrongSource(t, fresh, []byte("PROXY TCP4 192.0.2.9 198.51.100.1 5002 80\r\n")); got != http.StatusUnauthorized {
		t.Errorf("a new connection with a header got %d, want 401", got)
	}
	waitLog(t, &logs, "remote=192.0.2.9:5002")
	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v", err)
	}
}
