// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package sdnotify

import (
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// listen returns a datagram socket standing in for the service
// manager's, and its path. The directory is short, since Unix socket
// paths are limited to about 100 bytes.
func listen(t *testing.T) (*net.UnixConn, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no Unix datagram sockets, and no systemd to read them")
	}
	dir, err := os.MkdirTemp("", "sdn")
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
	return c, path
}

// receive reads one notification from c.
func receive(t *testing.T, c *net.UnixConn) string {
	t.Helper()
	if err := c.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4096)
	n, err := c.Read(buf)
	if err != nil {
		t.Fatalf("no notification arrived: %v", err)
	}
	return string(buf[:n])
}

func TestNotify(t *testing.T) {
	c, path := listen(t)
	n, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Notify(Ready, Status("Serving.")); err != nil {
		t.Fatal(err)
	}
	if got, want := receive(t, c), "READY=1\nSTATUS=Serving."; got != want {
		t.Errorf("the notification was %q, want %q", got, want)
	}
	if err := n.Notify(WatchdogPing); err != nil {
		t.Fatal(err)
	}
	if got := receive(t, c); got != WatchdogPing {
		t.Errorf("the notification was %q, want %q", got, WatchdogPing)
	}
}

func TestNotifyRefusesBrokenLines(t *testing.T) {
	c, path := listen(t)
	n, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"STATUS=one\nREADY=1", "READY", "STATUS=a\x00b"} {
		if err := n.Notify(f); err == nil {
			t.Errorf("Notify(%q) was accepted", f)
		}
	}
	// Nothing was sent: the next notification is the first to arrive.
	if err := n.Notify(Ready); err != nil {
		t.Fatal(err)
	}
	if got := receive(t, c); got != Ready {
		t.Errorf("the first notification to arrive was %q, want %q", got, Ready)
	}
}

func TestNilNotifierSendsNothing(t *testing.T) {
	var n *Notifier
	if err := n.Notify(Ready); err != nil {
		t.Errorf("a nil Notifier returned %v", err)
	}
}

// TestNotifyNeverBlocks checks that a service manager that stops
// reading cannot hold a notification up beyond the write deadline: the
// socket fills, and every later Notify returns within it, with an error.
func TestNotifyNeverBlocks(t *testing.T) {
	if runtime.GOOS == "freebsd" {
		t.Skip("the socket of a reader that has stopped accepts every notification on FreeBSD, so it never fills")
	}
	_, path := listen(t)
	n, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	status := Status(strings.Repeat("x", 1000))
	failed := false
	for i := 0; i < 2000 && !failed; i++ {
		start := time.Now()
		err := n.Notify(status)
		if d := time.Since(start); d > writeTimeout+time.Second {
			t.Fatalf("notification %d took %v with nobody reading", i, d)
		}
		failed = err != nil
	}
	if !failed {
		t.Error("2000 notifications of 1 KB were all accepted with nobody reading; the socket never filled")
	}
}

func TestStatusIsOneLine(t *testing.T) {
	if got, want := Status("one\r\ntwo\nthree\rfour\x00"), "STATUS=one two three four"; got != want {
		t.Errorf("Status = %q, want %q", got, want)
	}
}

func TestFromEnv(t *testing.T) {
	t.Setenv("NOTIFY_SOCKET", "")
	if n, err := FromEnv(); n != nil || err != nil {
		t.Errorf("without NOTIFY_SOCKET, FromEnv = %v, %v", n, err)
	}
	t.Setenv("NOTIFY_SOCKET", "vsock:2:1234")
	if _, err := FromEnv(); err == nil {
		t.Error("a vsock address was accepted")
	}
	t.Setenv("NOTIFY_SOCKET", "/run/systemd/notify")
	if n, err := FromEnv(); n == nil || err != nil {
		t.Errorf("with a path, FromEnv = %v, %v", n, err)
	}
}

func TestAbstractSocket(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("abstract Unix sockets exist only on Linux")
	}
	name := "@skywave-test-" + strconv.Itoa(os.Getpid())
	c, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: name, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close() //nolint:errcheck // Closing a test socket cannot fail in a way that matters.
	n, err := New(name)
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Notify(Ready); err != nil {
		t.Fatal(err)
	}
	if got := receive(t, c); got != Ready {
		t.Errorf("the notification was %q, want %q", got, Ready)
	}
}

func TestWatchdog(t *testing.T) {
	me := strconv.Itoa(os.Getpid())
	for _, tt := range []struct {
		usec, pid string
		want      time.Duration
		bad       bool
	}{
		{"", "", 0, false},
		{"30000000", "", 30 * time.Second, false},
		{"30000000", me, 30 * time.Second, false},
		{"30000000", "1", 0, false},
		{"0", "", 0, true},
		{"soon", "", 0, true},
		{"-5", me, 0, true},
	} {
		t.Setenv("WATCHDOG_USEC", tt.usec)
		t.Setenv("WATCHDOG_PID", tt.pid)
		got, err := Watchdog()
		if got != tt.want || (err != nil) != tt.bad {
			t.Errorf("WATCHDOG_USEC=%q WATCHDOG_PID=%q: Watchdog = %v, %v; want %v, error %t", tt.usec, tt.pid, got, err, tt.want, tt.bad)
		}
	}
}

func TestReloading(t *testing.T) {
	first := Reloading()
	if first[0] != "RELOADING=1" {
		t.Fatalf("Reloading = %q", first)
	}
	if runtime.GOOS != "linux" {
		if len(first) != 1 {
			t.Errorf("Reloading off Linux = %q, want RELOADING=1 alone", first)
		}
		return
	}
	// MONOTONIC_USEC follows the monotonic clock: it grows by the time
	// that passes.
	time.Sleep(50 * time.Millisecond)
	second := Reloading()
	a, errA := strconv.ParseInt(strings.TrimPrefix(first[1], "MONOTONIC_USEC="), 10, 64)
	b, errB := strconv.ParseInt(strings.TrimPrefix(second[1], "MONOTONIC_USEC="), 10, 64)
	if len(first) != 2 || errA != nil || errB != nil {
		t.Fatalf("Reloading = %q, then %q", first, second)
	}
	if d := time.Duration(b-a) * time.Microsecond; d < 40*time.Millisecond || d > 2*time.Second {
		t.Errorf("MONOTONIC_USEC grew by %v over a 50 ms sleep", d)
	}
}

func TestExtendTimeout(t *testing.T) {
	if got, want := ExtendTimeout(90*time.Second), "EXTEND_TIMEOUT_USEC=90000000"; got != want {
		t.Errorf("ExtendTimeout = %q, want %q", got, want)
	}
}
