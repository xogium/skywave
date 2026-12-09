// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package auth

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var testURLKey = []byte("0123456789abcdef0123456789abcdef")

func TestCheckURL(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	signed := SignURL(testURLKey, "/live", now.Add(time.Hour))
	with := func(change func(url.Values)) url.Values {
		q := url.Values{}
		for k, v := range signed {
			q[k] = append([]string(nil), v...)
		}
		change(q)
		return q
	}
	cases := []struct {
		name  string
		key   []byte
		path  string
		query url.Values
		now   time.Time
		want  URLCheck
	}{
		{"valid", testURLKey, "/live", signed, now, URLValid},
		{"valid until its last second", testURLKey, "/live", signed, now.Add(time.Hour), URLValid},
		{"expired", testURLKey, "/live", signed, now.Add(time.Hour + time.Second), URLExpired},
		{"unsigned", testURLKey, "/live", url.Values{"other": {"1"}}, now, URLUnsigned},
		{"another mount", testURLKey, "/other", signed, now, URLInvalid},
		{"another key", []byte("fedcba9876543210fedcba9876543210"), "/live", signed, now, URLInvalid},
		{"a later expiry", testURLKey, "/live", with(func(q url.Values) { q.Set(ExpiresParam, "1900000000") }), now, URLInvalid},
		{"no expiry", testURLKey, "/live", with(func(q url.Values) { q.Del(ExpiresParam) }), now, URLInvalid},
		{"a malformed expiry", testURLKey, "/live", with(func(q url.Values) { q.Set(ExpiresParam, "soon") }), now, URLInvalid},
		{"a negative expiry", testURLKey, "/live", with(func(q url.Values) { q.Set(ExpiresParam, "-1") }), now, URLInvalid},
		{"an expiry past int64", testURLKey, "/live", with(func(q url.Values) { q.Set(ExpiresParam, "99999999999999999999") }), now, URLInvalid},
		{"two expiries", testURLKey, "/live", with(func(q url.Values) { q.Add(ExpiresParam, "1900000000") }), now, URLInvalid},
		{"two signatures", testURLKey, "/live", with(func(q url.Values) { q.Add(SignatureParam, "x") }), now, URLInvalid},
		{"a malformed signature", testURLKey, "/live", with(func(q url.Values) { q.Set(SignatureParam, "!!") }), now, URLInvalid},
		{"a truncated signature", testURLKey, "/live", with(func(q url.Values) { q.Set(SignatureParam, signed.Get(SignatureParam)[:20]) }), now, URLInvalid},
	}
	for _, c := range cases {
		if got := CheckURL(c.key, c.path, c.query, c.now); got != c.want {
			t.Errorf("%s: CheckURL = %d, want %d", c.name, got, c.want)
		}
	}
	if got := NewAccess(nil, nil, Methods{}).CheckURL("/live", signed, now); got != URLUnsigned {
		t.Errorf("an Access without a key reports %d, want URLUnsigned", got)
	}
	a := NewAccess(nil, nil, Methods{URLKey: testURLKey})
	if !a.Restricted() || a.HasUsers() {
		t.Error("an Access with only a URL key is not restricted, or claims accounts")
	}
	if got := a.CheckURL("/live", signed, now); got != URLValid {
		t.Errorf("an Access with the key reports %d, want URLValid", got)
	}
}

func TestLoadURLKey(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "key")
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("  " + string(testURLKey) + "\n")
	if key, err := LoadURLKey(path); err != nil || string(key) != string(testURLKey) {
		t.Errorf("LoadURLKey = %q, %v", key, err)
	}
	write(strings.Repeat("k", 31) + "\n")
	if _, err := LoadURLKey(path); err == nil || !strings.Contains(err.Error(), "holds 31 bytes") {
		t.Errorf("LoadURLKey of a short key: %v", err)
	}
	write(strings.Repeat("k", MaxURLKey+1))
	if _, err := LoadURLKey(path); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("LoadURLKey of a long key: %v", err)
	}
	if _, err := LoadURLKey(filepath.Join(dir, "missing")); err == nil || !strings.Contains(err.Error(), "could not be opened") {
		t.Errorf("LoadURLKey of a missing file: %v", err)
	}
}
