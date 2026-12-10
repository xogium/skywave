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

	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/observe/observetest"
)

// TestNoCleartextHTTP2 checks that an address without TLS speaks only
// HTTP/1: neither the HTTP/2 connection preface nor an upgrade to h2c
// is taken up. HTTP/2 without TLS would bypass the limits Skywave puts
// on HTTP/1 connections, and nothing that uses Skywave needs it.
func TestNoCleartextHTTP2(t *testing.T) {
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addrs, done := start(ctx, t, mustNew(t, testConfig(1), observe.NewLogger(&logs, observe.Options{})))
	defer func() {
		cancel()
		if err := wait(t, done); err != nil {
			t.Error(err)
		}
	}()
	for name, req := range map[string]string{
		"the connection preface": "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n",
		"an upgrade":             "GET /api/v1/health HTTP/1.1\r\nHost: example.com\r\nConnection: Upgrade, HTTP2-Settings\r\nUpgrade: h2c\r\nHTTP2-Settings: AAMAAABkAAQAoAAAAAIAAAAA\r\n\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			c, err := (&net.Dialer{}).DialContext(ctx, "tcp", addrs[0].String())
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
			if _, err := io.WriteString(c, req); err != nil {
				t.Fatal(err)
			}
			line, err := bufio.NewReader(c).ReadString('\n')
			if err != nil && line == "" {
				return // Closed without an answer: not HTTP/2 either.
			}
			if !strings.HasPrefix(line, "HTTP/1.") || strings.Contains(line, " 101 ") {
				t.Errorf("the server answered %q, want an HTTP/1 answer that is not 101 Switching Protocols", line)
			}
		})
	}
}
