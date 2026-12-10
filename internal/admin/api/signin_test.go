// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/config"
)

func TestSignIn(t *testing.T) {
	f := newFixture(t, "admin-pw")
	r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/admin/sign-in", nil)
	r.RemoteAddr = "192.0.2.60:5000"
	live := f.reg.Lookup("/live")

	who, refused := f.svc.SignIn(r, nil, "admin", "admin-pw")
	if refused != nil || !who.Admin() || !who.May("/other") || !f.svc.Current(who) {
		t.Fatalf("the administrator's sign-in gave %+v, %+v", who, refused)
	}
	if who, refused := f.svc.SignIn(r, live, "admin", "admin-pw"); refused != nil || !who.Admin() {
		t.Errorf("the administrator's sign-in naming a mount gave %+v, %+v", who, refused)
	}
	src, refused := f.svc.SignIn(r, live, "source", "source-pw")
	if refused != nil || src.Admin() || src.Mount != "/live" || !src.May("/live") || src.May("/other") || !f.svc.Current(src) {
		t.Fatalf("the source user's sign-in gave %+v, %+v", src, refused)
	}
	if _, refused := f.svc.SignIn(r, nil, "source", "source-pw"); refused == nil || refused.Status != http.StatusUnauthorized {
		t.Errorf("a source user's sign-in naming no mount gave %+v, want 401", refused)
	}
	if _, refused := f.svc.SignIn(r, live, "source", "wrong"); refused == nil || refused.Status != http.StatusUnauthorized {
		t.Errorf("a wrong password gave %+v, want 401", refused)
	}

	l, err := f.svc.Prepare(config.Admin{User: "admin", PasswordHash: hash(t, "changed")}, 100, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	f.svc.Apply(l)
	if f.svc.Current(who) {
		t.Error("an administrator's identity still holds after the password hash changed")
	}
	if !f.svc.Current(src) {
		t.Error("a source user's identity stopped holding when only the administrator's password changed")
	}
	if f.svc.Current(Identity{Mount: "/gone", User: "source"}) {
		t.Error("the identity of a missing mount's source user holds")
	}
}

func TestSignInWithoutAdministrator(t *testing.T) {
	f := newFixture(t, "")
	r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/admin/sign-in", nil)
	r.RemoteAddr = "192.0.2.61:5000"
	if _, refused := f.svc.SignIn(r, nil, "admin", "x"); refused == nil || refused.Status != http.StatusForbidden {
		t.Errorf("signing in as an administrator that is not configured gave %+v, want 403", refused)
	}
	if f.svc.Current(Identity{User: "admin"}) {
		t.Error("an administrator's identity holds while no administrator is configured")
	}
}
