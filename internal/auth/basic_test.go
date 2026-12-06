// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package auth

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"testing"
)

func TestCheckBasic(t *testing.T) {
	s, err := HashPassword([]byte("secret"), Params{Memory: 64, Time: 1, Threads: 1, SaltLen: 16, KeyLen: 32}, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	h, err := ParseHash(s)
	if err != nil {
		t.Fatal(err)
	}
	v := NewVerifier(1)
	tests := []struct {
		name       string
		user, pass string
		none       bool
		want       error
	}{
		{name: "match", user: "source", pass: "secret"},
		{name: "wrong password", user: "source", pass: "nope", want: ErrWrongCredentials},
		{name: "wrong user", user: "dj", pass: "secret", want: ErrWrongCredentials},
		{name: "none", none: true, want: ErrNoCredentials},
	}
	for _, tt := range tests {
		r, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://example.com/", nil)
		if err != nil {
			t.Fatal(err)
		}
		if !tt.none {
			r.SetBasicAuth(tt.user, tt.pass)
		}
		if err := v.CheckBasic(context.Background(), r, "source", h); !errors.Is(err, tt.want) {
			t.Errorf("%s: CheckBasic = %v, want %v", tt.name, err, tt.want)
		}
	}

	// A check that cannot get a slot in time reports why.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	v.slots <- struct{}{}
	defer func() { <-v.slots }()
	r, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://example.com/", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.SetBasicAuth("source", "secret")
	if err := v.CheckBasic(ctx, r, "source", h); err == nil || errors.Is(err, ErrWrongCredentials) {
		t.Errorf("CheckBasic with no free slot = %v, want the wait's error", err)
	}
}
