// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package auth

import (
	"errors"
	"strings"
	"testing"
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
