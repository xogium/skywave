// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/keys"
	"github.com/xogium/skywave/internal/keys/keytest"
	"github.com/xogium/skywave/internal/state"
)

const keyOrigin = "https://radio.example.com"

// withKeys gives the fixture a state store and a relying party at
// keyOrigin.
func (f *fixture) withKeys(t *testing.T, requireTwoStep bool) *state.Store {
	t.Helper()
	store := f.withState(t, requireTwoStep)
	rp, err := keys.New(keyOrigin, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.h.SetState(store, requireTwoStep, rp)
	return store
}

// postJSON posts v as JSON to target and decodes the answer.
func (f *fixture) postJSON(t *testing.T, target string, v any, cookie *http.Cookie) (*httptest.ResponseRecorder, keyAnswer) {
	t.Helper()
	body, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	w := f.serveBody(t, http.MethodPost, target, body, "application/json", cookie)
	var a keyAnswer
	if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil {
		t.Fatalf("%s answered %d with no JSON: %v\n%s", target, w.Code, err, w.Body)
	}
	return w, a
}

// addKey adds a key from a for the session cookie names, and returns
// the answer to the last request.
func (f *fixture) addKey(t *testing.T, a *keytest.Authenticator, cookie *http.Cookie, password, name string, passkey bool) (*httptest.ResponseRecorder, keyAnswer) {
	t.Helper()
	w, begin := f.postJSON(t, KeyBeginPath, map[string]any{"password": password, "passkey": passkey}, cookie)
	if w.Code != http.StatusOK {
		return w, begin
	}
	return f.postJSON(t, KeyAddPath, map[string]any{"ceremony": begin.Ceremony, "name": name, "credential": json.RawMessage(a.Create(begin.Options, keyOrigin))}, cookie)
}

func TestAddAndUseASecurityKey(t *testing.T) {
	f := newFixture(t, true)
	store := f.withKeys(t, false)
	cookie := f.signIn(t, "admin", "admin-pw", "")
	a := keytest.New(t, false)

	if page := f.serve(t, http.MethodGet, KeysPath, nil, cookie); page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "You have no security keys or passkeys.") || !strings.Contains(page.Body.String(), keyOrigin) {
		t.Fatalf("the keys page answered %d:\n%s", page.Code, page.Body)
	}
	// The password is asked again.
	if w, ans := f.addKey(t, a, cookie, "wrong", "Blue key", false); w.Code != http.StatusUnauthorized || ans.Error == "" {
		t.Errorf("a wrong password let a key be added: %d %+v", w.Code, ans)
	}
	f.clock.add(5 * 60e9) // Let the address backoff pass.
	w, ans := f.addKey(t, a, cookie, "admin-pw", "Blue key", false)
	if w.Code != http.StatusOK || ans.Next != KeysPath {
		t.Fatalf("adding a key answered %d %+v", w.Code, ans)
	}
	k, err := store.Keys(state.AdminRole)
	if err != nil || k == nil || len(k.Keys) != 1 || k.Keys[0].Name != "Blue key" || k.Keys[0].Passkey {
		t.Fatalf("the stored keys are %+v, %v", k, err)
	}
	if page := f.serve(t, http.MethodGet, KeysPath, nil, cookie); !strings.Contains(page.Body.String(), "The security key Blue key was added.") || !strings.Contains(page.Body.String(), "Remove Blue key") {
		t.Errorf("the keys page does not show the new key:\n%s", page.Body)
	}

	// Signing in now asks for a second step, offered as the key only.
	f.clock.add(5 * 60e9)
	step := f.signIn(t, "admin", "admin-pw", "")
	if w := f.serve(t, http.MethodGet, IndexPath, nil, step); w.Code != http.StatusSeeOther || w.Header().Get("Location") != CodePath {
		t.Fatalf("a session waiting for its key opened the overview: %d", w.Code)
	}
	page := f.serve(t, http.MethodGet, CodePath, nil, step)
	if !strings.Contains(page.Body.String(), "Use my security key") || strings.Contains(page.Body.String(), `name="code"`) || !strings.Contains(page.Body.String(), ScriptPath) {
		t.Errorf("the second step page does not offer the key alone:\n%s", page.Body)
	}
	// A code is not a way around the key.
	if w := f.serve(t, http.MethodPost, CodePath, url.Values{"code": {"123456"}}, step); w.Code != http.StatusConflict || sessionCookie(w) != nil {
		t.Errorf("a code was taken for an account with keys only: %d", w.Code)
	}
	w, begin := f.postJSON(t, KeyStepBeginPath, map[string]any{}, step)
	if w.Code != http.StatusOK {
		t.Fatalf("starting the key step answered %d %+v", w.Code, begin)
	}
	w, done := f.postJSON(t, KeyStepPath, map[string]any{"ceremony": begin.Ceremony, "credential": json.RawMessage(a.Get(begin.Options, keyOrigin, "radio.example.com", false))}, step)
	if w.Code != http.StatusOK || done.Next != IndexPath || sessionCookie(w) == nil {
		t.Fatalf("the key step answered %d %+v", w.Code, done)
	}
	signedIn := sessionCookie(w)
	if w := f.serve(t, http.MethodGet, IndexPath, nil, signedIn); w.Code != http.StatusOK {
		t.Errorf("the key did not sign in: %d", w.Code)
	}
	if w := f.serve(t, http.MethodGet, IndexPath, nil, step); w.Code == http.StatusOK {
		t.Error("the session from before the key still works")
	}
	if k, err := store.Keys(state.AdminRole); err != nil || k.Keys[0].SignCount != 1 || k.Keys[0].LastUsed.IsZero() {
		t.Errorf("the key's use was not stored: %+v, %v", k, err)
	}
	// The same ceremony cannot be used twice.
	if w, _ := f.postJSON(t, KeyStepPath, map[string]any{"ceremony": begin.Ceremony, "credential": json.RawMessage(a.Get(begin.Options, keyOrigin, "radio.example.com", false))}, step); w.Code == http.StatusOK {
		t.Error("a ceremony was used twice")
	}

	// A security key for the second step does not sign in alone.
	w, pk := f.postJSON(t, PasskeyBeginPath, map[string]any{}, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("starting a passkey sign-in answered %d", w.Code)
	}
	if w, _ := f.postJSON(t, PasskeyPath, map[string]any{"ceremony": pk.Ceremony, "credential": json.RawMessage(a.Get(pk.Options, keyOrigin, "radio.example.com", true))}, nil); w.Code != http.StatusUnauthorized || sessionCookie(w) != nil {
		t.Errorf("a second-step key signed in alone: %d", w.Code)
	}

	// Removing it asks first, once the key is confirmed.
	id := k.Keys[0].ID
	if w, ans := f.confirmKey(t, a, signedIn); w.Code != http.StatusOK {
		t.Fatalf("confirming the key answered %d %+v", w.Code, ans)
	}
	if w := f.serve(t, http.MethodPost, KeyRemovePath, url.Values{"id": {id}}, signedIn); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Remove the key Blue key?") {
		t.Fatalf("removing did not ask first: %d", w.Code)
	}
	w = f.serve(t, http.MethodPost, KeyRemovePath, url.Values{"id": {id}, "confirm": {"yes"}, "password": {"wrong"}}, signedIn)
	checkFormError(t, w.Body.String(), "password")
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "The user name or password is wrong.") || !strings.Contains(w.Body.String(), `name="password"`) {
		t.Errorf("removing with a wrong password answered %d:\n%s", w.Code, w.Body)
	}
	if k, err := store.Keys(state.AdminRole); err != nil || k == nil {
		t.Fatalf("the key was removed without the password: %v", err)
	}
	if w := f.serve(t, http.MethodPost, KeyRemovePath, url.Values{"id": {id}, "confirm": {"yes"}, "password": {"admin-pw"}}, signedIn); w.Code != http.StatusSeeOther {
		t.Fatalf("removing answered %d", w.Code)
	}
	if k, err := store.Keys(state.AdminRole); err != nil || k != nil {
		t.Errorf("the key was not removed: %+v, %v", k, err)
	}
}

// TestKeyThatCannotBeUsed takes server.public_url away from an account
// whose only second step is a key. The password must not be enough, and
// the page must say why nothing can be done there.
func TestKeyThatCannotBeUsed(t *testing.T) {
	f := newFixture(t, true)
	store := f.withKeys(t, false)
	if w, ans := f.addKey(t, keytest.New(t, false), f.signIn(t, "admin", "admin-pw", ""), "admin-pw", "Blue key", false); w.Code != http.StatusOK {
		t.Fatalf("adding a key answered %d %+v", w.Code, ans)
	}
	f.h.SetState(store, false, nil)

	step := f.signIn(t, "admin", "admin-pw", "")
	if w := f.serve(t, http.MethodGet, IndexPath, nil, step); w.Code != http.StatusSeeOther || w.Header().Get("Location") != CodePath {
		t.Fatalf("the password alone opened the overview: %d", w.Code)
	}
	page := f.serve(t, http.MethodGet, CodePath, nil, step)
	checkAccessible(t, "code", page.Body.String())
	for _, want := range []string{"server.public_url", "skywave reset-two-step"} {
		if !strings.Contains(page.Body.String(), want) {
			t.Errorf("the second step page does not name %s:\n%s", want, page.Body)
		}
	}
	if strings.Contains(page.Body.String(), `name="code"`) || strings.Contains(page.Body.String(), "Use my security key") {
		t.Errorf("the second step page offers what cannot work:\n%s", page.Body)
	}
	if w := f.serve(t, http.MethodPost, CodePath, url.Values{"code": {"123456"}}, step); w.Code != http.StatusConflict || sessionCookie(w) != nil || !strings.Contains(w.Body.String(), "skywave reset-two-step") {
		t.Errorf("a code for an account with keys only answered %d:\n%s", w.Code, w.Body)
	}
	if !strings.Contains(f.logs.String(), "SW-WEB-KEYS-UNUSABLE") {
		t.Errorf("the sign-in that cannot be finished was not logged:\n%s", f.logs)
	}

	// Once the address is back, the same sign-in goes on with the key.
	rp, err := keys.New(keyOrigin, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.h.SetState(store, false, rp)
	if page := f.serve(t, http.MethodGet, CodePath, nil, step); !strings.Contains(page.Body.String(), "Use my security key") {
		t.Errorf("the key is not offered again:\n%s", page.Body)
	}
}

func TestPasskeySignsInAlone(t *testing.T) {
	f := newFixture(t, true)
	store := f.withKeys(t, false)
	a := keytest.New(t, true)
	if w, ans := f.addKey(t, a, f.signIn(t, "source", "source-pw", "/live"), "source-pw", "Phone", true); w.Code != http.StatusOK {
		t.Fatalf("adding a passkey answered %d %+v", w.Code, ans)
	}
	if page := f.serve(t, http.MethodGet, SignInPath, nil, nil); !strings.Contains(page.Body.String(), "Sign in with a passkey") || !strings.Contains(page.Body.String(), ScriptPath) {
		t.Errorf("the sign-in page offers no passkey:\n%s", page.Body)
	}
	w, begin := f.postJSON(t, PasskeyBeginPath, map[string]any{}, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("starting a passkey sign-in answered %d", w.Code)
	}
	w, done := f.postJSON(t, PasskeyPath, map[string]any{"ceremony": begin.Ceremony, "next": "/admin/mount?mount=/live", "credential": json.RawMessage(a.Get(begin.Options, keyOrigin, "radio.example.com", true))}, nil)
	if w.Code != http.StatusOK || done.Next != "/admin/mount?mount=/live" || sessionCookie(w) == nil {
		t.Fatalf("the passkey sign-in answered %d %+v", w.Code, done)
	}
	if page := f.serve(t, http.MethodGet, "/admin/mount?mount=/live", nil, sessionCookie(w)); page.Code != http.StatusOK {
		t.Errorf("the passkey did not sign the source user in: %d", page.Code)
	}
	// An address off the site is not followed.
	w, begin = f.postJSON(t, PasskeyBeginPath, map[string]any{}, nil)
	if w.Code != http.StatusOK {
		t.Fatal(w.Code)
	}
	if _, done := f.postJSON(t, PasskeyPath, map[string]any{"ceremony": begin.Ceremony, "next": "//evil.example.net/", "credential": json.RawMessage(a.Get(begin.Options, keyOrigin, "radio.example.com", true))}, nil); done.Next != IndexPath {
		t.Errorf("a passkey sign-in went to %q", done.Next)
	}

	// After the administrator turns the second step off, the passkey
	// no longer signs in.
	admin := f.signIn(t, "admin", "admin-pw", "")
	if w := f.serve(t, http.MethodPost, ResetTwoStepPath+"?mount=/live", url.Values{"confirm": {"yes"}, "password": {"admin-pw"}}, admin); w.Code != http.StatusSeeOther {
		t.Fatalf("the reset answered %d", w.Code)
	}
	if k, err := store.Keys("/live"); err != nil || k != nil {
		t.Errorf("the reset left keys: %+v, %v", k, err)
	}
	w, begin = f.postJSON(t, PasskeyBeginPath, map[string]any{}, nil)
	if w.Code != http.StatusOK {
		t.Fatal(w.Code)
	}
	if w, _ := f.postJSON(t, PasskeyPath, map[string]any{"ceremony": begin.Ceremony, "credential": json.RawMessage(a.Get(begin.Options, keyOrigin, "radio.example.com", true))}, nil); w.Code != http.StatusUnauthorized {
		t.Errorf("a removed passkey answered %d", w.Code)
	}
}

// TestForgedPasskeyAnswersDoNotLock checks that passkey answers that
// fail their checks, which anyone who knows a passkey's IDs can send,
// do not count toward the lock of the account they name.
func TestForgedPasskeyAnswersDoNotLock(t *testing.T) {
	f := newFixture(t, true)
	f.withKeys(t, false)
	a := keytest.New(t, true)
	if w, ans := f.addKey(t, a, f.signIn(t, "source", "source-pw", "/live"), "source-pw", "Phone", true); w.Code != http.StatusOK {
		t.Fatalf("adding a passkey answered %d %+v", w.Code, ans)
	}
	// Each from an address of its own, so that no backoff stops them.
	for i := range 2 * lockAfter {
		f.remote = "[2001:db8:" + strconv.Itoa(i+1) + "::1]:4000"
		w, begin := f.postJSON(t, PasskeyBeginPath, map[string]any{}, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("starting passkey sign-in %d answered %d", i+1, w.Code)
		}
		w, _ = f.postJSON(t, PasskeyPath, map[string]any{"ceremony": begin.Ceremony, "credential": json.RawMessage(a.Get(begin.Options, "https://evil.example.net", "radio.example.com", true))}, nil)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("forged answer %d answered %d", i+1, w.Code)
		}
	}
	if d := f.h.locks.locked("/live", f.clock.now()); d != 0 {
		t.Errorf("forged passkey answers locked the account for %v", d)
	}
}

// TestPasskeyWithABrokenStateFile checks that a passkey that cannot be
// looked up, because the state file cannot be read, is not taken for a
// wrong one, which would count toward the address's backoff.
func TestPasskeyWithABrokenStateFile(t *testing.T) {
	f := newFixture(t, true)
	store := f.withKeys(t, false)
	a := keytest.New(t, true)
	if w, ans := f.addKey(t, a, f.signIn(t, "admin", "admin-pw", ""), "admin-pw", "Phone", true); w.Code != http.StatusOK {
		t.Fatalf("adding a passkey answered %d %+v", w.Code, ans)
	}
	_, begin := f.postJSON(t, PasskeyBeginPath, map[string]any{}, nil)
	if err := os.WriteFile(store.Path(), []byte("not JSON"), 0o600); err != nil {
		t.Fatal(err)
	}
	w, ans := f.postJSON(t, PasskeyPath, map[string]any{"ceremony": begin.Ceremony, "credential": json.RawMessage(a.Get(begin.Options, keyOrigin, "radio.example.com", true))}, nil)
	if w.Code != http.StatusInternalServerError || !strings.Contains(ans.Error, "could not be read") {
		t.Errorf("a passkey with a broken state file answered %d %+v, want 500", w.Code, ans)
	}
	if logs := f.logs.String(); !strings.Contains(logs, "SW-STATE-FAILED") || strings.Contains(logs, "SW-WEB-KEY-FAILED") {
		t.Errorf("the broken state file was not logged as one:\n%s", logs)
	}
}

func TestRequireTwoStepAcceptsAKey(t *testing.T) {
	f := newFixture(t, true)
	store := f.withKeys(t, true)
	setUp := f.signIn(t, "admin", "admin-pw", "")
	if page := f.serve(t, http.MethodGet, KeysPath, nil, setUp); page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "Add a security key or passkey") || strings.Contains(page.Body.String(), `id="key-password"`) {
		t.Fatalf("the keys page during setup answered %d:\n%s", page.Code, page.Body)
	}
	a := keytest.New(t, true)
	w, ans := f.addKey(t, a, setUp, "", "Phone", true)
	if w.Code != http.StatusOK || ans.Next != IndexPath || sessionCookie(w) == nil {
		t.Fatalf("adding a key during setup answered %d %+v", w.Code, ans)
	}
	signedIn := sessionCookie(w)
	if w := f.serve(t, http.MethodGet, IndexPath, nil, signedIn); w.Code != http.StatusOK {
		t.Errorf("the session after setup does not open the overview: %d", w.Code)
	}
	// The only second step cannot be removed.
	k, err := store.Keys(state.AdminRole)
	if err != nil || k == nil {
		t.Fatal(err)
	}
	if page := f.serve(t, http.MethodGet, KeysPath, nil, signedIn); !strings.Contains(page.Body.String(), "This key stays while it is your only second step") {
		t.Errorf("the keys page does not say the key stays:\n%s", page.Body)
	}
	if w := f.serve(t, http.MethodPost, KeyRemovePath, url.Values{"id": {k.Keys[0].ID}, "confirm": {"yes"}, "password": {"admin-pw"}}, signedIn); w.Code != http.StatusSeeOther {
		t.Fatal(w.Code)
	}
	if k, err := store.Keys(state.AdminRole); err != nil || k == nil {
		t.Errorf("the only second step was removed: %v", err)
	}
}

func TestKeyRequestsAreChecked(t *testing.T) {
	f := newFixture(t, true)
	f.withState(t, false)
	cookie := f.signIn(t, "admin", "admin-pw", "")
	// Without a relying party, keys are not offered.
	if page := f.serve(t, http.MethodGet, KeysPath, nil, cookie); !strings.Contains(page.Body.String(), "set server.public_url") {
		t.Errorf("the keys page does not say why keys are unavailable:\n%s", page.Body)
	}
	if page := f.serve(t, http.MethodGet, SignInPath, nil, nil); strings.Contains(page.Body.String(), "passkey") {
		t.Error("the sign-in page offers passkeys without a relying party")
	}
	if w, _ := f.postJSON(t, PasskeyBeginPath, map[string]any{}, nil); w.Code != http.StatusConflict {
		t.Errorf("a passkey sign-in started without a relying party: %d", w.Code)
	}
	f.withKeys(t, false)
	// A form, which another site could send, is refused.
	if w := f.serve(t, http.MethodPost, KeyBeginPath, url.Values{"password": {"admin-pw"}}, cookie); w.Code != http.StatusUnsupportedMediaType {
		t.Errorf("a form started a key registration: %d", w.Code)
	}
	if w := f.serveBody(t, http.MethodPost, KeyBeginPath, []byte(`{"password":"admin-pw","extra":1}`), "application/json", cookie); w.Code != http.StatusBadRequest {
		t.Errorf("unknown fields were accepted: %d", w.Code)
	}
	if w := f.serveBody(t, http.MethodGet, KeyBeginPath, nil, "", cookie); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET answered %d", w.Code)
	}
	// Without a session, nothing starts.
	if w, _ := f.postJSON(t, KeyBeginPath, map[string]any{"password": "admin-pw"}, nil); w.Code != http.StatusUnauthorized {
		t.Errorf("a registration started without a session: %d", w.Code)
	}
	if w, _ := f.postJSON(t, KeyStepBeginPath, map[string]any{}, cookie); w.Code != http.StatusUnauthorized {
		t.Errorf("a signed-in session started a second step: %d", w.Code)
	}
	// A ceremony belongs to the session that started it.
	_, begin := f.postJSON(t, KeyBeginPath, map[string]any{"password": "admin-pw"}, cookie)
	other := f.signIn(t, "source", "source-pw", "/live")
	a := keytest.New(t, false)
	if w, _ := f.postJSON(t, KeyAddPath, map[string]any{"ceremony": begin.Ceremony, "name": "Key", "credential": json.RawMessage(a.Create(begin.Options, keyOrigin))}, other); w.Code != http.StatusConflict {
		t.Errorf("another session finished the ceremony: %d", w.Code)
	}
	// A key with a bad name is refused.
	_, begin = f.postJSON(t, KeyBeginPath, map[string]any{"password": "admin-pw"}, cookie)
	if w, ans := f.postJSON(t, KeyAddPath, map[string]any{"ceremony": begin.Ceremony, "name": "a\nb", "credential": json.RawMessage(a.Create(begin.Options, keyOrigin))}, cookie); w.Code != http.StatusUnprocessableEntity || !strings.Contains(ans.Error, "name") {
		t.Errorf("a bad name answered %d %+v", w.Code, ans)
	}
	// An expired ceremony is refused.
	_, begin = f.postJSON(t, KeyBeginPath, map[string]any{"password": "admin-pw"}, cookie)
	f.clock.add(ceremonyLifetime)
	if w, _ := f.postJSON(t, KeyAddPath, map[string]any{"ceremony": begin.Ceremony, "name": "Key", "credential": json.RawMessage(a.Create(begin.Options, keyOrigin))}, cookie); w.Code != http.StatusConflict {
		t.Errorf("an expired ceremony answered %d", w.Code)
	}
}

func TestCeremoniesAreBounded(t *testing.T) {
	clk := &clock{t: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
	c := newCeremonies(clk.now)
	first, err := c.start(&pending{purpose: purposePasskey})
	if err != nil {
		t.Fatal(err)
	}
	clk.add(time.Second)
	for range maxCeremonies {
		if _, err := c.start(&pending{purpose: purposePasskey}); err != nil {
			t.Fatal(err)
		}
	}
	if len(c.m) > maxCeremonies {
		t.Errorf("%d ceremonies are kept", len(c.m))
	}
	if _, ok := c.take(first, purposePasskey, [32]byte{}); ok {
		t.Error("the oldest ceremony was kept past the limit")
	}
}

// TestCeremoniesKeptApart checks that passkey sign-ins, which anyone
// may start, never drop a session's ceremony however many are started,
// and that one address's passkey sign-ins drop only its own.
func TestCeremoniesKeptApart(t *testing.T) {
	clk := &clock{t: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
	c := newCeremonies(clk.now)
	owner := [32]byte{1}
	step, err := c.start(&pending{purpose: purposeSecondStep, owner: owner, account: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	other := netip.MustParsePrefix("198.51.100.7/32")
	otherID, err := c.start(&pending{purpose: purposePasskey, group: other})
	if err != nil {
		t.Fatal(err)
	}
	attacker := netip.MustParsePrefix("192.0.2.1/32")
	var firstOwn string
	for i := range 2 * maxCeremonies {
		clk.add(time.Millisecond)
		id, err := c.start(&pending{purpose: purposePasskey, group: attacker})
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			firstOwn = id
		}
	}
	if n := c.groups[attacker]; n != maxPasskeysPerAddress {
		t.Errorf("one address holds %d passkey sign-ins, want %d", n, maxPasskeysPerAddress)
	}
	if _, ok := c.take(firstOwn, purposePasskey, [32]byte{}); ok {
		t.Error("the address's oldest passkey sign-in was kept past its limit")
	}
	if _, ok := c.take(otherID, purposePasskey, [32]byte{}); !ok {
		t.Error("another address's passkey sign-in was dropped")
	}
	if _, ok := c.take(step, purposeSecondStep, owner); !ok {
		t.Error("a session's ceremony was dropped by passkey sign-ins")
	}
	if len(c.m) != c.owned+c.anonymous || c.owned != 0 {
		t.Errorf("%d ceremonies kept, counted as %d of sessions and %d passkey sign-ins", len(c.m), c.owned, c.anonymous)
	}
}

// FuzzPasskeyRequest sends arbitrary bodies to the passkey sign-in,
// which anyone may reach; none may panic or sign in.
func FuzzPasskeyRequest(f *testing.F) {
	f.Add([]byte(`{}`))
	f.Add([]byte(`{"ceremony":"x","next":"/admin/","credential":{"id":"AQID","rawId":"AQID","type":"public-key","response":{"clientDataJSON":"e30","authenticatorData":"AA","signature":"AA","userHandle":"AA"}}}`))
	f.Add([]byte(`{"credential":null}`))
	f.Fuzz(func(t *testing.T, body []byte) {
		fx := newFixture(t, true)
		fx.withKeys(t, false)
		_, begin := fx.postJSON(t, PasskeyBeginPath, map[string]any{}, nil)
		var req map[string]any
		if json.Unmarshal(body, &req) == nil && req != nil {
			req["ceremony"] = begin.Ceremony
			if b, err := json.Marshal(req); err == nil {
				body = b
			}
		}
		w := fx.serveBody(t, http.MethodPost, PasskeyPath, body, "application/json", nil)
		if w.Code == http.StatusOK || sessionCookie(w) != nil {
			t.Fatalf("an arbitrary body signed in: %d", w.Code)
		}
	})
}

// TestPasskeyAddedAgainReplacesTheOldOne checks that an account keeps
// its user handle when its last key is removed, or when its first one
// was never finished. An authenticator keeps one passkey for each
// handle, so the new passkey then takes the place of the old one, rather
// than stand beside it under the same name.
func TestPasskeyAddedAgainReplacesTheOldOne(t *testing.T) {
	f := newFixture(t, true)
	store := f.withKeys(t, false)
	admin := f.signIn(t, "admin", "admin-pw", "")

	unfinished := keytest.New(t, true)
	w, begin := f.postJSON(t, KeyBeginPath, map[string]any{"password": "admin-pw", "passkey": true}, admin)
	if w.Code != http.StatusOK {
		t.Fatalf("starting to add a passkey answered %d", w.Code)
	}
	unfinished.Create(begin.Options, keyOrigin)

	old := keytest.New(t, true)
	if w, ans := f.addKey(t, old, admin, "admin-pw", "Laptop", true); w.Code != http.StatusOK {
		t.Fatalf("adding a passkey answered %d %+v", w.Code, ans)
	}
	if !bytes.Equal(old.UserID, unfinished.UserID) {
		t.Error("the passkey added after an unfinished one has another user handle")
	}
	k, err := store.Keys(state.AdminRole)
	if err != nil || k == nil {
		t.Fatalf("the passkey is not stored: %v", err)
	}
	if w, ans := f.confirmKey(t, old, admin); w.Code != http.StatusOK {
		t.Fatalf("confirming the passkey answered %d %+v", w.Code, ans)
	}
	if w := f.serve(t, http.MethodPost, KeyRemovePath, url.Values{"id": {k.Keys[0].ID}, "confirm": {"yes"}, "password": {"admin-pw"}}, admin); w.Code != http.StatusSeeOther {
		t.Fatalf("removing the passkey answered %d", w.Code)
	}
	if k, err := store.Keys(state.AdminRole); err != nil || k != nil {
		t.Errorf("after removing the last key, the account has %+v, %v", k, err)
	}
	again := keytest.New(t, true)
	if w, ans := f.addKey(t, again, admin, "admin-pw", "Laptop", true); w.Code != http.StatusOK {
		t.Fatalf("adding a passkey again answered %d %+v", w.Code, ans)
	}
	if !bytes.Equal(again.UserID, old.UserID) {
		t.Error("the passkey added again has another user handle")
	}

	// An authenticator may still offer the old one. It is refused with
	// the reason, and does not count toward the account's lock.
	w, begin = f.postJSON(t, PasskeyBeginPath, map[string]any{}, nil)
	if w.Code != http.StatusOK {
		t.Fatal(w.Code)
	}
	w, ans := f.postJSON(t, PasskeyPath, map[string]any{"ceremony": begin.Ceremony, "credential": json.RawMessage(old.Get(begin.Options, keyOrigin, "radio.example.com", true))}, nil)
	if w.Code != http.StatusUnauthorized || !strings.Contains(ans.Error, "not registered here any more") {
		t.Errorf("a removed passkey answered %d %+v", w.Code, ans)
	}
	if !strings.Contains(f.logs.String(), "no account has this passkey: it was removed") || strings.Contains(f.logs.String(), "while signing in") {
		t.Errorf("the log does not say why the passkey was refused:\n%s", f.logs)
	}
	w, begin = f.postJSON(t, PasskeyBeginPath, map[string]any{}, nil)
	if w.Code != http.StatusOK {
		t.Fatal(w.Code)
	}
	if w, ans := f.postJSON(t, PasskeyPath, map[string]any{"ceremony": begin.Ceremony, "credential": json.RawMessage(again.Get(begin.Options, keyOrigin, "radio.example.com", true))}, nil); w.Code != http.StatusOK {
		t.Errorf("the passkey added again answered %d %+v", w.Code, ans)
	}
}

// TestSecondStepEndsOtherSessions checks that adding a second step ends
// the sessions its account has elsewhere, which were opened without it,
// and those of no other account.
func TestSecondStepEndsOtherSessions(t *testing.T) {
	for _, step := range []string{"TOTP", "key"} {
		t.Run(step, func(t *testing.T) {
			f := newFixture(t, true)
			f.withKeys(t, false)
			older, owner := f.signIn(t, "admin", "admin-pw", ""), f.signIn(t, "admin", "admin-pw", "")
			source := f.signIn(t, "source", "source-pw", "/live")
			if step == "TOTP" {
				f.enroll(t, owner)
			} else if w, ans := f.addKey(t, keytest.New(t, false), owner, "admin-pw", "Blue key", false); w.Code != http.StatusOK {
				t.Fatalf("adding a key answered %d %+v", w.Code, ans)
			}
			if w := f.serve(t, http.MethodGet, IndexPath, nil, older); w.Code != http.StatusSeeOther {
				t.Errorf("the older session opened the overview: %d", w.Code)
			}
			if w, _ := f.postJSON(t, KeyBeginPath, map[string]any{"password": "admin-pw", "passkey": true}, older); w.Code != http.StatusUnauthorized {
				t.Errorf("the older session could start adding a passkey: %d", w.Code)
			}
			page := f.serve(t, http.MethodGet, KeysPath, nil, owner)
			if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "This account was signed out everywhere else.") {
				t.Errorf("the session that added the step shows, with status %d:\n%s", page.Code, page.Body)
			}
			if w := f.serve(t, http.MethodGet, "/admin/mount?mount=/live", nil, source); w.Code != http.StatusOK {
				t.Errorf("another account was signed out: %d", w.Code)
			}
		})
	}
}

// TestSetUpElsewhere checks that a session that must set a second step
// up cannot add one to an account that got one since its password was
// given, as when both passwords were given before the step was stored.
func TestSetUpElsewhere(t *testing.T) {
	f := newFixture(t, true)
	store := f.withKeys(t, true)
	k, err := store.KeysForAdding(state.AdminRole, keys.NewUserID)
	if err != nil {
		t.Fatal(err)
	}
	add := func() {
		t.Helper()
		err := store.UpdateKeys(state.AdminRole, func(*state.Keys) (*state.Keys, bool, error) {
			return &state.Keys{UserID: k.UserID, Keys: []state.Key{{ID: "AAAA", Name: "Owner's key", PublicKey: "AAAA", Added: f.clock.now()}}}, true, nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	remove := func() {
		t.Helper()
		if _, _, err := store.ResetTwoStep(state.AdminRole); err != nil {
			t.Fatal(err)
		}
	}
	signIn := func() *http.Cookie { return f.signIn(t, "admin", "admin-pw", "") }

	before := signIn()
	add()
	if w, _ := f.postJSON(t, KeyBeginPath, map[string]any{"passkey": true}, before); w.Code != http.StatusConflict {
		t.Errorf("a key could be started: %d", w.Code)
	}
	remove()
	during := signIn()
	a := keytest.New(t, true)
	w, begin := f.postJSON(t, KeyBeginPath, map[string]any{"passkey": true}, during)
	if w.Code != http.StatusOK {
		t.Fatalf("starting a key answered %d %+v", w.Code, begin)
	}
	add()
	if w, _ := f.postJSON(t, KeyAddPath, map[string]any{"ceremony": begin.Ceremony, "name": "Phone", "credential": json.RawMessage(a.Create(begin.Options, keyOrigin))}, during); w.Code != http.StatusConflict || sessionCookie(w) != nil {
		t.Errorf("a key was added and signed in: %d", w.Code)
	}
	remove()
	totp := signIn()
	f.serve(t, http.MethodGet, TOTPPath, nil, totp)
	add()
	if w := f.serve(t, http.MethodPost, TOTPOnPath, url.Values{"code": {"123456"}}, totp); w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), SignInPath) {
		t.Errorf("setting TOTP up answered %d to %q, want the sign-in page", w.Code, w.Header().Get("Location"))
	}
}

// TestAddingAKeyAsksForTheCode checks that a user with TOTP gives a
// code as well as the password to add a key.
func TestAddingAKeyAsksForTheCode(t *testing.T) {
	f := newFixture(t, true)
	f.withKeys(t, false)
	cookie := f.signIn(t, "admin", "admin-pw", "")
	if page := f.serve(t, http.MethodGet, KeysPath, nil, cookie); strings.Contains(page.Body.String(), `name="code"`) {
		t.Error("the form asks for a code without TOTP")
	}
	secret, codes, _ := f.enroll(t, cookie)
	if page := f.serve(t, http.MethodGet, KeysPath, nil, cookie); !strings.Contains(page.Body.String(), `name="code"`) {
		t.Error("the form does not ask for a code")
	}
	f.clock.add(30 * time.Second)
	begin := func(password, code string) int {
		w, _ := f.postJSON(t, KeyBeginPath, map[string]any{"password": password, "code": code, "passkey": true}, cookie)
		return w.Code
	}
	if got := begin("admin-pw", ""); got != http.StatusUnauthorized {
		t.Errorf("without a code, adding a key answered %d", got)
	}
	if got := begin("wrong", f.code(secret, 0)); got != http.StatusUnauthorized {
		t.Errorf("with a wrong password, adding a key answered %d", got)
	}
	f.clock.add(10 * time.Minute) // Let the address backoff pass.
	if got := begin("admin-pw", f.code(secret, 0)); got != http.StatusOK {
		t.Errorf("with the password and the code, adding a key answered %d", got)
	}
	if got := begin("admin-pw", codes[0]); got != http.StatusOK {
		t.Errorf("with a recovery code, adding a key answered %d", got)
	}
	// The failures above were against both the password and the second
	// step, so the successes did not clear them; this one is refused
	// all the same, by the code or by the address backoff.
	if got := begin("admin-pw", f.code(secret, 0)); got != http.StatusUnauthorized && got != http.StatusTooManyRequests {
		t.Errorf("with a code used before, adding a key answered %d", got)
	}
}

// TestKeyUsedKeepsTheHigherCounter checks that a sign-in that read a
// key's counter before another stored a higher one does not store its
// lower one over it.
func TestKeyUsedKeepsTheHigherCounter(t *testing.T) {
	f := newFixture(t, true)
	store := f.withKeys(t, false)
	a := keytest.New(t, true)
	if w, ans := f.addKey(t, a, f.signIn(t, "source", "source-pw", "/live"), "source-pw", "Phone", true); w.Code != http.StatusOK {
		t.Fatalf("adding a passkey answered %d %+v", w.Code, ans)
	}
	ks, err := store.Keys("/live")
	if err != nil || ks == nil || len(ks.Keys) != 1 {
		t.Fatalf("the keys are %+v, %v", ks, err)
	}
	newer, older := ks.Keys[0], ks.Keys[0]
	newer.SignCount, older.SignCount = 10, 5
	for _, k := range []state.Key{newer, older} {
		if err := f.h.keyUsed(store, "/live", k); err != nil {
			t.Fatal(err)
		}
	}
	if ks, err := store.Keys("/live"); err != nil || ks.Keys[0].SignCount != 10 {
		t.Errorf("the stored counter is %d, %v, want 10", ks.Keys[0].SignCount, err)
	}
}

// TestCeremoniesPerAccount checks that one account, starting ceremonies
// from many sessions, drops only its own, never another account's.
func TestCeremoniesPerAccount(t *testing.T) {
	clk := &clock{t: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
	c := newCeremonies(clk.now)
	admin := [32]byte{1}
	register, err := c.start(&pending{purpose: purposeRegister, owner: admin, account: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	var first string
	for i := range 2 * maxCeremonies {
		clk.add(time.Millisecond)
		id, err := c.start(&pending{purpose: purposeRegister, owner: [32]byte{2, byte(i / 256), byte(i)}, account: "source /live"})
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = id
		}
	}
	if c.owned != 1+maxPerAccount {
		t.Errorf("%d ceremonies of sessions are kept, want the administrator's and %d", c.owned, maxPerAccount)
	}
	if _, ok := c.take(first, purposeRegister, [32]byte{2, 0, 0}); ok {
		t.Error("the account's oldest ceremony was kept past its limit")
	}
	if _, ok := c.take(register, purposeRegister, admin); !ok {
		t.Error("another account's ceremonies dropped the administrator's")
	}

	// One session keeps its latest few.
	var ids []string
	for range maxPerSession + 1 {
		clk.add(time.Millisecond)
		id, err := c.start(&pending{purpose: purposeSecondStep, owner: admin, account: "admin"})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if _, ok := c.take(ids[0], purposeSecondStep, admin); ok {
		t.Error("a session's oldest ceremony was kept past its limit")
	}
	if _, ok := c.take(ids[maxPerSession], purposeSecondStep, admin); !ok {
		t.Error("a session's latest ceremony was dropped")
	}
	if _, err := c.start(&pending{purpose: purposeRegister, owner: admin}); err == nil {
		t.Error("a ceremony of a session was kept without its account")
	}
}

// TestRemovedKeyEndsItsSessions checks that a session opened with a
// passkey ends when that key is removed, by its owner or by the
// administrator turning off the account's second step, and that the
// session it was removed from stays.
func TestRemovedKeyEndsItsSessions(t *testing.T) {
	for _, how := range []string{"the owner removes the key", "the administrator turns the second step off"} {
		t.Run(how, func(t *testing.T) {
			f := newFixture(t, true)
			store := f.withKeys(t, false)
			owner := f.signIn(t, "source", "source-pw", "/live")
			a := keytest.New(t, true)
			if w, _ := f.addKey(t, a, owner, "source-pw", "Unknown", true); w.Code != http.StatusOK {
				t.Fatalf("adding the passkey answered %d", w.Code)
			}
			_, pk := f.postJSON(t, PasskeyBeginPath, map[string]any{}, nil)
			w, _ := f.postJSON(t, PasskeyPath, map[string]any{"ceremony": pk.Ceremony, "credential": json.RawMessage(a.Get(pk.Options, keyOrigin, "radio.example.com", true))}, nil)
			opened := sessionCookie(w)
			if w.Code != http.StatusOK || opened == nil {
				t.Fatalf("signing in with the passkey answered %d", w.Code)
			}
			var keeper *http.Cookie
			if how == "the owner removes the key" {
				k, err := store.Keys("/live")
				if err != nil {
					t.Fatal(err)
				}
				keeper = owner
				if w, ans := f.confirmKey(t, a, owner); w.Code != http.StatusOK {
					t.Fatalf("confirming the passkey answered %d %+v", w.Code, ans)
				}
				f.serve(t, http.MethodPost, KeyRemovePath, url.Values{"id": {k.Keys[0].ID}, "confirm": {"yes"}, "password": {"source-pw"}}, owner)
			} else {
				keeper = f.signIn(t, "admin", "admin-pw", "")
				f.serve(t, http.MethodPost, ResetTwoStepPath+"?mount=/live", url.Values{"confirm": {"yes"}, "password": {"admin-pw"}}, keeper)
			}
			if k, err := store.Keys("/live"); err != nil || k != nil {
				t.Fatalf("the key is still there: %v, error %v", k, err)
			}
			if w := f.serve(t, http.MethodGet, MountPagePath+"?mount=/live", nil, opened); w.Code == http.StatusOK {
				t.Error("the session the removed passkey opened still reaches the mount's page")
			}
			if w := f.serve(t, http.MethodGet, MountPagePath+"?mount=/live", nil, keeper); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "signed out everywhere") {
				t.Errorf("the session that removed the key gets %d, or is not told that the others ended", w.Code)
			}
		})
	}
}
