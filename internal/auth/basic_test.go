// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package auth

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/xogium/skywave/internal/observe"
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

func TestAuthenticate(t *testing.T) {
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
		ok         bool
		logged     string
	}{
		{name: "match", user: "source", pass: "secret", ok: true},
		{name: "wrong", user: "source", pass: "nope", logged: "A thing gave a wrong user name or password, so it was refused."},
		{name: "none", none: true, logged: "A thing sent no user name and password, so it was refused."},
	}
	for _, tt := range tests {
		var logs bytes.Buffer
		log := observe.NewLogger(&logs, observe.Options{Level: slog.LevelDebug})
		r, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://example.com/", nil)
		if err != nil {
			t.Fatal(err)
		}
		if !tt.none {
			r.SetBasicAuth(tt.user, tt.pass)
		}
		c := Check{Request: r, Mount: "/live", User: "source", Hash: h, Log: log, Subject: "A thing", ID: observe.NewMessageID("SW-TEST-AUTH")}
		if got := v.Authenticate(context.Background(), c); got != tt.ok {
			t.Errorf("%s: Authenticate = %v, want %v", tt.name, got, tt.ok)
		}
		if tt.ok {
			if logs.Len() != 0 {
				t.Errorf("%s: a success logged %q", tt.name, logs.String())
			}
			continue
		}
		if line := logs.String(); !strings.Contains(line, "WARN "+tt.logged) || !strings.Contains(line, "id=SW-TEST-AUTH") || strings.Contains(line, "nope") {
			t.Errorf("%s: logged %q, want %q with id=SW-TEST-AUTH and no password", tt.name, line, tt.logged)
		}
	}
}

func TestClientAddr(t *testing.T) {
	tests := []struct{ remote, want string }{
		{"192.0.2.7:4000", "192.0.2.7"},
		{"[2001:db8::1]:4000", "2001:db8::1"},
		{"[::ffff:192.0.2.7]:4000", "192.0.2.7"},
		{"not an address", "invalid IP"},
		{"", "invalid IP"},
	}
	for _, tt := range tests {
		r := &http.Request{RemoteAddr: tt.remote}
		if got := ClientAddr(r).String(); got != tt.want {
			t.Errorf("ClientAddr(%q) = %s, want %s", tt.remote, got, tt.want)
		}
	}
}
