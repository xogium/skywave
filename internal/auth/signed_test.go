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

var testURLKey = []byte("SKYWAVE-KEY-V1-MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY")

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
	write(NewURLKey() + "\r\n")
	if _, err := LoadURLKey(path); err != nil {
		t.Errorf("LoadURLKey of a new key: %v", err)
	}
	text := string(testURLKey[len(urlKeyPrefix):])
	for name, content := range map[string]string{
		"nothing":                  "",
		"a password":               "correct horse battery staple, and some more words",
		"another random text":      text,
		"another version":          "SKYWAVE-KEY-V2-" + text,
		"no version":               "SKYWAVE-KEY-" + text,
		"the prefix alone":         urlKeyPrefix,
		"a shortened key":          string(testURLKey[:len(testURLKey)-1]),
		"a lengthened key":         string(testURLKey) + "A",
		"another alphabet":         urlKeyPrefix + "+/" + text[2:],
		"a line break inside":      urlKeyPrefix + text[:10] + "\n" + text[11:],
		"unused bits that are set": urlKeyPrefix + text[:len(text)-1] + "Z",
		"two keys":                 string(testURLKey) + "\n" + string(testURLKey),
	} {
		write(content)
		_, err := LoadURLKey(path)
		if err == nil || !strings.Contains(err.Error(), "skywave generate-key") {
			t.Errorf("LoadURLKey of %s: %v", name, err)
		}
		if err != nil && content != "" && content != urlKeyPrefix && strings.Contains(err.Error(), content) {
			t.Errorf("LoadURLKey of %s puts it in the error: %v", name, err)
		}
	}
	write(strings.Repeat("k", maxURLKeyFile+1))
	if _, err := LoadURLKey(path); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("LoadURLKey of a long key: %v", err)
	}
	if _, err := LoadURLKey(filepath.Join(dir, "missing")); err == nil || !strings.Contains(err.Error(), "could not be opened") {
		t.Errorf("LoadURLKey of a missing file: %v", err)
	}
}

// TestNewURLKey checks that keys have the documented form and differ.
func TestNewURLKey(t *testing.T) {
	a, b := NewURLKey(), NewURLKey()
	if len(a) != len(urlKeyPrefix)+43 || !strings.HasPrefix(a, urlKeyPrefix) || !validURLKey([]byte(a)) {
		t.Errorf("NewURLKey made a key of another form, %d characters long", len(a))
	}
	if a == b {
		t.Error("NewURLKey made the same key twice")
	}
}
