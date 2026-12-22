// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package auth

import (
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

// FuzzParseHash checks that ParseHash never panics, rejects with
// ErrMalformedHash, and that any accepted hash formats back to its input.
func FuzzParseHash(f *testing.F) {
	for _, s := range []string{
		"",
		"$argon2id$v=19$m=65536,t=3,p=4$c2FsdHNhbHRzYWx0c2FsdA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=64,t=1,p=1$c2FsdHNhbHQ$AAAAAAAAAAAAAAAAAAAAAA",
		"$argon2i$v=19$m=64,t=1,p=1$c2FsdHNhbHQ$AAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=4294967295,t=4294967295,p=255$$",
		"$$$$$",
		"$argon2id$v=19$m=,t=,p=$=$=",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		h, err := ParseHash(s)
		if err != nil {
			if !errors.Is(err, ErrMalformedHash) {
				t.Fatalf("ParseHash error %v does not wrap ErrMalformedHash", err)
			}
			return
		}
		if got := h.String(); got != s {
			t.Fatalf("ParseHash(%q).String() = %q", s, got)
		}
	})
}

// FuzzParseUsers checks that ParseUsers never panics and that every
// account it accepts has a non-empty name without a colon and a hash.
func FuzzParseUsers(f *testing.F) {
	for _, s := range []string{
		"",
		"alice:$argon2id$v=19$m=64,t=1,p=1$c2FsdHNhbHQ$AAAAAAAAAAAAAAAAAAAAAA\n",
		"# comment\n\nbob:$argon2id$v=19$m=64,t=1,p=1$c2FsdHNhbHQ$AAAAAAAAAAAAAAAAAAAAAA\r\n",
		"a:b:c\n",
		":\n",
		"x\n",
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		users, err := ParseUsers(data)
		if err != nil {
			return
		}
		for name, h := range users {
			if name == "" || strings.Contains(name, ":") || h == nil {
				t.Fatalf("ParseUsers accepted the account %q with hash %v", name, h)
			}
		}
	})
}

// urlAlphabet is the alphabet of URL-safe base64.
const urlAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"

// FuzzCheckURL checks that CheckURL never panics on any query and only
// reports a signature valid when it is the one SignURL makes.
func FuzzCheckURL(f *testing.F) {
	key := []byte("0123456789abcdef0123456789abcdef")
	for _, s := range []string{
		"",
		SignURL(key, "/live", time.Unix(1_800_000_000, 0)).Encode(),
		"expires=1800000000&sig=AAAA",
		"sig=&expires=",
		"expires=-9223372036854775808&sig=x&sig=y",
		"expires=99999999999999999999&sig=%ZZ",
	} {
		f.Add(s)
	}
	// The signature with the unused low bits of its last character set,
	// and with a line break: the same bytes to a lenient decoder.
	sig := SignURL(key, "/live", time.Unix(1_800_000_000, 0)).Get(SignatureParam)
	last := strings.IndexByte(urlAlphabet, sig[len(sig)-1])
	f.Add("expires=1800000000&sig=" + sig[:len(sig)-1] + string(urlAlphabet[last|3]))
	f.Add("expires=1800000000&sig=" + sig[:10] + "%0A" + sig[10:])
	now := time.Unix(1_700_000_000, 0)
	f.Fuzz(func(t *testing.T, raw string) {
		q, err := url.ParseQuery(raw)
		if err != nil {
			return
		}
		if CheckURL(key, "/live", q, now) != URLValid {
			return
		}
		expires, err := strconv.ParseInt(q.Get(ExpiresParam), 10, 64)
		if err != nil || q.Get(SignatureParam) != SignURL(key, "/live", time.Unix(expires, 0)).Get(SignatureParam) {
			t.Fatalf("CheckURL accepted %q", raw)
		}
	})
}

// FuzzURLKey checks that validURLKey never panics and accepts only text
// that encoding its random bytes gives back unchanged.
func FuzzURLKey(f *testing.F) {
	f.Add([]byte(""))
	f.Add([]byte(urlKeyPrefix))
	f.Add(testURLKey)
	f.Add(append([]byte("x"), testURLKey...))
	f.Add(testURLKey[:len(testURLKey)-1])
	f.Fuzz(func(t *testing.T, key []byte) {
		if !validURLKey(key) {
			return
		}
		text := strings.TrimPrefix(string(key), urlKeyPrefix)
		b, err := base64.RawURLEncoding.DecodeString(text)
		if err != nil || len(b) != urlKeyBytes || urlKeyPrefix+base64.RawURLEncoding.EncodeToString(b) != string(key) {
			t.Fatalf("validURLKey accepted %q", key)
		}
	})
}

// FuzzParseHookAnswer checks that ParseHookAnswer never panics, keeps
// the message within its limit, and grants only positive time limits.
func FuzzParseHookAnswer(f *testing.F) {
	f.Add("1", "welcome", "60")
	f.Add("0", "", "")
	f.Add(" 1", "\xff\xfe", "-5")
	f.Add("1", strings.Repeat("é", 300), "9223372036854775807")
	f.Fuzz(func(t *testing.T, user, message, limit string) {
		h := http.Header{}
		h.Set("Icecast-Auth-User", user)
		h.Set("Icecast-Auth-Message", message)
		h.Set("Icecast-Auth-Timelimit", limit)
		a := ParseHookAnswer(h)
		if len(a.Message) > maxHookMessage || a.TimeLimit < 0 || (a.TimeLimit > 0 && a.BadTimeLimit != "") {
			t.Fatalf("ParseHookAnswer(%q, %q, %q) = %+v", user, message, limit, a)
		}
	})
}
