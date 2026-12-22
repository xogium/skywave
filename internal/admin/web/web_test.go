// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package web

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/admin/api"
	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/auth/authtest"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/mount"
)

// clock is a settable time for sessions.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// clients numbers the client addresses of fixtures.
var clients atomic.Int64

// fixture is a Handler over the listed mounts /live, whose source user
// is "source", and /other, whose source user is "other", both with the
// source password "source-pw", and an administrator "admin" with the
// password "admin-pw" unless made without one.
type fixture struct {
	h     *Handler
	svc   *api.Service
	reg   *mount.Registry
	clock *clock
	logs  *bytes.Buffer
	// remote is the client address requests come from; each fixture
	// uses its own so that failed sign-ins in one test do not back off
	// another.
	remote string
	// passwords holds the password each session that signIn opened was
	// signed in with, by its cookie's value, for forms that ask again.
	passwords map[string]string
}

func newFixture(t *testing.T, withAdmin bool) *fixture {
	t.Helper()
	return newFixtureWith(t, withAdmin, nil)
}

// newFixtureWith is newFixture with reload as the service's Reloader, and
// the mounts more, which have the settings of /live.
func newFixtureWith(t *testing.T, withAdmin bool, reload api.Reloader, more ...config.Mount) *fixture {
	t.Helper()
	settings := config.DefaultMountSettings()
	settings.SourcePasswordHash = authtest.Hash(t, "source-pw")
	live := config.Mount{Path: "/live", MountSettings: settings}
	live.MaxListeners = 5
	other := config.Mount{Path: "/other", MountSettings: settings}
	other.SourceUser = "other"
	mounts := []config.Mount{live, other}
	for _, mc := range more {
		mc.MountSettings = settings
		mounts = append(mounts, mc)
	}
	reg, err := mount.NewRegistry(settings, mounts, 4)
	if err != nil {
		t.Fatal(err)
	}
	admin := config.Admin{User: "admin"}
	if withAdmin {
		admin.PasswordHash = authtest.Hash(t, "admin-pw")
	}
	logs := &bytes.Buffer{}
	log := slog.New(slog.NewTextHandler(logs, nil))
	svc, err := api.New(api.Options{Admin: admin, Mounts: reg, Verifier: auth.NewVerifier(1),
		Listeners: func() int64 { return 3 }, MaxListeners: 100, Log: log, Reload: reload})
	if err != nil {
		t.Fatal(err)
	}
	c := &clock{t: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
	return &fixture{h: New(Options{Service: svc, Log: log, Now: c.now}), svc: svc, reg: reg, clock: c, logs: logs,
		remote: "192.0.2." + strconv.FormatInt(clients.Add(1), 10) + ":4000"}
}

// serve sends a request to the handler the server routes path to.
func (f *fixture) serve(t *testing.T, method, target string, form url.Values, cookie *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	body, ctype := "", ""
	if form != nil {
		body, ctype = form.Encode(), "application/x-www-form-urlencoded"
	}
	return f.serveBody(t, method, target, []byte(body), ctype, cookie)
}

// serveBody is serve with a body of type ctype.
func (f *fixture) serveBody(t *testing.T, method, target string, body []byte, ctype string, cookie *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(context.Background(), method, target, bytes.NewReader(body))
	r.RemoteAddr = f.remote
	if ctype != "" {
		r.Header.Set("Content-Type", ctype)
	}
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	handlers := map[string]http.HandlerFunc{
		StationsPath: f.h.ServeStations, RootPath: f.h.ServeRoot, IndexPath: f.h.ServeIndex, MountPagePath: f.h.ServeMount,
		SignInPath: f.h.ServeSignIn, SignOutPath: f.h.ServeSignOut, StylePath: f.h.ServeStyle, ScriptPath: f.h.ServeScript, LogoPath: f.h.ServeLogo,
		KickPath: f.h.ServeKick, KillSourcePath: f.h.ServeKillSource, MidrollPath: f.h.ServeMidroll, MovePath: f.h.ServeMove, MetadataPath: f.h.ServeMetadata, ReloadPath: f.h.ServeReload,
		CodePath: f.h.ServeCode, TOTPPath: f.h.ServeTOTP, TOTPOnPath: f.h.ServeTOTPOn, TOTPOffPath: f.h.ServeTOTPOff,
		RecoveryCodesPath: f.h.ServeRecoveryCodes, ResetTwoStepPath: f.h.ServeResetTwoStep,
		KeysPath: f.h.ServeKeys, KeyBeginPath: f.h.ServeKeyBegin, KeyAddPath: f.h.ServeKeyAdd, KeyRemovePath: f.h.ServeKeyRemove,
		KeyConfirmBeginPath: f.h.ServeKeyConfirmBegin, KeyConfirmPath: f.h.ServeKeyConfirm,
		ConfigPath: f.h.ServeConfig, ConfigEditPath: f.h.ServeConfigEdit, ConfigAddPath: f.h.ServeConfigAdd, ConfigRemovePath: f.h.ServeConfigRemove,
		KeyStepBeginPath: f.h.ServeKeyStepBegin, KeyStepPath: f.h.ServeKeyStep, PasskeyBeginPath: f.h.ServePasskeyBegin, PasskeyPath: f.h.ServePasskey,
	}
	handler, ok := handlers[r.URL.Path]
	if !ok {
		t.Fatalf("no handler for %s", r.URL.Path)
	}
	handler(w, r)
	if found := blockedInline.FindString(w.Body.String()); found != "" && strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
		t.Errorf("%s %s answers with a page that holds %q, which its own Content-Security-Policy blocks", method, target, found)
	}
	return w
}

// blockedInline matches the styles and scripts inside a page that the
// pages' Content-Security-Policy keeps from applying: style elements and
// attributes, event handler attributes and scripts without an address.
var blockedInline = regexp.MustCompile(`<style|<script>|<[a-z][^>]*\s(style|on[a-z]+)="`)

// signIn signs in with user, password and mount and returns the
// session cookie.
func (f *fixture) signIn(t *testing.T, user, password, mountPath string) *http.Cookie {
	t.Helper()
	w := f.serve(t, http.MethodPost, SignInPath, url.Values{"user": {user}, "password": {password}, "mount": {mountPath}, "next": {IndexPath}}, nil)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("signing in as %s answered %d, want 303; body:\n%s", user, w.Code, w.Body)
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == cookieName {
			if f.passwords == nil {
				f.passwords = map[string]string{}
			}
			f.passwords[c.Value] = password
			return c
		}
	}
	t.Fatal("signing in set no session cookie")
	return nil
}

func TestPagesRedirectToSignIn(t *testing.T) {
	f := newFixture(t, true)
	for target, want := range map[string]string{
		IndexPath:                      SignInPath,
		MountPagePath + "?mount=/live": SignInPath + "?next=" + url.QueryEscape(MountPagePath+"?mount=/live"),
	} {
		w := f.serve(t, http.MethodGet, target, nil, nil)
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != want {
			t.Errorf("GET %s without a session answered %d to %q, want 303 to %q", target, w.Code, w.Header().Get("Location"), want)
		}
	}
	if w := f.serve(t, http.MethodGet, RootPath, nil, nil); w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != IndexPath {
		t.Errorf("GET %s answered %d to %q, want 301 to %s", RootPath, w.Code, w.Header().Get("Location"), IndexPath)
	}
}

func TestAdminSignsInAndSeesEveryMount(t *testing.T) {
	f := newFixture(t, true)
	w := f.serve(t, http.MethodPost, SignInPath, url.Values{"user": {"admin"}, "password": {"admin-pw"}, "next": {MountPagePath + "?mount=/other"}}, nil)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != MountPagePath+"?mount=/other" {
		t.Fatalf("signing in answered %d to %q, want 303 to the page it came from", w.Code, w.Header().Get("Location"))
	}
	var c *http.Cookie
	for _, k := range w.Result().Cookies() {
		if k.Name == cookieName {
			c = k
		}
	}
	if c == nil || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != IndexPath || len(c.Value) < 40 {
		t.Fatalf("session cookie = %+v, want an HttpOnly, SameSite=Strict cookie for %s with a long token", c, IndexPath)
	}
	if !strings.Contains(f.logs.String(), "Someone signed in to the web admin.") || strings.Contains(f.logs.String(), "admin-pw") {
		t.Errorf("the sign-in was not logged, or the password was:\n%s", f.logs)
	}

	w = f.serve(t, http.MethodGet, IndexPath, nil, c)
	body := w.Body.String()
	if w.Code != http.StatusOK {
		t.Fatalf("GET %s answered %d", IndexPath, w.Code)
	}
	for _, want := range []string{"<h2 id=\"server-heading\">Server</h2>", "/live", "/other", "3 of 100", "Off air", `aria-current="page"`, "Sign out"} {
		if !strings.Contains(body, want) {
			t.Errorf("the overview lacks %q:\n%s", want, body)
		}
	}
	for _, h := range []string{"Cache-Control", "Content-Security-Policy", "X-Frame-Options"} {
		if w.Header().Get(h) == "" {
			t.Errorf("the overview has no %s header", h)
		}
	}
	if w := f.serve(t, http.MethodGet, MountPagePath+"?mount=/other", nil, c); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "No listeners are connected.") {
		t.Errorf("GET the page of /other answered %d:\n%s", w.Code, w.Body)
	}
	if w := f.serve(t, http.MethodGet, MountPagePath+"?mount=/missing", nil, c); w.Code != http.StatusNotFound {
		t.Errorf("GET the page of a missing mount answered %d, want 404", w.Code)
	}
	if w := f.serve(t, http.MethodGet, SignInPath, nil, c); w.Code != http.StatusSeeOther {
		t.Errorf("GET %s while signed in answered %d, want 303 onwards", SignInPath, w.Code)
	}
}

func TestWrongPasswordShowsTheFormAgain(t *testing.T) {
	f := newFixture(t, true)
	w := f.serve(t, http.MethodPost, SignInPath, url.Values{"user": {"admin"}, "password": {"not-it"}}, nil)
	body := w.Body.String()
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("a wrong password answered %d, want 401", w.Code)
	}
	if w.Header().Get("WWW-Authenticate") != "" {
		t.Error("a failed sign-in asked for Basic credentials, which would open the browser's dialog")
	}
	for _, want := range []string{"<title>Sign-in failed · Skywave</title>", "The user name or password is wrong.", `aria-describedby="signin-error"`, `value="admin"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "not-it") {
		t.Error("the page repeats the password")
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == cookieName {
			t.Error("a failed sign-in set a session cookie")
		}
	}
}

func TestSourceUserSeesOnlyItsMount(t *testing.T) {
	f := newFixture(t, true)
	c := f.signIn(t, "source", "source-pw", "/live")
	w := f.serve(t, http.MethodGet, IndexPath, nil, c)
	body := w.Body.String()
	if strings.Contains(body, "/other") || strings.Contains(body, "server-heading") || !strings.Contains(body, "/live") || !strings.Contains(body, "My mount") {
		t.Errorf("a source user's overview shows more or less than its own mount:\n%s", body)
	}
	if w := f.serve(t, http.MethodGet, MountPagePath+"?mount=/other", nil, c); w.Code != http.StatusForbidden {
		t.Errorf("a source user's GET of another mount answered %d, want 403", w.Code)
	}
	if w := f.serve(t, http.MethodGet, MountPagePath+"?mount=/live", nil, c); w.Code != http.StatusOK {
		t.Errorf("a source user's GET of its mount answered %d, want 200", w.Code)
	}
	// The source user of /other cannot sign in to /live.
	if w := f.serve(t, http.MethodPost, SignInPath, url.Values{"user": {"other"}, "password": {"source-pw"}, "mount": {"/live"}}, nil); w.Code != http.StatusUnauthorized {
		t.Errorf("signing in to /live as the source user of /other answered %d, want 401", w.Code)
	}
}

func TestSignInRefusals(t *testing.T) {
	f := newFixture(t, false)
	w := f.serve(t, http.MethodPost, SignInPath, url.Values{"user": {"admin"}, "password": {"x"}}, nil)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "admin.password_hash") {
		t.Errorf("signing in as an administrator that is not configured answered %d:\n%s", w.Code, w.Body)
	}
	w = f.serve(t, http.MethodPost, SignInPath, url.Values{"user": {"source"}, "password": {"source-pw"}, "mount": {"/nowhere"}}, nil)
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "There is no mount at /nowhere.") {
		t.Errorf("signing in to a missing mount answered %d:\n%s", w.Code, w.Body)
	}
	f.signIn(t, "source", "source-pw", "/live")
	if w := f.serve(t, http.MethodPut, SignInPath, nil, nil); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("PUT %s answered %d, want 405", SignInPath, w.Code)
	}
	if w := f.serve(t, http.MethodGet, SignOutPath, nil, nil); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET %s answered %d, want 405", SignOutPath, w.Code)
	}
}

func TestSignOutEndsTheSession(t *testing.T) {
	f := newFixture(t, true)
	c := f.signIn(t, "admin", "admin-pw", "")
	w := f.serve(t, http.MethodPost, SignOutPath, nil, c)
	if w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), SignInPath) {
		t.Fatalf("signing out answered %d to %q", w.Code, w.Header().Get("Location"))
	}
	cleared := false
	for _, k := range w.Result().Cookies() {
		cleared = cleared || k.Name == cookieName && k.MaxAge < 0
	}
	if !cleared {
		t.Error("signing out did not clear the cookie")
	}
	if w := f.serve(t, http.MethodGet, IndexPath, nil, c); w.Code != http.StatusSeeOther {
		t.Errorf("the old cookie still opens the overview: %d", w.Code)
	}
	if w := f.serve(t, http.MethodGet, SignInPath+"?signed-out", nil, nil); !strings.Contains(w.Body.String(), "You have signed out.") {
		t.Errorf("the sign-in page does not say the user signed out:\n%s", w.Body)
	}
}

func TestSessionsExpire(t *testing.T) {
	f := newFixture(t, true)
	c := f.signIn(t, "admin", "admin-pw", "")
	f.clock.add(sessionIdle - time.Minute)
	if w := f.serve(t, http.MethodGet, IndexPath, nil, c); w.Code != http.StatusOK {
		t.Fatalf("a session used within its idle time was refused: %d", w.Code)
	}
	f.clock.add(sessionIdle)
	if w := f.serve(t, http.MethodGet, IndexPath, nil, c); w.Code != http.StatusSeeOther {
		t.Errorf("a session idle for %s was still open: %d", sessionIdle, w.Code)
	}

	c = f.signIn(t, "admin", "admin-pw", "")
	for range int(sessionLifetime / (sessionIdle / 2)) {
		f.clock.add(sessionIdle / 2)
		if w := f.serve(t, http.MethodGet, IndexPath, nil, c); w.Code != http.StatusOK {
			return // Ended once its lifetime passed.
		}
	}
	t.Errorf("a session in use was still open after %s", sessionLifetime)
}

func TestSessionEndsWhenTheCredentialsChange(t *testing.T) {
	f := newFixture(t, true)
	c := f.signIn(t, "admin", "admin-pw", "")
	l, err := f.svc.Prepare(config.Admin{User: "admin", PasswordHash: authtest.Hash(t, "new-pw")}, 100, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	f.svc.Apply(l)
	if w := f.serve(t, http.MethodGet, IndexPath, nil, c); w.Code != http.StatusSeeOther {
		t.Errorf("a session opened with the old password was still open: %d", w.Code)
	}
	if !strings.Contains(f.logs.String(), "credentials it was opened with changed") {
		t.Errorf("the end of the session was not logged:\n%s", f.logs)
	}
	if f.h.sessions.count() != 0 {
		t.Errorf("%d sessions are kept, want 0", f.h.sessions.count())
	}
}

func TestStyle(t *testing.T) {
	f := newFixture(t, true)
	w := f.serve(t, http.MethodGet, StylePath+"?v="+styleVersion, nil, nil)
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "text/css; charset=utf-8" || !strings.Contains(w.Header().Get("Cache-Control"), "immutable") {
		t.Errorf("GET the stylesheet answered %d with %v", w.Code, w.Header())
	}
	if w.Body.Len() != len(style) {
		t.Errorf("the stylesheet has %d bytes, want %d", w.Body.Len(), len(style))
	}
	if w := f.serve(t, http.MethodGet, StylePath, nil, nil); w.Header().Get("Cache-Control") != "no-cache" {
		t.Errorf("an unversioned stylesheet request may be cached: %q", w.Header().Get("Cache-Control"))
	}
}

func TestLogo(t *testing.T) {
	f := newFixture(t, true)
	w := f.serve(t, http.MethodGet, LogoPath+"?v="+logoVersion, nil, nil)
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "image/svg+xml" || !strings.Contains(w.Header().Get("Cache-Control"), "immutable") {
		t.Errorf("GET the logo answered %d with %v", w.Code, w.Header())
	}
	if !bytes.Equal(w.Body.Bytes(), logo) {
		t.Errorf("the logo has %d bytes, want the %d of the embedded file", w.Body.Len(), len(logo))
	}
	if w := f.serve(t, http.MethodGet, LogoPath, nil, nil); w.Header().Get("Cache-Control") != "no-cache" {
		t.Errorf("an unversioned logo request may be cached: %q", w.Header().Get("Cache-Control"))
	}
	if err := xml.Unmarshal(logo, new(struct{})); err != nil {
		t.Errorf("the logo is not well-formed XML: %v", err)
	}
}

// TestPagesShowTheLogo checks that the layout of the public pages and of
// the web admin gives the logo as the page's icon, and as an image that
// is described and stands outside the link, whose name stays short.
func TestPagesShowTheLogo(t *testing.T) {
	f := newFixture(t, true)
	for path, home := range map[string]string{StationsPath: "/", SignInPath: IndexPath} {
		body := f.serve(t, http.MethodGet, path, nil, nil).Body.String()
		for _, want := range []string{
			`<link rel="icon" type="image/svg+xml" sizes="any" href="` + LogoPath + "?v=" + logoVersion + `">`,
			`<img class="logo" src="` + LogoPath + "?v=" + logoVersion + `" alt="Skywave logo: two white arcs, `,
			`<a href="` + home + `">Skywave</a>`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("%s lacks %q:\n%s", path, want, body)
			}
		}
	}
}

func TestSafeNext(t *testing.T) {
	for next, want := range map[string]string{
		"":                            IndexPath,
		"/admin/":                     "/admin/",
		"/admin/mount?mount=/live":    "/admin/mount?mount=/live",
		"/admin/sign-in":              IndexPath,
		"/admin/sign-out":             IndexPath,
		"//example.com/admin/":        IndexPath,
		"https://example.com/admin/":  IndexPath,
		"/admin/../live":              IndexPath,
		"/api/v1/status":              IndexPath,
		"/admin\\@example.com":        IndexPath,
		"/admin/\r\nLocation: x":      IndexPath,
		"javascript:alert(1)":         IndexPath,
		"/admin/%2e%2e/metrics":       IndexPath,
		"/admin%2Fmount":              IndexPath,
		"/%61dmin/mount":              IndexPath,
		"/admin/mount?mount=%2Fother": "/admin/mount?mount=%2Fother",
	} {
		if got := safeNext(next); got != want {
			t.Errorf("safeNext(%q) = %q, want %q", next, got, want)
		}
	}
}

// FuzzSafeNext checks that safeNext never panics and only ever returns
// a path of the web admin that cannot lead off the site.
func FuzzSafeNext(f *testing.F) {
	for _, s := range []string{"", "/admin/", "//x", "/admin/mount?mount=/a", "https://x/", "/admin/%2e%2e/", "/admin%2F0", "\\\\x"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, next string) {
		got := safeNext(next)
		u, err := url.Parse(got)
		if err != nil || u.Scheme != "" || u.Host != "" || !strings.HasPrefix(got, IndexPath) || strings.HasPrefix(got, "//") {
			t.Fatalf("safeNext(%q) = %q, which could lead off the web admin", next, got)
		}
		for _, seg := range strings.Split(u.Path, "/") {
			if seg == "." || seg == ".." {
				t.Fatalf("safeNext(%q) = %q, whose path climbs out of the web admin", next, got)
			}
		}
	})
}

func TestSessionLimit(t *testing.T) {
	c := &clock{t: time.Unix(0, 0)}
	s := newSessions(c.now)
	first, err := s.start(api.Identity{User: "first"})
	if err != nil {
		t.Fatal(err)
	}
	for i := range maxSessions {
		c.add(time.Second)
		if _, err := s.start(api.Identity{Mount: fmt.Sprintf("/%d", i%(2*maxSessions/maxAccountSessions)), User: "more"}); err != nil {
			t.Fatal(err)
		}
	}
	if s.count() != maxSessions {
		t.Errorf("%d sessions are kept, want %d", s.count(), maxSessions)
	}
	if _, _, ok := s.get(first); !ok {
		t.Error("the administrator's only session was ended to make room for those of source users")
	}
}

// TestSessionCookieSecure checks that the session cookie is sent over
// TLS only when the sign-in came over TLS or server.public_url is https,
// as behind a proxy that ends TLS.
func TestSessionCookieSecure(t *testing.T) {
	for _, tt := range []struct {
		publicURL string
		want      bool
	}{
		{"", false},
		{"http://localhost:8000/", false},
		{"https://radio.example.com/", true},
		{"HTTPS://radio.example.com/", true},
	} {
		f := newFixture(t, true)
		f.h.SetPublicURL(tt.publicURL)
		w := f.serve(t, http.MethodPost, SignInPath, url.Values{"user": {"admin"}, "password": {"admin-pw"}, "next": {IndexPath}}, nil)
		c := sessionCookie(w)
		if c == nil {
			t.Fatalf("public_url %q: signing in set no cookie", tt.publicURL)
		}
		if c.Secure != tt.want {
			t.Errorf("public_url %q: the cookie's Secure is %t, want %t", tt.publicURL, c.Secure, tt.want)
		}
	}
}

// TestScriptParts checks that every script file is part of the script the
// pages load.
func TestScriptParts(t *testing.T) {
	files, err := scriptFiles.ReadDir("static")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if !slices.Contains(scriptParts, f.Name()) {
			t.Errorf("no page loads static/%s: scriptParts leaves it out", f.Name())
		}
	}
	if len(files) != len(scriptParts) {
		t.Errorf("scriptParts names %d files, and static has %d", len(scriptParts), len(files))
	}
}
