// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package api

import (
	"bytes"
	"context"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/stream"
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

func TestSetMetadataFromForm(t *testing.T) {
	f := newFixture(t, "admin-pw")
	live := f.reg.Lookup("/live")
	send := func(body []byte, ctype string) (int, string) {
		r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/admin/mount/metadata?mount=/live", bytes.NewReader(body))
		r.RemoteAddr = "192.0.2.62:5000"
		r.Header.Set("Content-Type", ctype)
		_, status, reason := f.svc.SetMetadataFromForm(httptest.NewRecorder(), r, live)
		return status, reason
	}
	// A web form sends every field, empty or not, and an empty file
	// part when no file was chosen.
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, kv := range [][2]string{{"song", ""}, {"artist", "Example Artist"}, {"title", "Example Song"}, {"album", ""}} {
		if err := mw.WriteField(kv[0], kv[1]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := mw.CreateFormFile("art", ""); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	if status, reason := send(buf.Bytes(), mw.FormDataContentType()); status != http.StatusConflict {
		t.Errorf("an update of a mount without a source gave %d %q, want 409", status, reason)
	}
	src, err := live.Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if status, reason := send(buf.Bytes(), mw.FormDataContentType()); status != 0 {
		t.Fatalf("the form was refused with %d: %s", status, reason)
	}
	src.WriteMedia([]byte("frame"), true, stream.Media{Samples: 1152, Rate: 44100})
	ext := extended(live.Output().Metadata())
	if ext["song"] != "Example Artist - Example Song" || ext["album"] != "" || len(ext) != 3 {
		t.Errorf("the metadata set is %v; empty fields should be left out and the song made from artist and title", ext)
	}
	empty, ctype := multipartBody(t, nil, "song", "", "artist", "")
	if status, reason := send(empty, ctype); status != http.StatusBadRequest || !strings.Contains(f.logs.String(), "SW-METADATA-REFUSED") {
		t.Errorf("an empty form gave %d %q, want 400 and a logged refusal", status, reason)
	}
}

func TestMoveToAndReload(t *testing.T) {
	f := newFixture(t, "admin-pw")
	live := f.reg.Lookup("/live")
	if _, status, msg := f.svc.MoveTo(live, "/nowhere"); status != http.StatusNotFound || msg == "" {
		t.Errorf("a move to a missing mount gave %d %q, want 404", status, msg)
	}
	if _, status, msg := f.svc.MoveTo(live, ""); status != http.StatusBadRequest || msg == "" {
		t.Errorf("a move without a destination gave %d %q, want 400", status, msg)
	}
	if _, status, msg := f.svc.MoveTo(live, "/other"); status != http.StatusConflict || !strings.Contains(msg, "not playing a stream") {
		t.Errorf("a move to a mount without a stream gave %d %q, want 409", status, msg)
	}
	if _, _, err := f.svc.Reload(context.Background(), "192.0.2.63:5000"); !errors.Is(err, ErrCannotReload) {
		t.Errorf("Reload without a Reloader gave %v, want ErrCannotReload", err)
	}
}
