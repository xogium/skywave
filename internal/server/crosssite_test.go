// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/observe/observetest"
)

// TestStreamPreflight checks that a page of another site may ask for a
// stream with ICY metadata, for which browsers first send an OPTIONS
// request, and that a path without a mount allows nothing.
func TestStreamPreflight(t *testing.T) {
	cfg := testConfig(1)
	cfg.Mounts = []config.Mount{{Path: "/live", MountSettings: cfg.MountDefaults}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addrs, done := start(ctx, t, mustNew(t, cfg, slog.New(slog.DiscardHandler)))
	defer func() {
		cancel()
		if err := wait(t, done); err != nil {
			t.Error(err)
		}
	}()
	for path, want := range map[string][4]string{
		"/live": {"204", "*", "GET, HEAD", "Icy-MetaData"},
		"/none": {"404", "", "", ""},
	} {
		req, err := http.NewRequestWithContext(ctx, http.MethodOptions, "http://"+addrs[0].String()+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", "https://player.example.net")
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		req.Header.Set("Access-Control-Request-Method", http.MethodGet)
		req.Header.Set("Access-Control-Request-Headers", "icy-metadata")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		h := resp.Header
		got := [4]string{strconv.Itoa(resp.StatusCode), h.Get("Access-Control-Allow-Origin"), h.Get("Access-Control-Allow-Methods"), h.Get("Access-Control-Allow-Headers")}
		if got != want {
			t.Errorf("OPTIONS %s answered %q, want %q", path, got, want)
		}
	}
}

// TestCrossSite checks that requests a page of another site makes a
// browser send are refused where they could change something: every
// method but GET, HEAD and OPTIONS, and Icecast's /admin actions, which
// use GET. Clients that are not browsers, pages of Skywave's own origin
// and those of server.trusted_origins are let through to the usual
// credential check, which refuses the wrong password used here with 401.
func TestCrossSite(t *testing.T) {
	cfg := testConfig(1)
	cfg.Admin = config.Admin{User: "admin", PasswordHash: testHash}
	cfg.Mounts = []config.Mount{{Path: "/live", MountSettings: cfg.MountDefaults}}
	cfg.Server.TrustedOrigins = []string{"https://panel.example.com"}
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
	base := "http://" + addrs[0].String()
	crossSite := map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://attacker.example.net"}
	for _, tt := range []struct {
		name, method, path string
		headers            map[string]string
		want               int
	}{
		{"an API action from another site", http.MethodPost, "/api/v1/kill-source?mount=/live", crossSite, http.StatusForbidden},
		{"an API action with only an Origin of another site", http.MethodPost, "/api/v1/kill-source?mount=/live", map[string]string{"Origin": "https://attacker.example.net"}, http.StatusForbidden},
		{"a reload from another site", http.MethodPost, "/api/v1/reload", crossSite, http.StatusForbidden},
		{"a metadata update from another site", http.MethodPost, "/live/metadata", crossSite, http.StatusForbidden},
		{"a source from another site", http.MethodPut, "/live", crossSite, http.StatusForbidden},
		{"an /admin action from another site", http.MethodGet, "/admin/killsource?mount=/live", crossSite, http.StatusForbidden},
		{"an /admin metadata update from another site", http.MethodGet, "/admin/metadata?mount=/live&mode=updinfo&song=x", crossSite, http.StatusForbidden},
		{"an /admin list from another site", http.MethodGet, "/admin/listclients?mount=/live", crossSite, http.StatusUnauthorized},
		{"a web admin sign-in from another site", http.MethodPost, "/admin/sign-in", crossSite, http.StatusForbidden},
		{"a web admin sign-out from another site", http.MethodPost, "/admin/sign-out", crossSite, http.StatusForbidden},
		{"a web admin kick from another site", http.MethodPost, "/admin/mount/kick?mount=/live", crossSite, http.StatusForbidden},
		{"a web admin source disconnection from another site", http.MethodPost, "/admin/mount/kill-source?mount=/live", crossSite, http.StatusForbidden},
		{"a web admin move from another site", http.MethodPost, "/admin/mount/move?mount=/live", crossSite, http.StatusForbidden},
		{"a web admin metadata update from another site", http.MethodPost, "/admin/mount/metadata?mount=/live", crossSite, http.StatusForbidden},
		{"a web admin reload from another site", http.MethodPost, "/admin/reload", crossSite, http.StatusForbidden},
		{"a web admin code from another site", http.MethodPost, "/admin/sign-in/code", crossSite, http.StatusForbidden},
		{"turning TOTP on from another site", http.MethodPost, "/admin/totp/on", crossSite, http.StatusForbidden},
		{"turning TOTP off from another site", http.MethodPost, "/admin/totp/off", crossSite, http.StatusForbidden},
		{"new recovery codes from another site", http.MethodPost, "/admin/totp/recovery-codes", crossSite, http.StatusForbidden},
		{"a TOTP reset from another site", http.MethodPost, "/admin/mount/reset-two-step?mount=/live", crossSite, http.StatusForbidden},
		{"starting to add a key from another site", http.MethodPost, "/admin/keys/begin", crossSite, http.StatusForbidden},
		{"adding a key from another site", http.MethodPost, "/admin/keys/add", crossSite, http.StatusForbidden},
		{"removing a key from another site", http.MethodPost, "/admin/keys/remove", crossSite, http.StatusForbidden},
		{"a key sign-in from another site", http.MethodPost, "/admin/sign-in/key", crossSite, http.StatusForbidden},
		{"a passkey sign-in from another site", http.MethodPost, "/admin/sign-in/passkey", crossSite, http.StatusForbidden},
		{"a web admin sign-in from Skywave's own pages", http.MethodPost, "/admin/sign-in", map[string]string{"Sec-Fetch-Site": "same-origin"}, http.StatusUnauthorized},
		{"an API action from no browser", http.MethodPost, "/api/v1/kill-source?mount=/live", nil, http.StatusUnauthorized},
		{"an API action from Skywave's own pages", http.MethodPost, "/api/v1/kill-source?mount=/live", map[string]string{"Sec-Fetch-Site": "same-origin"}, http.StatusUnauthorized},
		{"an API action from a trusted origin", http.MethodPost, "/api/v1/kill-source?mount=/live", map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://panel.example.com"}, http.StatusUnauthorized},
		{"an /admin action a page of another site navigated to over HTTP", http.MethodGet, "/admin/killsource?mount=/live", map[string]string{"Upgrade-Insecure-Requests": "1", "Accept": "text/html,application/xhtml+xml"}, http.StatusForbidden},
		{"an /admin action loaded as an image over HTTP", http.MethodGet, "/admin/moveclients?mount=/live&destination=/other", map[string]string{"Accept": "image/avif,image/webp,*/*"}, http.StatusForbidden},
		{"an /admin action with a Referer of another site", http.MethodGet, "/admin/metadata?mount=/live&mode=updinfo&song=x", map[string]string{"Referer": "http://attacker.example.net/page"}, http.StatusForbidden},
		{"an /admin action with a Referer of a trusted origin", http.MethodGet, "/admin/killsource?mount=/live", map[string]string{"Referer": "https://panel.example.com/mounts"}, http.StatusUnauthorized},
		{"an /admin list a page navigated to over HTTP", http.MethodGet, "/admin/listclients?mount=/live", map[string]string{"Upgrade-Insecure-Requests": "1"}, http.StatusUnauthorized},
		{"an /admin action from no browser", http.MethodGet, "/admin/killsource?mount=/live", map[string]string{"Accept": "*/*"}, http.StatusUnauthorized},
		{"an /admin action from a trusted origin", http.MethodGet, "/admin/killsource?mount=/live", map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://panel.example.com"}, http.StatusUnauthorized},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(ctx, tt.method, base+tt.path, strings.NewReader(""))
			if err != nil {
				t.Fatal(err)
			}
			req.SetBasicAuth("admin", "wrong")
			for k, v := range tt.headers {
				req.Header.Set(k, v)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			if err := resp.Body.Close(); err != nil {
				t.Error(err)
			}
			// A wrong password may also be backed off with 429; it is
			// still the credential check that answered.
			got := resp.StatusCode
			if got == http.StatusTooManyRequests {
				got = http.StatusUnauthorized
			}
			if got != tt.want {
				t.Errorf("%s %s answered %d, want %d", tt.method, tt.path, resp.StatusCode, tt.want)
			}
		})
	}
	if !strings.Contains(logs.String(), "SW-CROSS-SITE-REFUSED") {
		t.Errorf("no refusal was logged:\n%s", logs.String())
	}
}
