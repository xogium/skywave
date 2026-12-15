// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/keys/keytest"
	"github.com/xogium/skywave/internal/state"
)

// confirmKey confirms a's key for the session cookie names and returns
// the answer to the last request.
func (f *fixture) confirmKey(t *testing.T, a *keytest.Authenticator, cookie *http.Cookie) (*httptest.ResponseRecorder, keyAnswer) {
	t.Helper()
	w, begin := f.postJSON(t, KeyConfirmBeginPath, map[string]any{}, cookie)
	if w.Code != http.StatusOK {
		return w, begin
	}
	return f.postJSON(t, KeyConfirmPath, map[string]any{"ceremony": begin.Ceremony, "credential": json.RawMessage(a.Get(begin.Options, keyOrigin, "radio.example.com", false))}, cookie)
}

// TestKeyOnlyAccountConfirmsAKey checks that an account protected by
// keys alone, which is asked for no code, must confirm one of its keys
// before another key or TOTP is added, so that the password and a
// session taken over are not enough to add a second step of one's own.
func TestKeyOnlyAccountConfirmsAKey(t *testing.T) {
	f := newFixture(t, true)
	store := f.withKeys(t, false)
	cookie := f.signIn(t, "admin", "admin-pw", "")
	own := keytest.New(t, false)
	if w, ans := f.addKey(t, own, cookie, "admin-pw", "Blue key", false); w.Code != http.StatusOK {
		t.Fatalf("adding the first key answered %d %+v", w.Code, ans)
	}

	page := f.serve(t, http.MethodGet, KeysPath, nil, cookie).Body.String()
	if !strings.Contains(page, "data-key-confirm") || strings.Contains(page, "data-key-add") {
		t.Errorf("the keys page does not ask to confirm a key first:\n%s", page)
	}
	other := keytest.New(t, true)
	if w, ans := f.addKey(t, other, cookie, "admin-pw", "Not mine", true); w.Code != http.StatusForbidden || !strings.Contains(ans.Error, "Confirm one of your keys first") {
		t.Errorf("adding a passkey with the password alone answered %d %+v", w.Code, ans)
	}
	totp := f.serve(t, http.MethodGet, TOTPPath, nil, cookie)
	m := reKey.FindStringSubmatch(totp.Body.String())
	if m == nil || !strings.Contains(totp.Body.String(), "data-key-confirm") || strings.Contains(totp.Body.String(), `action="/admin/totp/on"`) {
		t.Fatalf("the TOTP page does not ask to confirm a key first:\n%s", totp.Body)
	}
	secret, err := auth.DecodeTOTPSecret(strings.ReplaceAll(m[1], " ", ""))
	if err != nil {
		t.Fatal(err)
	}
	if w := f.serve(t, http.MethodPost, TOTPOnPath, url.Values{"code": {f.code(secret, 0)}, "password": {"admin-pw"}}, cookie); w.Code != http.StatusForbidden {
		t.Errorf("turning TOTP on with the password alone answered %d", w.Code)
	}
	if tp, err := store.TOTP(state.AdminRole); err != nil || tp != nil {
		t.Fatalf("TOTP was turned on without a key: %+v, %v", tp, err)
	}

	// A key the account does not have confirms nothing.
	if w, ans := f.confirmKey(t, other, cookie); w.Code != http.StatusUnauthorized {
		t.Errorf("confirming with another key answered %d %+v", w.Code, ans)
	}
	f.clock.add(5 * time.Minute) // Let the lock from the failure pass.
	if w, ans := f.confirmKey(t, own, cookie); w.Code != http.StatusOK {
		t.Fatalf("confirming the account's key answered %d %+v", w.Code, ans)
	}
	page = f.serve(t, http.MethodGet, KeysPath, nil, cookie).Body.String()
	if !strings.Contains(page, "Your key Blue key is confirmed.") || !strings.Contains(page, "data-key-add") || strings.Contains(page, "data-key-confirm") {
		t.Errorf("the keys page does not offer to add a key after the confirmation:\n%s", page)
	}
	if w, ans := f.addKey(t, other, cookie, "admin-pw", "Laptop", true); w.Code != http.StatusOK {
		t.Fatalf("adding a passkey after the confirmation answered %d %+v", w.Code, ans)
	}
	// The confirmation is used up.
	if w, _ := f.addKey(t, keytest.New(t, true), cookie, "admin-pw", "Phone", true); w.Code != http.StatusForbidden {
		t.Errorf("a second key was added with the same confirmation: %d", w.Code)
	}

	// It lasts 5 minutes.
	if w, ans := f.confirmKey(t, own, cookie); w.Code != http.StatusOK {
		t.Fatalf("confirming again answered %d %+v", w.Code, ans)
	}
	f.clock.add(keyProofLifetime)
	if w, _ := f.addKey(t, keytest.New(t, true), cookie, "admin-pw", "Phone", true); w.Code != http.StatusForbidden {
		t.Errorf("a key was added with an expired confirmation: %d", w.Code)
	}

	// TOTP is turned on once a key is confirmed.
	if w, ans := f.confirmKey(t, own, cookie); w.Code != http.StatusOK {
		t.Fatalf("confirming before TOTP answered %d %+v", w.Code, ans)
	}
	f.enroll(t, cookie)
}
