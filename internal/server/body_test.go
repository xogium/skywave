// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"bufio"
	"context"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/observe/observetest"
)

// TestUnreadBodies checks that a request refused before its body is
// read, for its credentials or its path, is answered at once and its
// connection closed, rather than after net/http has waited for the rest
// of a body that the client is sending slowly or not at all.
func TestUnreadBodies(t *testing.T) {
	cfg := testConfig(1)
	cfg.Admin = config.Admin{User: "admin", PasswordHash: testHash}
	cfg.Mounts = []config.Mount{{Path: "/live", MountSettings: cfg.MountDefaults}}
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addrs, done := start(ctx, t, mustNew(t, cfg, observe.NewLogger(&logs, observe.Options{})))
	defer func() {
		cancel()
		if err := wait(t, done); err != nil {
			t.Error(err)
		}
	}()
	wrong := "Authorization: Basic YWRtaW46bm9wZQ==\r\n" // admin:nope
	// A wrong password is answered with 401, or with 429 once the
	// failures from one address back it off; either is a refusal.
	for _, tt := range []struct{ name, head, want string }{
		{"an API action with a wrong password", "POST /api/v1/kick-listener?mount=/live HTTP/1.1\r\n" + wrong, "HTTP/1.1 4"},
		{"a metadata update with a wrong password", "POST /live/metadata HTTP/1.1\r\n" + wrong, "HTTP/1.1 4"},
		{"a source with a wrong password", "PUT /live HTTP/1.1\r\nContent-Type: audio/mpeg\r\n" + wrong, "HTTP/1.1 4"},
		{"a reload with a wrong password", "POST /api/v1/reload HTTP/1.1\r\n" + wrong, "HTTP/1.1 4"},
		{"an unknown path", "POST /nowhere/at/all HTTP/1.1\r\n", "HTTP/1.1 404 "},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", addrs[0].String())
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := c.Close(); err != nil {
					t.Error(err)
				}
			}()
			if err := c.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
				t.Fatal(err)
			}
			req := tt.head + "Host: example.com\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: 1000\r\n\r\nid=1"
			if _, err := io.WriteString(c, req); err != nil {
				t.Fatal(err)
			}
			br := bufio.NewReader(c)
			line, err := br.ReadString('\n')
			if err != nil {
				t.Fatalf("no answer while the body was unsent: %v", err)
			}
			if !strings.HasPrefix(line, tt.want) {
				t.Fatalf("got %q, want %q", line, tt.want)
			}
			if _, err := io.Copy(io.Discard, br); err != nil {
				t.Errorf("the connection was not closed after the answer: %v", err)
			}
		})
	}
}
