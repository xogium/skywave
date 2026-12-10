// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/xogium/skywave/internal/observe/observetest"
)

// forwardedSource sends a source request with a wrong password and the
// given X-Forwarded-For header to addr and returns the response's status.
func forwardedSource(ctx context.Context, t *testing.T, addr, xff string) int {
	t.Helper()
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }() // Test cleanup.
	return wrongSource(t, c, nil, "X-Forwarded-For: "+xff)
}

func TestForwardedFromTrustedProxy(t *testing.T) {
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr := freeAddr(t)
	s, path := reloadable(t, &logs, fmt.Sprintf("%q", addr), `trusted_proxies = ["127.0.0.1", "198.51.100.0/24"]`)
	_, done := start(ctx, t, s)

	// The client's own entry, 203.0.113.1, is not reached: the rightmost
	// address outside the trusted proxies is the client.
	if got := forwardedSource(ctx, t, addr, "203.0.113.1, 192.0.2.7, 198.51.100.4"); got != http.StatusUnauthorized {
		t.Errorf("a wrong source password got status %d, want 401", got)
	}
	waitLog(t, &logs, "remote=192.0.2.7:0")

	// After a reload that trusts nobody, the header is ignored.
	writeTOML(t, path, fmt.Sprintf("%q", addr), "")
	if _, err := s.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if got := forwardedSource(ctx, t, addr, "192.0.2.99"); got != http.StatusUnauthorized {
		t.Errorf("a wrong source password got status %d after the reload, want 401", got)
	}
	waitLog(t, &logs, "remote=127.0.0.1:")
	if strings.Contains(logs.String(), "192.0.2.99") {
		t.Errorf("the address of an untrusted X-Forwarded-For header was used:\n%s", logs.String())
	}
	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v", err)
	}
}

func TestForwardedFromUntrustedPeer(t *testing.T) {
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr := freeAddr(t)
	s, _ := reloadable(t, &logs, fmt.Sprintf("%q", addr), `trusted_proxies = ["192.0.2.0/24"]`)
	_, done := start(ctx, t, s)
	if got := forwardedSource(ctx, t, addr, "203.0.113.9"); got != http.StatusUnauthorized {
		t.Errorf("a wrong source password got status %d, want 401", got)
	}
	waitLog(t, &logs, "remote=127.0.0.1:")
	if strings.Contains(logs.String(), "203.0.113.9") {
		t.Errorf("an X-Forwarded-For header from an untrusted peer was believed:\n%s", logs.String())
	}
	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v", err)
	}
}
