// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package authtest makes password hashes for tests.
package authtest

import (
	"crypto/rand"
	"testing"

	"github.com/xogium/skywave/internal/auth"
)

// cheap are the weakest argon2id parameters auth accepts, so that
// tests hash and verify passwords in microseconds. Never use them for a
// real password.
var cheap = auth.Params{Memory: 64, Time: 1, Threads: 1, SaltLen: 16, KeyLen: 32}

// Hash returns an argon2id hash of password made with cheap parameters,
// in the form configurations hold, failing t if it cannot be made.
func Hash(t testing.TB, password string) string {
	t.Helper()
	h, err := auth.HashPassword([]byte(password), cheap, rand.Reader)
	if err != nil {
		t.Fatalf("hashing a test password failed: %v", err)
	}
	return h
}
