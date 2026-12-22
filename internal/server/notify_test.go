// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/observe/observetest"
	"github.com/xogium/skywave/internal/sdnotify"
)

// notifySocket returns a datagram socket standing in for the service
// manager's and a Notifier that sends to it.
func notifySocket(t *testing.T) (*net.UnixConn, *sdnotify.Notifier) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no Unix datagram sockets, and no systemd to read them")
	}
	// Unix socket paths are limited to about 100 bytes, more than a
	// test's TempDir may leave.
	dir, err := os.MkdirTemp("", "swn")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "n")
	c, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	n, err := sdnotify.New(path)
	if err != nil {
		t.Fatal(err)
	}
	return c, n
}

// nextNotification reads the next notification from c as its lines.
func nextNotification(t *testing.T, c *net.UnixConn) []string {
	t.Helper()
	if err := c.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4096)
	n, err := c.Read(buf)
	if err != nil {
		t.Fatalf("no notification arrived within 5 seconds: %v", err)
	}
	return strings.Split(string(buf[:n]), "\n")
}

// expectLines checks that got starts with the lines in want, a line
// ending in "=" matching any value of that variable.
func expectLines(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: the notification was %q, want %d lines like %q", what, got, len(want), want)
	}
	for i, w := range want {
		anyValue := strings.HasSuffix(w, "=") && strings.HasPrefix(got[i], w)
		if got[i] != w && !anyValue {
			t.Fatalf("%s: line %d of the notification was %q, want %q", what, i+1, got[i], w)
		}
	}
}

// TestNotifications checks what the service manager is told, in order,
// over a server's life: ready once listening, reloading and ready again
// around each reload with the outcome in the status, and stopping with
// time enough for the drain.
func TestNotifications(t *testing.T) {
	if runtime.GOOS == "freebsd" {
		t.Skip("a notification sent before the one ahead of it is read can be lost on FreeBSD, which has no systemd to read them")
	}
	logs := &observetest.Logs{}
	addr := freeAddr(t)
	s, path := reloadable(t, logs, `"`+addr+`"`, "")
	c, n := notifySocket(t)
	s.notifier = n

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, done := start(ctx, t, s)
	expectLines(t, "start", nextNotification(t, c), "READY=1", "STATUS=Serving.")

	reloading := []string{"RELOADING=1"}
	if len(sdnotify.Reloading()) == 2 {
		reloading = append(reloading, "MONOTONIC_USEC=")
	}
	writeTOML(t, path, `"`+addr+`"`, "[[mount]]\npath = \"/added\"")
	if _, err := s.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	expectLines(t, "reload", nextNotification(t, c), reloading...)
	got := nextNotification(t, c)
	expectLines(t, "reloaded", got, "READY=1", "STATUS=")
	if !strings.HasPrefix(got[1], "STATUS=Serving; the configuration was reloaded at ") {
		t.Errorf("after a reload the status was %q", got[1])
	}

	if err := os.WriteFile(path, []byte("[server]\nlisten = []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Reload(ctx); err == nil {
		t.Fatal("a reload of an invalid file was accepted")
	}
	expectLines(t, "rejected reload", nextNotification(t, c), reloading...)
	got = nextNotification(t, c)
	expectLines(t, "rejected", got, "READY=1", "STATUS=")
	if !strings.HasPrefix(got[1], "STATUS=Serving with the previous configuration; the reload at ") || !strings.Contains(got[1], "was rejected: ") {
		t.Errorf("after a rejected reload the status was %q", got[1])
	}

	cancel()
	// The test configuration's shutdown timeout is 2 s; events get 5 s
	// more and the rest of the shutdown 10 s.
	expectLines(t, "stop", nextNotification(t, c), "STOPPING=1",
		"STATUS=Shutting down; waiting for open connections to finish.", "EXTEND_TIMEOUT_USEC=17000000")
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v", err)
	}
}

// TestNotifyFailureIsLogged checks that a notification the service
// manager cannot receive is logged and does not stop the server.
func TestNotifyFailureIsLogged(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("NOTIFY_SOCKET names a Unix path, which starts with a slash")
	}
	logs := &observetest.Logs{}
	s, _ := reloadable(t, logs, `"`+freeAddr(t)+`"`, "")
	n, err := sdnotify.New(filepath.Join(t.TempDir(), "absent"))
	if err != nil {
		t.Fatal(err)
	}
	s.notifier = n
	ctx, cancel := context.WithCancel(context.Background())
	_, done := start(ctx, t, s)
	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v", err)
	}
	if !strings.Contains(logs.String(), "id=SW-SYSTEMD-NOTIFY-FAILED") {
		t.Errorf("logs lack SW-SYSTEMD-NOTIFY-FAILED:\n%s", logs.String())
	}
}

func TestReloadStatus(t *testing.T) {
	at := time.Date(2026, 12, 11, 9, 30, 0, 0, time.UTC)
	for _, tt := range []struct {
		err  error
		want string
	}{
		{nil, "Serving; the configuration was reloaded at 2026-12-11 09:30:00 UTC."},
		{&RejectedError{Problems: []string{"server.listen is empty."}},
			"Serving with the previous configuration; the reload at 2026-12-11 09:30:00 UTC was rejected: server.listen is empty."},
		{&RejectedError{Problems: []string{"one", "two", "three"}},
			"Serving with the previous configuration; the reload at 2026-12-11 09:30:00 UTC was rejected: one. It has 2 more problems; the log lists them all."},
		{errors.New("the server is shutting down"),
			"Serving with the previous configuration; the reload at 2026-12-11 09:30:00 UTC failed: the server is shutting down."},
	} {
		if got := reloadStatus(tt.err, at); got != tt.want {
			t.Errorf("reloadStatus(%v) = %q, want %q", tt.err, got, tt.want)
		}
	}
}
