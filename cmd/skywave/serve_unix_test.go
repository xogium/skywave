// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build unix

package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/eventually"
)

// TestServeShutdownDuringStuckReload checks that a shutdown signal is
// seen while a reload is stuck, here opening a named pipe that nobody
// writes to as a users file, so that a second signal can stop Skywave.
func TestServeShutdownDuringStuckReload(t *testing.T) {
	addr := freeAddr(t)
	base := fmt.Sprintf("[server]\nlisten = [%q]\nshutdown_timeout = \"2s\"\n", addr)
	path := writeConfig(t, base)
	fifo := filepath.Join(filepath.Dir(path), "users")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	var logs lockedBuffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopped := make(chan struct{})
	stop := func() { close(stopped) }
	hup := make(chan os.Signal, 1)
	status := make(chan int, 1)
	go func() { status <- serve(ctx, stop, hup, path, true, &logs) }()
	eventually.True(t, 5*time.Second, "the server to accept connections", func() bool {
		resp, err := http.Get("http://" + addr + "/no-such-mount") //nolint:noctx // Short-lived test request.
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusNotFound
	})

	rewriteConfig(t, path, base+"\n[[mount]]\npath = \"/live\"\nlistener_users_file = \"users\"\n")
	hup <- syscall.SIGHUP
	eventually.True(t, 5*time.Second, "the reload to start", func() bool { return strings.Contains(logs.String(), "Received SIGHUP") })
	time.Sleep(200 * time.Millisecond)
	cancel()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Errorf("a shutdown signal during a stuck reload was not seen; logs:\n%s", logs.String())
	}
	// Writing to the pipe lets the reload finish, and serve return.
	w, err := os.OpenFile(fifo, os.O_WRONLY, 0) //nolint:gosec // The test's own pipe, in its temporary directory.
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-status:
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not return once the reload could finish")
	}
}
