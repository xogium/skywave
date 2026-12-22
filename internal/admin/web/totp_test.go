// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package web

import (
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/state"
)

// withState gives the fixture a state store in a new directory.
func (f *fixture) withState(t *testing.T, requireTwoStep bool) *state.Store {
	t.Helper()
	store, err := state.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f.h.SetState(store, requireTwoStep, nil)
	return store
}

// sessionCookie returns the session cookie w sets, or nil.
func sessionCookie(w *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range w.Result().Cookies() {
		if c.Name == cookieName {
			return c
		}
	}
	return nil
}

var (
	reKey  = regexp.MustCompile(`id="key" type="text" readonly value="([A-Z2-7 ]+)"`)
	reCode = regexp.MustCompile(`<li><code>([a-z2-7]{5}-[a-z2-7]{5})</code></li>`)
)

// code returns the TOTP code for secret at the fixture's time, moved
// on by steps steps of 30 seconds.
func (f *fixture) code(secret []byte, steps int64) string {
	return auth.TOTPCode(secret, auth.TOTPStep(f.clock.now())+steps)
}

// enroll sets TOTP up for the session cookie names, and returns the
// secret, the recovery codes and the codes page.
func (f *fixture) enroll(t *testing.T, cookie *http.Cookie) ([]byte, []string, *httptest.ResponseRecorder) {
	t.Helper()
	w := f.serve(t, http.MethodGet, TOTPPath, nil, cookie)
	m := reKey.FindStringSubmatch(w.Body.String())
	if w.Code != http.StatusOK || m == nil {
		t.Fatalf("the setup page answered %d without a key:\n%s", w.Code, w.Body)
	}
	secret, err := auth.DecodeTOTPSecret(strings.ReplaceAll(m[1], " ", ""))
	if err != nil {
		t.Fatal(err)
	}
	w = f.serve(t, http.MethodPost, TOTPOnPath, url.Values{"code": {f.code(secret, 0)}, "password": {f.passwords[cookie.Value]}}, cookie)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Save your recovery codes") {
		t.Fatalf("confirming the code answered %d:\n%s", w.Code, w.Body)
	}
	var codes []string
	for _, c := range reCode.FindAllStringSubmatch(w.Body.String(), -1) {
		codes = append(codes, c[1])
	}
	if len(codes) != auth.RecoveryCodes {
		t.Fatalf("the codes page shows %d recovery codes", len(codes))
	}
	return secret, codes, w
}

// startSignIn gives the password and returns the cookie of the session
// waiting for a code.
func (f *fixture) startSignIn(t *testing.T, user, password, mountPath string) *http.Cookie {
	t.Helper()
	w := f.serve(t, http.MethodPost, SignInPath, url.Values{"user": {user}, "password": {password}, "mount": {mountPath}, "next": {"/admin/mount?mount=/live"}}, nil)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != CodePath {
		t.Fatalf("the password answered %d to %q, want a redirect to the code page", w.Code, w.Header().Get("Location"))
	}
	c := sessionCookie(w)
	if c == nil || c.MaxAge != int(pendingLifetime.Seconds()) {
		t.Fatalf("the pending session cookie is %+v", c)
	}
	return c
}

func TestTOTPSetUpAndSignIn(t *testing.T) {
	f := newFixture(t, true)
	store := f.withState(t, false)
	cookie := f.signIn(t, "admin", "admin-pw", "")

	w := f.serve(t, http.MethodGet, TOTPPath, nil, cookie)
	body := w.Body.String()
	for _, want := range []string{`<svg xmlns="http://www.w3.org/2000/svg"`, `role="img"`, `<a href="#qr-code">`, `id="qr-code" tabindex="-1"`, `href="otpauth://totp/Skywave:admin%20at%20example.com?`, "Turn on TOTP", `aria-current="page"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the setup page lacks %q", want)
		}
	}
	checkAccessible(t, "setup", body)
	// The same secret is offered until it is confirmed.
	if again := f.serve(t, http.MethodGet, TOTPPath, nil, cookie); reKey.FindString(again.Body.String()) != reKey.FindString(body) {
		t.Error("the setup page offered a new key on the second visit")
	}

	secret, _, codesPage := f.enroll(t, cookie)
	checkAccessible(t, "codes", codesPage.Body.String())
	if !strings.Contains(f.logs.String(), "Someone turned on TOTP for the web admin.") {
		t.Error("turning TOTP on was not logged")
	}
	if got, err := store.TOTP(state.AdminRole); err != nil || got == nil || len(got.Recovery) != auth.RecoveryCodes {
		t.Fatalf("the store holds %+v, %v", got, err)
	}
	if w := f.serve(t, http.MethodGet, TOTPPath, nil, cookie); !strings.Contains(w.Body.String(), "Done: Authenticator app") || !strings.Contains(w.Body.String(), "10 recovery codes are left") {
		t.Errorf("after setting up, the page says:\n%s", w.Body)
	}
	f.serve(t, http.MethodPost, SignOutPath, nil, cookie)

	pending := f.startSignIn(t, "admin", "admin-pw", "")
	if w := f.serve(t, http.MethodGet, IndexPath, nil, pending); w.Code != http.StatusSeeOther || w.Header().Get("Location") != CodePath {
		t.Errorf("a pending session reached the overview: %d to %q", w.Code, w.Header().Get("Location"))
	}
	w = f.serve(t, http.MethodGet, CodePath, nil, pending)
	checkAccessible(t, "code", w.Body.String())
	// The code used to confirm the setup is not accepted again.
	w = f.serve(t, http.MethodPost, CodePath, url.Values{"code": {f.code(secret, 0)}}, pending)
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "The code is wrong.") {
		t.Errorf("a code used before answered %d:\n%s", w.Code, w.Body)
	}
	if !strings.Contains(f.logs.String(), "SW-WEB-TOTP-FAILED") {
		t.Error("the wrong code was not logged")
	}

	f.clock.add(30 * time.Second)
	w = f.serve(t, http.MethodPost, CodePath, url.Values{"code": {"  " + f.code(secret, 0)[:3] + " " + f.code(secret, 0)[3:]}}, pending)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/admin/mount?mount=/live" {
		t.Fatalf("the right code answered %d to %q:\n%s", w.Code, w.Header().Get("Location"), w.Body)
	}
	signedIn := sessionCookie(w)
	if signedIn == nil || signedIn.Value == pending.Value || signedIn.MaxAge != int(sessionLifetime.Seconds()) {
		t.Fatalf("signing in set the cookie %+v", signedIn)
	}
	if w := f.serve(t, http.MethodGet, IndexPath, nil, pending); w.Code != http.StatusSeeOther || w.Header().Get("Location") != SignInPath {
		t.Error("the pending session's token still works after signing in")
	}
	if w := f.serve(t, http.MethodGet, IndexPath, nil, signedIn); w.Code != http.StatusOK {
		t.Errorf("the overview answered %d after signing in with a code", w.Code)
	}
	if !strings.Contains(f.logs.String(), "with=TOTP") {
		t.Error("the sign-in log does not say TOTP was used")
	}
}

func TestRecoveryCodesWorkOnce(t *testing.T) {
	f := newFixture(t, true)
	f.withState(t, false)
	_, codes, _ := f.enroll(t, f.signIn(t, "admin", "admin-pw", ""))

	pending := f.startSignIn(t, "admin", "admin-pw", "")
	w := f.serve(t, http.MethodPost, CodePath, url.Values{"code": {strings.ToUpper(codes[4])}}, pending)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("a recovery code answered %d:\n%s", w.Code, w.Body)
	}
	page := f.serve(t, http.MethodGet, "/admin/mount?mount=/live", nil, sessionCookie(w))
	if !strings.Contains(page.Body.String(), "You signed in with a recovery code, which cannot be used again. 9 recovery codes are left.") {
		t.Errorf("the page after a recovery code says:\n%s", page.Body)
	}

	pending = f.startSignIn(t, "admin", "admin-pw", "")
	if w := f.serve(t, http.MethodPost, CodePath, url.Values{"code": {codes[4]}}, pending); w.Code != http.StatusUnauthorized {
		t.Errorf("a recovery code was accepted twice: %d", w.Code)
	}
}

func TestWrongCodesLockTheAccount(t *testing.T) {
	f := newFixture(t, true)
	f.withState(t, false)
	secret, _, _ := f.enroll(t, f.signIn(t, "admin", "admin-pw", ""))
	f.clock.add(30 * time.Second)

	pending := f.startSignIn(t, "admin", "admin-pw", "")
	var w *httptest.ResponseRecorder
	for i := range lockAfter {
		// Each code comes from another address, so that the address
		// backoff, which wrong codes also feed, does not stop them first.
		f.remote = fmt.Sprintf("[2001:db8:%x::1]:4000", i+1)
		w = f.serve(t, http.MethodPost, CodePath, url.Values{"code": {"000000"}}, pending)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("wrong code %d answered %d", i+1, w.Code)
		}
	}
	if !strings.Contains(w.Body.String(), "refused for 15 minutes") || !strings.Contains(f.logs.String(), "SW-WEB-TOTP-LOCKED") {
		t.Errorf("the fifth wrong code did not lock the account:\n%s", w.Body)
	}
	// The pending session ended; a new one, even from another address,
	// is refused before its code is checked.
	f.remote = "[2001:db8:ff::1]:4000"
	pending = f.startSignIn(t, "admin", "admin-pw", "")
	w = f.serve(t, http.MethodPost, CodePath, url.Values{"code": {f.code(secret, 0)}}, pending)
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
		t.Errorf("a right code during the lock answered %d", w.Code)
	}

	f.clock.add(16 * time.Minute)
	pending = f.startSignIn(t, "admin", "admin-pw", "")
	if w := f.serve(t, http.MethodPost, CodePath, url.Values{"code": {f.code(secret, 0)}}, pending); w.Code != http.StatusSeeOther {
		t.Errorf("a right code after the lock answered %d:\n%s", w.Code, w.Body)
	}
}

func TestLockoutsGrow(t *testing.T) {
	l := newLockouts()
	now := time.Unix(0, 0)
	var got []time.Duration
	for range 9 {
		for range lockAfter - 1 {
			if d := l.fail("admin", now); d != 0 {
				t.Fatalf("locked after fewer than %d wrong codes", lockAfter)
			}
		}
		got = append(got, l.fail("admin", now))
	}
	want := []time.Duration{15 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour, 4 * time.Hour, 8 * time.Hour, 16 * time.Hour, 24 * time.Hour, 24 * time.Hour}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("lock %d lasts %s, want %s", i+1, got[i], want[i])
		}
	}
	l.succeed("admin")
	if d := l.locked("admin", now); d != 0 {
		t.Errorf("a right code left the account locked for %s", d)
	}
}

func TestPendingSessionsExpire(t *testing.T) {
	f := newFixture(t, true)
	f.withState(t, false)
	secret, _, _ := f.enroll(t, f.signIn(t, "admin", "admin-pw", ""))
	pending := f.startSignIn(t, "admin", "admin-pw", "")
	f.clock.add(pendingLifetime)
	w := f.serve(t, http.MethodPost, CodePath, url.Values{"code": {f.code(secret, 0)}}, pending)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != SignInPath+"?"+endedParam {
		t.Errorf("an expired pending session answered %d to %q", w.Code, w.Header().Get("Location"))
	}
}

func TestRequireTwoStep(t *testing.T) {
	f := newFixture(t, true)
	f.withState(t, true)
	w := f.serve(t, http.MethodPost, SignInPath, url.Values{"user": {"admin"}, "password": {"admin-pw"}, "next": {"/admin/mount?mount=/other"}}, nil)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != TOTPPath {
		t.Fatalf("the password answered %d to %q, want the setup page", w.Code, w.Header().Get("Location"))
	}
	setUp := sessionCookie(w)
	if w := f.serve(t, http.MethodGet, IndexPath, nil, setUp); w.Code != http.StatusSeeOther || w.Header().Get("Location") != TOTPPath {
		t.Errorf("the overview answered %d to %q before TOTP was set up", w.Code, w.Header().Get("Location"))
	}
	if w := f.serve(t, http.MethodPost, ReloadPath, url.Values{}, setUp); w.Code != http.StatusSeeOther || w.Header().Get("Location") != TOTPPath {
		t.Errorf("an action answered %d before TOTP was set up", w.Code)
	}
	page := f.serve(t, http.MethodGet, TOTPPath, nil, setUp)
	if !strings.Contains(page.Body.String(), "<h1>Set up an authenticator app</h1>") {
		t.Errorf("the setup page says:\n%s", page.Body)
	}
	secret, _, codes := f.enroll(t, setUp)
	if !strings.Contains(codes.Body.String(), `href="/admin/mount?mount=/other"`) {
		t.Error("the codes page does not continue to the page asked for")
	}
	signedIn := sessionCookie(codes)
	if signedIn == nil || signedIn.Value == setUp.Value {
		t.Fatal("setting TOTP up did not open a new session")
	}
	if w := f.serve(t, http.MethodGet, IndexPath, nil, signedIn); w.Code != http.StatusOK {
		t.Errorf("the overview answered %d after setting up", w.Code)
	}
	f.clock.add(30 * time.Second)
	w = f.serve(t, http.MethodPost, TOTPOffPath, url.Values{"code": {f.code(secret, 0)}}, signedIn)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("turning off answered %d", w.Code)
	}
	if page := f.serve(t, http.MethodGet, TOTPPath, nil, signedIn); !strings.Contains(page.Body.String(), "TOTP stays on, because the configuration sets admin.require_two_step and you have no security key.") {
		t.Errorf("turning off was not refused:\n%s", page.Body)
	}
	// A source user is not asked to set TOTP up.
	f.signIn(t, "source", "source-pw", "/live")
}

func TestNewRecoveryCodesAndTurningOff(t *testing.T) {
	f := newFixture(t, true)
	store := f.withState(t, false)
	cookie := f.signIn(t, "source", "source-pw", "/live")
	secret, old, _ := f.enroll(t, cookie)
	if got, err := store.TOTP("/live"); err != nil || got == nil {
		t.Fatalf("a source user's TOTP is kept under its mount: %v, %v", got, err)
	}

	w := f.serve(t, http.MethodPost, RecoveryCodesPath, url.Values{"code": {"123456"}}, cookie)
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "The code is wrong.") {
		t.Errorf("new codes with a wrong code answered %d", w.Code)
	}
	checkFormError(t, w.Body.String(), "codes-code")
	w = f.serve(t, http.MethodPost, TOTPOffPath, url.Values{"code": {"123456"}}, cookie)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("turning TOTP off with a wrong code answered %d", w.Code)
	}
	checkFormError(t, w.Body.String(), "off-code")
	w = f.serve(t, http.MethodPost, RecoveryCodesPath, url.Values{"code": {old[0]}}, cookie)
	if w.Code != http.StatusOK {
		t.Fatalf("new codes with a recovery code answered %d:\n%s", w.Code, w.Body)
	}
	fresh := reCode.FindAllStringSubmatch(w.Body.String(), -1)
	cur, err := store.TOTP("/live")
	if err != nil || len(fresh) != auth.RecoveryCodes || auth.MatchRecoveryCode(cur.Recovery, old[1]) >= 0 || auth.MatchRecoveryCode(cur.Recovery, fresh[0][1]) < 0 {
		t.Errorf("the recovery codes were not replaced: %v", err)
	}

	f.clock.add(30 * time.Second)
	w = f.serve(t, http.MethodPost, TOTPOffPath, url.Values{"code": {f.code(secret, 0)}}, cookie)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("turning off answered %d:\n%s", w.Code, w.Body)
	}
	if cur, err := store.TOTP("/live"); err != nil || cur != nil {
		t.Errorf("TOTP is still on: %v, %v", cur, err)
	}
	f.signIn(t, "source", "source-pw", "/live")
}

func TestAdministratorResetsASourceUsersTOTP(t *testing.T) {
	f := newFixture(t, true)
	store := f.withState(t, false)
	f.enroll(t, f.signIn(t, "source", "source-pw", "/live"))
	admin := f.signIn(t, "admin", "admin-pw", "")

	page := f.serve(t, http.MethodGet, "/admin/mount?mount=/live", nil, admin)
	if !strings.Contains(page.Body.String(), "Turn off the source user's second step") {
		t.Errorf("the mount page offers no reset:\n%s", page.Body)
	}
	if other := f.serve(t, http.MethodGet, "/admin/mount?mount=/other", nil, admin); !strings.Contains(other.Body.String(), "signs in to the web admin with the password alone") {
		t.Error("the page of a mount without TOTP does not say so")
	}
	target := ResetTwoStepPath + "?mount=" + url.QueryEscape("/live")
	w := f.serve(t, http.MethodPost, target, url.Values{}, admin)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Turn off the source user") {
		t.Fatalf("the reset did not ask first: %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), `name="password"`) {
		t.Error("the reset does not ask for the administrator's password")
	}
	// A session taken over, without the password, cannot reset it.
	w = f.serve(t, http.MethodPost, target, url.Values{"confirm": {"yes"}}, admin)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("the reset without the password answered %d, want 401", w.Code)
	}
	if cur, err := store.TOTP("/live"); err != nil || cur == nil {
		t.Fatalf("the reset without the password turned the source user's TOTP off: %v", err)
	}
	f.clock.add(10 * time.Minute)
	w = f.serve(t, http.MethodPost, target, url.Values{"confirm": {"yes"}, "password": {"admin-pw"}}, admin)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("the reset answered %d", w.Code)
	}
	if cur, err := store.TOTP("/live"); err != nil || cur != nil {
		t.Errorf("the source user's TOTP is still on: %v, %v", cur, err)
	}
	f.signIn(t, "source", "source-pw", "/live")

	source := f.signIn(t, "other", "source-pw", "/other")
	if w := f.serve(t, http.MethodPost, ResetTwoStepPath+"?mount=/other", url.Values{"confirm": {"yes"}}, source); w.Code != http.StatusForbidden {
		t.Errorf("a source user reset TOTP: %d", w.Code)
	}
}

func TestSetUpRefusesAWrongCode(t *testing.T) {
	f := newFixture(t, true)
	store := f.withState(t, false)
	cookie := f.signIn(t, "admin", "admin-pw", "")
	f.serve(t, http.MethodGet, TOTPPath, nil, cookie)
	w := f.serve(t, http.MethodPost, TOTPOnPath, url.Values{"code": {"12345"}, "password": {"admin-pw"}}, cookie)
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "The code does not match the key.") {
		t.Errorf("a wrong code answered %d", w.Code)
	}
	checkAccessible(t, "setup, wrong code", w.Body.String())
	if cur, err := store.TOTP(state.AdminRole); err != nil || cur != nil {
		t.Errorf("TOTP was turned on with a wrong code: %v, %v", cur, err)
	}
	// Without having seen the setup page, there is no key to confirm.
	other := f.signIn(t, "source", "source-pw", "/live")
	if w := f.serve(t, http.MethodPost, TOTPOnPath, url.Values{"code": {"123456"}}, other); w.Code != http.StatusConflict {
		t.Errorf("confirming an unseen key answered %d", w.Code)
	}
}

func TestTOTPWithoutStateDirectory(t *testing.T) {
	f := newFixture(t, true)
	cookie := f.signIn(t, "admin", "admin-pw", "")
	w := f.serve(t, http.MethodGet, TOTPPath, nil, cookie)
	if !strings.Contains(html.UnescapeString(w.Body.String()), "set server.state_dir in the configuration") {
		t.Errorf("the page does not explain what is missing:\n%s", w.Body)
	}
	checkAccessible(t, "no state", w.Body.String())
	if w := f.serve(t, http.MethodPost, TOTPOnPath, url.Values{"code": {"123456"}}, cookie); w.Code != http.StatusConflict {
		t.Errorf("turning on without a state directory answered %d", w.Code)
	}
	if page := f.serve(t, http.MethodGet, "/admin/mount?mount=/live", nil, cookie); strings.Contains(page.Body.String(), "authenticator app") {
		t.Error("the mount page mentions TOTP without a state directory")
	}
}

func TestGroupKeyAndAccountName(t *testing.T) {
	if got := groupKey("ABCDEFGHIJ"); got != "ABCD EFGH IJ" {
		t.Errorf("groupKey = %q", got)
	}
	f := newFixture(t, true)
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://radio.example.net:8000/admin/sign-in", nil)
	r.RemoteAddr = f.remote
	admin, refused := f.svc.SignIn(r, nil, "admin", "admin-pw")
	if refused != nil {
		t.Fatal(refused.Message)
	}
	source, refused := f.svc.SignIn(r, f.svc.Mount("/live"), "source", "source-pw")
	if refused != nil {
		t.Fatal(refused.Message)
	}
	for _, tc := range []struct {
		host, admin, source string
	}{
		{"radio.example.net:8000", "admin at radio.example.net:8000", "source /live at radio.example.net:8000"},
		{"evil/host", "admin", "source /live"},
		{strings.Repeat("a", 300), "admin", "source /live"},
	} {
		r.Host = tc.host
		if got := accountName(admin, r); got != tc.admin {
			t.Errorf("accountName of the administrator with host %q = %q, want %q", tc.host, got, tc.admin)
		}
		if got := accountName(source, r); got != tc.source {
			t.Errorf("accountName of a source user with host %q = %q, want %q", tc.host, got, tc.source)
		}
	}
}

func TestWrongCodesFeedTheAddressBackoff(t *testing.T) {
	f := newFixture(t, true)
	f.withState(t, false)
	f.enroll(t, f.signIn(t, "admin", "admin-pw", ""))
	pending := f.startSignIn(t, "admin", "admin-pw", "")
	for i := range lockAfter {
		w := f.serve(t, http.MethodPost, CodePath, url.Values{"code": {"000000"}}, pending)
		if w.Code == http.StatusTooManyRequests {
			if !strings.Contains(w.Body.String(), "Too many wrong passwords or codes came from this address") {
				t.Errorf("the backoff page says:\n%s", w.Body)
			}
			return
		}
		if i == lockAfter-1 {
			t.Errorf("%d wrong codes from one address were all checked", lockAfter)
		}
	}
}

// TestTOTPOnAsksForThePassword checks that a session that is not setting
// a second step up must give its password again to turn TOTP on, so
// that someone who took it over cannot lock the owner out.
func TestTOTPOnAsksForThePassword(t *testing.T) {
	f := newFixture(t, true)
	store := f.withState(t, false)
	cookie := f.signIn(t, "admin", "admin-pw", "")
	w := f.serve(t, http.MethodGet, TOTPPath, nil, cookie)
	if !strings.Contains(w.Body.String(), `id="on-password"`) {
		t.Error("the setup page does not ask for the password")
	}
	m := reKey.FindStringSubmatch(w.Body.String())
	if m == nil {
		t.Fatalf("the setup page has no key:\n%s", w.Body)
	}
	secret, err := auth.DecodeTOTPSecret(strings.ReplaceAll(m[1], " ", ""))
	if err != nil {
		t.Fatal(err)
	}
	for _, password := range []string{"", "wrong"} {
		w = f.serve(t, http.MethodPost, TOTPOnPath, url.Values{"code": {f.code(secret, 0)}, "password": {password}}, cookie)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("turning TOTP on with the password %q answered %d, want 401", password, w.Code)
		}
	}
	if cur, err := store.TOTP(state.AdminRole); err != nil || cur != nil {
		t.Errorf("TOTP was turned on without the password: %v, %v", cur, err)
	}
}

// checkFormError checks that page says in its title and at its field, the
// one with the ID field alone, that a form was refused, and that the
// script puts the focus on the reason.
func checkFormError(t *testing.T, page, field string) {
	t.Helper()
	if !strings.Contains(page, "<title>Not done: ") || !regexp.MustCompile(`<p class="notice error" id="[a-z]+-error" data-notice>`).MatchString(page) {
		t.Errorf("the page does not say in its title and in a notice that the form was refused:\n%s", page)
	}
	invalid := regexp.MustCompile(`<input id="([^"]+)"[^>]* aria-invalid="true"`).FindAllStringSubmatch(page, -1)
	if len(invalid) != 1 || invalid[0][1] != field {
		t.Errorf("the fields marked invalid are %v, want only %s", invalid, field)
	}
}
