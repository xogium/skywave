// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/eventually"
)

// lockedBuffer is a bytes.Buffer safe for concurrent use.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// freeAddr returns a loopback address with a port that was free a moment ago.
func freeAddr(t *testing.T) string {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

// testDefaults is the required [mount_defaults] table with a valid hash
// of cheap parameters, for test configurations.
const testDefaults = "\n[mount_defaults]\nsource_password_hash = \"$argon2id$v=19$m=64,t=1,p=1$c2FsdHNhbHRzYWx0c2FsdA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA\"\n"

// writeConfig writes content, followed by testDefaults, to a temporary
// configuration file and returns its path.
func writeConfig(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "skywave.toml")
	if err := os.WriteFile(p, []byte(content+testDefaults), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// rewriteConfig replaces the configuration file at path with content,
// followed by testDefaults.
func rewriteConfig(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content+testDefaults), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestServeLifecycle(t *testing.T) {
	addr := freeAddr(t)
	path := writeConfig(t, fmt.Sprintf("[server]\nlisten = [%q]\nshutdown_timeout = \"2s\"\n", addr))
	var logs lockedBuffer
	ctx, cancel := context.WithCancel(context.Background())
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

	hup <- syscall.SIGHUP
	eventually.True(t, 5*time.Second, "the reload", func() bool { return strings.Contains(logs.String(), "The configuration was reloaded.") })

	cancel()
	select {
	case got := <-status:
		if got != exitOK {
			t.Errorf("serve returned %d, want %d; logs:\n%s", got, exitOK, logs.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not return after cancellation")
	}
	select {
	case <-stopped:
	default:
		t.Error("serve did not release the shutdown signals")
	}
	for _, want := range []string{"Skywave is starting.", "Listening for connections. address=" + addr, "Received a shutdown signal", "Skywave has stopped."} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("logs do not contain %q:\n%s", want, logs.String())
		}
	}
}

func TestServeStartupFailures(t *testing.T) {
	var lc net.ListenConfig
	busy, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close() //nolint:errcheck // Test cleanup.

	tests := []struct {
		name string
		path string
		want []string
	}{
		{
			name: "invalid configuration",
			path: writeConfig(t, "[server]\nlisten = []\nbogus = 1\n"),
			want: []string{
				"ERROR The configuration has a problem, so Skywave cannot start. id=SW-CONFIG-INVALID problem=\"",
				"server.bogus is not a known configuration key.",
				"server.listen and the [[server.listener]] tables must name at least one address to listen on.",
			},
		},
		{
			name: "missing configuration",
			path: filepath.Join(t.TempDir(), "none.toml"),
			want: []string{"ERROR The configuration could not be read, so Skywave cannot start. id=SW-CONFIG-UNREADABLE"},
		},
		{
			name: "address in use",
			path: writeConfig(t, fmt.Sprintf("server.listen = [%q]\n", busy.Addr().String())),
			want: []string{"ERROR Skywave could not listen on a configured address, so it cannot start. id=SW-LISTEN-FAILED address=" + busy.Addr().String()},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var logs lockedBuffer
			got := serve(context.Background(), func() {}, nil, tt.path, true, &logs)
			if got != exitFailure {
				t.Errorf("serve returned %d, want %d", got, exitFailure)
			}
			for _, w := range tt.want {
				if !strings.Contains(logs.String(), w) {
					t.Errorf("logs do not contain %q:\n%s", w, logs.String())
				}
			}
		})
	}
}

func TestServeFlags(t *testing.T) {
	var stderr bytes.Buffer
	if got := run([]string{"serve", "extra"}, io.Discard, &stderr); got != exitUsage {
		t.Errorf("serve with an argument returned %d, want %d", got, exitUsage)
	}
	if !strings.Contains(stderr.String(), "takes no arguments") {
		t.Errorf("stderr = %q", stderr.String())
	}
	stderr.Reset()
	if got := run([]string{"serve", "-h"}, io.Discard, &stderr); got != exitOK || !strings.Contains(stderr.String(), "Usage: skywave serve") {
		t.Errorf("serve -h returned %d with %q", got, stderr.String())
	}
}

func TestServeJSONLogs(t *testing.T) {
	addr := freeAddr(t)
	// Few listeners, so that a low open-file limit logs no warning.
	path := writeConfig(t, fmt.Sprintf("server.listen = [%q]\nserver.max_listeners = 32\n[log]\nformat = \"json\"\nlevel = \"warn\"\n", addr))
	var logs lockedBuffer
	ctx, cancel := context.WithCancel(context.Background())
	hup := make(chan os.Signal, 1)
	status := make(chan int, 1)
	go func() { status <- serve(ctx, func() {}, hup, path, true, &logs) }()
	eventually.True(t, 5*time.Second, "the server to serve", func() bool { return serves(addr) })
	// A reload of a configuration with one problem logs one error.
	rewriteConfig(t, path, "server.listen = []\n[log]\nformat = \"json\"\nlevel = \"warn\"\n")
	hup <- syscall.SIGHUP
	eventually.True(t, 5*time.Second, "the rejected reload", func() bool { return strings.Contains(logs.String(), "SW-RELOAD-REJECTED") })
	cancel()
	if got := <-status; got != exitOK {
		t.Fatalf("serve returned %d; logs:\n%s", got, logs.String())
	}
	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	// The first line comes before the configuration is loaded, in text.
	if !strings.Contains(lines[0], "INFO Skywave is starting.") {
		t.Errorf("first line = %q, want the text startup line", lines[0])
	}
	for _, line := range lines[1:] {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Errorf("line %q is not JSON: %v", line, err)
			continue
		}
		if entry["level"] != "WARN" && entry["level"] != "ERROR" {
			t.Errorf("line %q is below the configured warn level", line)
		}
	}
	if len(lines) != 2 {
		t.Errorf("got %d lines, want the startup line and the rejected reload:\n%s", len(lines), logs.String())
	}
}

// serves reports whether addr answers an HTTP request on a new
// connection.
func serves(addr string) bool {
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := client.Get("http://" + addr + "/") //nolint:noctx // Short-lived test request.
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return true
}

func TestServeReload(t *testing.T) {
	first, second := freeAddr(t), freeAddr(t)
	path := writeConfig(t, fmt.Sprintf("server.listen = [%q]\n", first))
	var logs lockedBuffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hup := make(chan os.Signal, 1)
	status := make(chan int, 1)
	go func() { status <- serve(ctx, func() {}, hup, path, true, &logs) }()
	eventually.True(t, 5*time.Second, "the first address to serve", func() bool { return serves(first) })

	// Adding an address and switching to JSON logs.
	rewriteConfig(t, path, fmt.Sprintf("server.listen = [%q, %q]\n[log]\nformat = \"json\"\n", first, second))
	hup <- syscall.SIGHUP
	eventually.True(t, 5*time.Second, "the reload", func() bool { return strings.Contains(logs.String(), `"msg":"The configuration was reloaded."`) })
	if !serves(second) {
		t.Fatalf("the added address does not serve; logs:\n%s", logs.String())
	}

	// A rejected reload keeps everything.
	rewriteConfig(t, path, "server.listen = []\n")
	hup <- syscall.SIGHUP
	eventually.True(t, 5*time.Second, "the rejected reload", func() bool { return strings.Contains(logs.String(), `"id":"SW-RELOAD-REJECTED"`) })
	if !serves(first) || !serves(second) {
		t.Fatal("a rejected reload changed the listen addresses")
	}

	// Removing the first address closes it, back in text.
	rewriteConfig(t, path, fmt.Sprintf("server.listen = [%q]\n", second))
	hup <- syscall.SIGHUP
	eventually.True(t, 5*time.Second, "the second reload", func() bool {
		return strings.Contains(logs.String(), "INFO The configuration was reloaded.") && strings.Contains(logs.String(), "listen_removed")
	})
	if serves(first) || !serves(second) {
		t.Errorf("after removing %s: first serves %t, second %t", first, serves(first), serves(second))
	}

	cancel()
	if got := <-status; got != exitOK {
		t.Errorf("serve returned %d; logs:\n%s", got, logs.String())
	}
}
