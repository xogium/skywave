// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package httpstream

import (
	"crypto/rand"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xogium/skywave/internal/auth"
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

// usersFile writes a users file with the account alice, password
// "wonderland", and returns its path.
func usersFile(t *testing.T) string {
	t.Helper()
	hash, err := auth.HashPassword([]byte("wonderland"), auth.Params{Memory: 64, Time: 1, Threads: 1, SaltLen: 16, KeyLen: 32}, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "listeners")
	if err := os.WriteFile(path, []byte("# test accounts\nalice:"+hash+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestListenerLogin(t *testing.T) {
	path := usersFile(t)
	m := testMountWith(t, func(mc *config.Mount) { mc.ListenerUsersFile = path })
	h := newHarnessFor(t, m, 100)
	basic := func(user, password string) string {
		return "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+password))
	}
	cases := []struct {
		name, header, want string
	}{
		// Accepted: the usual answer for a mount without a source.
		{"right password", basic("alice", "wonderland"), "HTTP/1.1 404 Not Found\r\n"},
		{"no credentials", "", "HTTP/1.1 401 Unauthorized\r\n"},
		{"wrong password", basic("alice", "looking-glass"), "HTTP/1.1 401 Unauthorized\r\n"},
		{"unknown user", basic("mallory", "wonderland"), "HTTP/1.1 401 Unauthorized\r\n"},
		{"empty user", basic("", "wonderland"), "HTTP/1.1 401 Unauthorized\r\n"},
		// Three failures back the address off, even for the right
		// password.
		{"backed off", basic("alice", "wonderland"), "HTTP/1.1 429 Too Many Requests\r\n"},
	}
	for _, c := range cases {
		line := "GET /live HTTP/1.1"
		if c.header != "" {
			line += "\r\n" + c.header
		}
		_, _, head := h.get(t, line)
		if !strings.HasPrefix(head, c.want) {
			t.Errorf("%s: head = %q, want %q", c.name, head, c.want)
		}
		if strings.HasPrefix(c.want, "HTTP/1.1 401") && !strings.Contains(head, "Www-Authenticate: Basic realm=\"Skywave\"") {
			t.Errorf("%s: a 401 without a Basic challenge: %q", c.name, head)
		}
	}
	logs := h.logs.String()
	if n := strings.Count(logs, "SW-LISTENER-AUTH-FAILED"); n != 3 {
		t.Errorf("%d refusals were logged as SW-LISTENER-AUTH-FAILED, want 3 (the request without credentials is not logged):\n%s", n, logs)
	}
	if strings.Contains(logs, "looking-glass") || strings.Contains(logs, "wonderland") {
		t.Errorf("a password was logged:\n%s", logs)
	}
}

func TestListenerLoginEmptyUsersFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "listeners")
	if err := os.WriteFile(path, []byte("# nobody yet\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := testMountWith(t, func(mc *config.Mount) { mc.ListenerUsersFile = path })
	h := newHarnessFor(t, m, 100)
	_, _, head := h.get(t, "GET /live HTTP/1.1\r\nAuthorization: Basic "+base64.StdEncoding.EncodeToString([]byte("a:b")))
	if !strings.HasPrefix(head, "HTTP/1.1 401 Unauthorized\r\n") {
		t.Errorf("head = %q, want 401", head)
	}
}
