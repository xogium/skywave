// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package httpstream

import (
	"strings"
	"testing"

	"github.com/xogium/skywave/internal/config"
)

func TestAddressRefused(t *testing.T) {
	m := testMountWith(t, func(mc *config.Mount) {
		mc.ListenerAllowFrom = []string{"127.0.0.0/8"}
		mc.ListenerDenyFrom = []string{"127.0.0.1"}
	})
	h := newHarnessFor(t, m, 100)
	for _, line := range []string{"GET /live HTTP/1.1", "HEAD /live HTTP/1.1"} {
		_, br, head := h.get(t, line)
		if !strings.HasPrefix(head, "HTTP/1.1 403 Forbidden\r\n") {
			t.Fatalf("%s: head = %q, want 403", line, head)
		}
		if strings.HasPrefix(line, "GET") {
			if body := readN(t, br, len("This address may not play this mount.\n")); body != "This address may not play this mount.\n" {
				t.Errorf("body = %q", body)
			}
		}
	}
	waitFor(t, "the refusal to be logged", func() bool {
		return strings.Contains(h.logs.String(), "SW-LISTENER-ADDRESS-REFUSED") && strings.Contains(h.logs.String(), "remote=127.0.0.1:")
	})
	if n := m.Listeners(); n != 0 {
		t.Errorf("the mount counts %d listeners after refusing them", n)
	}
}

func TestAddressAllowed(t *testing.T) {
	m := testMountWith(t, func(mc *config.Mount) {
		mc.ListenerAllowFrom = []string{"127.0.0.1", "2001:db8::/32"}
		mc.ListenerDenyFrom = []string{"192.0.2.0/24"}
	})
	h := newHarnessFor(t, m, 100)
	// The address passes, so the answer is the usual one for a mount
	// without a source.
	_, _, head := h.get(t, "GET /live HTTP/1.1")
	if !strings.HasPrefix(head, "HTTP/1.1 404 Not Found\r\n") {
		t.Fatalf("head = %q, want 404", head)
	}
}
