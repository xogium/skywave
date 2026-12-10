// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package icecastcompat

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/xogium/skywave/internal/admin/api"
	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/observe/observetest"
)

// shoutcastFixture is a handler over /live, the mount of the Shoutcast
// address, and /two, whose shoutcast_id is 2 and whose source user is
// dj, both with a source attached and the source password "secret".
type shoutcastFixture struct {
	handler *Handler
	mounts  *mount.Registry
	logs    *observetest.Logs
}

func newShoutcastFixture(t *testing.T) *shoutcastFixture {
	t.Helper()
	settings := config.DefaultMountSettings()
	settings.SourcePasswordHash = testHash(t, "secret")
	two := config.Mount{Path: "/two", ShoutcastID: 2, MountSettings: settings}
	two.SourceUser = "dj"
	mounts, err := mount.NewRegistry(settings, []config.Mount{{Path: "/live", MountSettings: settings}, two}, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/live", "/two"} {
		src, err := mounts.Lookup(path).Attach("audio/mpeg", func(error) {})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(src.Close)
	}
	logs := &observetest.Logs{}
	log := observe.NewLogger(logs, observe.Options{})
	svc, err := api.New(api.Options{
		Admin: config.Admin{User: "admin", PasswordHash: testHash(t, "adminpw")}, Mounts: mounts, Verifier: auth.NewVerifier(1),
		Listeners: func() int64 { return 0 }, MaxListeners: 100, Log: log,
	})
	if err != nil {
		t.Fatal(err)
	}
	h := NewHandler(svc, mounts, log)
	h.SetShoutcastMounts(func(net.Addr) (string, bool) { return "/live", true })
	return &shoutcastFixture{handler: h, mounts: mounts, logs: logs}
}

func (f *shoutcastFixture) update(t *testing.T, q url.Values) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, ShoutcastTitlePath+"?"+q.Encode(), nil)
	w := httptest.NewRecorder()
	f.handler.ServeShoutcastTitle(w, r)
	return w
}

func (f *shoutcastFixture) title(path string) string {
	b := f.mounts.Lookup(path).Feed().Metadata()
	if b == nil {
		return ""
	}
	return b.Title()
}

func TestShoutcastTitle(t *testing.T) {
	for _, tt := range []struct {
		name  string
		q     url.Values
		mount string
	}{
		{"password", url.Values{"mode": {"updinfo"}, "pass": {"secret"}, "song": {"A - B"}}, "/live"},
		{"user and password", url.Values{"mode": {"updinfo"}, "pass": {"source:secret"}, "song": {"A - B"}}, "/live"},
		{"administrator", url.Values{"mode": {"updinfo"}, "pass": {"admin:adminpw"}, "song": {"A - B"}}, "/live"},
		{"stream ID 1", url.Values{"mode": {"updinfo"}, "pass": {"secret"}, "song": {"A - B"}, "sid": {"1"}}, "/live"},
		{"stream ID 2", url.Values{"mode": {"updinfo"}, "pass": {"dj:secret"}, "song": {"A - B"}, "sid": {"2"}}, "/two"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newShoutcastFixture(t)
			w := f.update(t, tt.q)
			if w.Code != http.StatusOK {
				t.Fatalf("response = %d %q", w.Code, w.Body.String())
			}
			if got := f.title(tt.mount); got != "A - B" {
				t.Errorf("the title of %s is %q", tt.mount, got)
			}
			if strings.Contains(f.logs.String(), "secret") || strings.Contains(f.logs.String(), "adminpw") {
				t.Errorf("a password was logged:\n%s", f.logs.String())
			}
		})
	}
}

func TestShoutcastTitleRefused(t *testing.T) {
	for _, tt := range []struct {
		name   string
		q      url.Values
		status int
		logged string
	}{
		{"wrong password", url.Values{"mode": {"updinfo"}, "pass": {"nope"}, "song": {"x"}}, http.StatusUnauthorized, "SW-METADATA-AUTH-FAILED"},
		{"no password", url.Values{"mode": {"updinfo"}, "song": {"x"}}, http.StatusUnauthorized, "SW-METADATA-REFUSED"},
		{"other mode", url.Values{"mode": {"viewxml"}, "pass": {"secret"}}, http.StatusBadRequest, "SW-METADATA-REFUSED"},
		{"no song", url.Values{"mode": {"updinfo"}, "pass": {"secret"}}, http.StatusBadRequest, "SW-METADATA-REFUSED"},
		{"bad stream ID", url.Values{"mode": {"updinfo"}, "pass": {"secret"}, "song": {"x"}, "sid": {"0"}}, http.StatusBadRequest, "SW-METADATA-REFUSED"},
		{"unknown stream ID", url.Values{"mode": {"updinfo"}, "pass": {"secret"}, "song": {"x"}, "sid": {"3"}}, http.StatusNotFound, "SW-METADATA-REFUSED"},
		{"password of another mount", url.Values{"mode": {"updinfo"}, "pass": {"dj:secret"}, "song": {"x"}}, http.StatusUnauthorized, "SW-METADATA-AUTH-FAILED"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newShoutcastFixture(t)
			w := f.update(t, tt.q)
			if w.Code != tt.status || iceReturn(t, w).Return != 0 {
				t.Errorf("response = %d %q, want status %d", w.Code, w.Body.String(), tt.status)
			}
			if !strings.Contains(f.logs.String(), tt.logged) {
				t.Errorf("the refusal was not logged as %s:\n%s", tt.logged, f.logs.String())
			}
			if f.title("/live") != "" || f.title("/two") != "" {
				t.Error("a refused update set a title")
			}
		})
	}
}
