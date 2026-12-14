// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package web

import (
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/config"
)

// TestSignInOvertakenByReload changes a mount's source password while a
// sign-in with the old one is being checked, which a costly hash makes
// slow: the session must not go on as if the new one had been given.
func TestSignInOvertakenByReload(t *testing.T) {
	f := newFixture(t, true)
	hash := func(password string) string {
		h, err := auth.HashPassword([]byte(password), auth.Params{Memory: 32 << 10, Time: 8, Threads: 1, SaltLen: 16, KeyLen: 32}, rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	reload := func(hash string) {
		s := config.DefaultMountSettings()
		s.SourcePasswordHash = hash
		u, err := f.reg.Prepare(s, []config.Mount{{Path: "/live", MountSettings: s}}, 4)
		if err != nil {
			t.Fatal(err)
		}
		f.reg.Apply(u)
	}
	reload(hash("old"))
	next := hash("new")
	got := make(chan *httptest.ResponseRecorder)
	go func() {
		got <- f.serve(t, http.MethodPost, SignInPath, url.Values{"user": {"source"}, "password": {"old"}, "mount": {"/live"}}, nil)
	}()
	time.Sleep(20 * time.Millisecond)
	reload(next)
	w := <-got
	if w.Code != http.StatusSeeOther {
		return // The reload came first, and the old password was refused.
	}
	if w := f.serve(t, http.MethodGet, MountPagePath+"?mount=/live", nil, sessionCookie(w)); w.Code == http.StatusOK {
		t.Error("the session opened with the old password manages the mount after the reload")
	}
}

// TestSessionsOfOneAccount checks that one account's sign-ins end its own
// least recent session, not another account's.
func TestSessionsOfOneAccount(t *testing.T) {
	f := newFixture(t, true)
	open := func(c *http.Cookie, target string) bool {
		return f.serve(t, http.MethodGet, target, nil, c).Code == http.StatusOK
	}
	admin := f.signIn(t, "admin", "admin-pw", "")
	f.clock.add(time.Second)
	first := f.signIn(t, "source", "source-pw", "/live")
	f.clock.add(time.Second)
	second := f.signIn(t, "source", "source-pw", "/live")
	f.clock.add(time.Second)
	for range maxAccountSessions - 1 {
		f.signIn(t, "source", "source-pw", "/live")
	}
	const page = MountPagePath + "?mount=/live"
	if open(first, page) || !open(second, page) {
		t.Error("the account's limit did not end just its least recent session")
	}
	if !open(admin, IndexPath) {
		t.Error("a source user's sign-ins ended the administrator's session")
	}
}
