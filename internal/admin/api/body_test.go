// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package api

import (
	"bufio"
	"bytes"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/mount"
)

// TestSlowBodies checks that a request body that stops arriving is
// answered with 408 after server.request_body_timeout, on the JSON API
// and the metadata endpoint. The server package checks that a request
// refused before its body is read is answered at once.
func TestSlowBodies(t *testing.T) {
	const idle = 300 * time.Millisecond
	settings := config.DefaultMountSettings()
	settings.SourcePasswordHash = hash(t, "source-pw")
	reg, err := mount.NewRegistry(settings, []config.Mount{{Path: "/live", MountSettings: settings}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := New(Options{Admin: config.Admin{User: "admin", PasswordHash: hash(t, "admin-pw")}, Mounts: reg, Verifier: auth.NewVerifier(1),
		Listeners: func() int64 { return 0 }, MaxListeners: 100, BodyTimeout: idle, Log: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/live/metadata" {
			svc.ServeMountMetadata(w, r, "/live", "")
			return
		}
		svc.ServeKickListener(w, r)
	}))
	defer srv.Close()

	// send writes a request whose head promises a 100-byte body, and the
	// first 10 bytes of it, then returns the status line it gets and how
	// long that took.
	send := func(t *testing.T, target, authorization string) (string, time.Duration) {
		t.Helper()
		c, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := c.Close(); err != nil {
				t.Error(err)
			}
		}()
		if err := c.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
			t.Fatal(err)
		}
		head := "POST " + target + " HTTP/1.1\r\nHost: example.com\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: 100\r\n"
		if authorization != "" {
			head += "Authorization: " + authorization + "\r\n"
		}
		start := time.Now()
		if _, err := io.WriteString(c, head+"\r\nid=1&song="); err != nil {
			t.Fatal(err)
		}
		line, err := bufio.NewReader(c).ReadString('\n')
		if err != nil {
			t.Fatalf("reading the answer to %s: %v", target, err)
		}
		return strings.TrimSpace(line), time.Since(start)
	}

	admin := "Basic YWRtaW46YWRtaW4tcHc=" // admin:admin-pw
	for _, target := range []string{KickListenerPath + "?mount=/live", KickListenerPath, "/live/metadata"} {
		line, took := send(t, target, admin)
		if line != "HTTP/1.1 408 Request Timeout" || took < idle {
			t.Errorf("a stalled body to %s got %q after %v, want 408 after %v", target, line, took, idle)
		}
	}
}
