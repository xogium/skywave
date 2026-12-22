// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/auth/authtest"
	"github.com/xogium/skywave/internal/eventually"
	"github.com/xogium/skywave/internal/observe/observetest"
)

// TestReloadedPasswordKeepsMetadata changes the source user name and
// password, twice in a row, of mounts that an Icecast-compatible and a Shoutcast source
// stream to, and checks that each can still update its own metadata with
// the credentials it logged in with, without a failed login, that they
// allow nothing else, and that they stop working once the source leaves.
func TestReloadedPasswordKeepsMetadata(t *testing.T) {
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a, sc := fmt.Sprintf("%q", freeAddr(t)), freeAddr(t)
	settings := func(user, password string) string {
		extra := fmt.Sprintf("[[server.listener]]\naddress = %q\nshoutcast_mount = \"/sc\"\n", sc)
		for _, path := range []string{"/live", "/sc", "/idle"} {
			extra += fmt.Sprintf("[[mount]]\npath = %q\nsource_user = %q\nsource_password_hash = %q\n", path, user, authtest.Hash(t, password))
		}
		return extra
	}
	s, path := reloadable(t, &logs, a, settings("before", "old-pw"))
	addrs, done := start(ctx, t, s)
	base := "http://" + addrs[0].String()

	dial := func(addr, login, want string) net.Conn {
		t.Helper()
		var d net.Dialer
		c, err := d.DialContext(ctx, "tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		_ = c.SetDeadline(time.Now().Add(20 * time.Second))
		if _, err := io.WriteString(c, login); err != nil {
			t.Fatal(err)
		}
		if line, err := bufio.NewReader(c).ReadString('\n'); err != nil || !strings.HasPrefix(line, want) {
			t.Fatalf("the source's login got %q, %v; want %s", line, err, want)
		}
		return c
	}
	live := dial(addrs[0].String(), "SOURCE /live HTTP/1.0\r\nAuthorization: Basic YmVmb3JlOm9sZC1wdw==\r\nContent-Type: application/octet-stream\r\n\r\n", "HTTP/1.0 200")
	dial(sc, "old-pw\r\ncontent-type: audio/mpeg\r\n\r\n", "OK2")
	eventually.True(t, 5*time.Second, "both sources to stream", func() bool {
		return s.mounts.Lookup("/live").SourceLogin() != nil && s.mounts.Lookup("/sc").SourceLogin() != nil
	})

	for _, login := range [][2]string{{"between", "mid-pw"}, {"after", "new-pw"}} {
		writeTOML(t, path, a, settings(login[0], login[1]))
		if _, err := s.Reload(ctx); err != nil {
			t.Fatal(err)
		}
	}

	send := func(method, target, user, password string) int {
		t.Helper()
		var body io.Reader
		if method == http.MethodPost {
			body = strings.NewReader("song=A+-+B")
		}
		req, err := http.NewRequestWithContext(ctx, method, base+target, body)
		if err != nil {
			t.Fatal(err)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if user != "" {
			req.SetBasicAuth(user, password)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	icecast := func(mount string) string {
		return "/admin/metadata?" + url.Values{"mode": {"updinfo"}, "mount": {mount}, "song": {"A - B"}}.Encode()
	}
	shoutcast := func(pass string) string {
		return "/admin.cgi?" + url.Values{"mode": {"updinfo"}, "pass": {pass}, "song": {"A - B"}}.Encode()
	}
	for range 5 {
		for _, tt := range []struct{ name, method, target, user, password string }{
			{"Icecast update", http.MethodGet, icecast("/live"), "before", "old-pw"},
			{"RSAS update", http.MethodPost, "/live/metadata", "before", "old-pw"},
			{"update with the new password", http.MethodGet, icecast("/live"), "after", "new-pw"},
			{"Shoutcast update", http.MethodGet, shoutcast("old-pw"), "", ""},
			{"Shoutcast update with the user name", http.MethodGet, shoutcast("before:old-pw"), "", ""},
			{"Shoutcast update with the new password", http.MethodGet, shoutcast("new-pw"), "", ""},
		} {
			if got := send(tt.method, tt.target, tt.user, tt.password); got != http.StatusOK {
				t.Errorf("%s got status %d, want 200", tt.name, got)
			}
		}
	}
	if strings.Contains(logs.String(), "AUTH-FAILED") || strings.Contains(logs.String(), "SW-AUTH-BACKOFF") {
		t.Errorf("the connected sources' updates counted as failed logins:\n%s", logs.String())
	}

	// Each refusal below is one failure; a third would back the address
	// off and hide the next, so the successes of the new password between
	// them clear the count.
	if got := send(http.MethodGet, icecast("/live"), "between", "mid-pw"); got != http.StatusUnauthorized {
		t.Errorf("an update with the password between, which no source logged in with, got status %d, want 401", got)
	}
	send(http.MethodGet, icecast("/live"), "after", "new-pw")
	refused := func(name, method, target string) {
		t.Helper()
		if got := send(method, target, "before", "old-pw"); got != http.StatusUnauthorized {
			t.Errorf("%s with the earlier password got status %d, want 401", name, got)
		}
	}
	refused("disconnecting the source", http.MethodGet, "/admin/killsource?mount=/live")
	send(http.MethodGet, icecast("/live"), "after", "new-pw")
	refused("an update of a mount without a source", http.MethodGet, icecast("/idle"))
	send(http.MethodGet, icecast("/idle"), "after", "new-pw")

	_ = live.Close()
	eventually.True(t, 5*time.Second, "the source to leave", func() bool { return s.mounts.Lookup("/live").Feed() == nil })
	refused("an update after the source left", http.MethodGet, icecast("/live"))

	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v", err)
	}
}
