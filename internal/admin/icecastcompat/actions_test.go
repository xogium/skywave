// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package icecastcompat

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/xogium/skywave/internal/mount"
)

func TestActions(t *testing.T) {
	f := newFixture(t)
	const key = "codec=mpeg mpeg_version=1 layer=3 sample_rate=44100 channels=2"
	f.source.SetKey(key)
	f.source.Write([]byte("frame"))
	idle, err := f.mounts.Lookup("/idle").Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer idle.Close()
	idle.SetKey(key)
	idle.Write([]byte("frame"))

	var kicked error
	l := mount.NewListener("192.0.2.30:7000", "player/1", func(err error) { kicked = err })
	if !f.mounts.Lookup("/live").AddListener(l) {
		t.Fatal("AddListener refused a listener")
	}
	t.Cleanup(l.Leave)
	f.listen(t, "/live", "192.0.2.31:7000", "player/2")
	id := strconv.FormatUint(l.ID(), 10)

	for _, tt := range []struct {
		name    string
		serve   http.HandlerFunc
		target  string
		status  int
		message string
	}{
		{"kill an unknown client", f.handler.ServeKillClient, KillClientPath + "?mount=/live&id=999", http.StatusNotFound, "The mount /live has no listener with the ID 999."},
		{"kill a client with a bad id", f.handler.ServeKillClient, KillClientPath + "?mount=/live&id=x", http.StatusBadRequest, "The id parameter must be a listener ID, as /admin/listclients lists them."},
		{"kill a client", f.handler.ServeKillClient, KillClientPath + "?mount=/live&id=" + id, http.StatusOK, "The listener " + id + " was disconnected from /live."},
		{"move without a destination", f.handler.ServeMoveClients, MoveClientsPath + "?mount=/live", http.StatusBadRequest, "The destination parameter is missing."},
		{"move to an unknown mount", f.handler.ServeMoveClients, MoveClientsPath + "?mount=/live&destination=/nope", http.StatusNotFound, "There is no mount at /nope."},
		{"move to the same mount", f.handler.ServeMoveClients, MoveClientsPath + "?mount=/live&destination=/live", http.StatusBadRequest, "The listeners of /live cannot be moved to the same mount."},
		{"move", f.handler.ServeMoveClients, MoveClientsPath + "?mount=/live&destination=/idle", http.StatusOK, "2 listeners were moved from /live to /idle."},
		{"kill the source", f.handler.ServeKillSource, KillSourcePath + "?mount=/live", http.StatusOK, "The source of /live was disconnected."},
		{"kill a missing source", f.handler.ServeKillSource, KillSourcePath + "?mount=/spare", http.StatusConflict, "The mount /spare has no source."},
		{"kill the source of an unknown mount", f.handler.ServeKillSource, KillSourcePath + "?mount=/nope", http.StatusNotFound, "There is no mount at /nope."},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := get(t, tt.serve, http.MethodGet, tt.target, "admin", "adminpw")
			want := iceresponse{Message: tt.message}
			if tt.status == http.StatusOK {
				want.Return = 1
			}
			if got := iceReturn(t, w); w.Code != tt.status || got != want {
				t.Errorf("answer = %d %+v, want %d %+v", w.Code, got, tt.status, want)
			}
		})
	}
	if !errors.Is(kicked, mount.ErrKicked) {
		t.Errorf("the kicked listener was stopped with %v", kicked)
	}
	// The kicked listener's record stays until its connection leaves,
	// which this test has none of, so both records moved.
	if n := f.mounts.Lookup("/idle").Listeners(); n != 2 {
		t.Errorf("/idle counts %d listeners, want 2", n)
	}
	for _, line := range []string{
		"A listener was disconnected at an administrator's request.",
		"Listeners were moved to another mount at an administrator's request.",
		"A source was disconnected at an administrator's request.",
	} {
		if !strings.Contains(f.logs.String(), line) {
			t.Errorf("logs lack %q:\n%s", line, f.logs.String())
		}
	}
}

func TestActionsBySource(t *testing.T) {
	f := newFixture(t)
	w := get(t, f.handler.ServeKillSource, http.MethodGet, KillSourcePath+"?mount=/live", "source", "secret")
	if got := iceReturn(t, w); w.Code != http.StatusOK || got.Return != 1 {
		t.Errorf("answer = %d %+v", w.Code, got)
	}
	// The source credentials of /live are also those of /spare, so its
	// listeners may move there; the api package tests a destination with
	// other credentials.
	f = newFixture(t)
	spare, err := f.mounts.Lookup("/spare").Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer spare.Close()
	const key = "codec=mpeg mpeg_version=1 layer=3 sample_rate=44100 channels=2"
	for _, src := range []*mount.Source{f.source, spare} {
		src.SetKey(key)
		src.Write([]byte("frame"))
	}
	w = get(t, f.handler.ServeMoveClients, http.MethodGet, MoveClientsPath+"?mount=/live&destination=/spare", "source", "secret")
	if w.Code != http.StatusOK {
		t.Errorf("moving to a mount with the same source credentials got %d: %s", w.Code, w.Body)
	}
	f = newFixture(t)
	w = get(t, f.handler.ServeKillSource, http.MethodGet, KillSourcePath+"?mount=/live", "source", "nope")
	if w.Code != http.StatusUnauthorized || f.mounts.Lookup("/live").Feed() == nil {
		t.Errorf("a wrong password got status %d, and the source is gone: %v", w.Code, f.mounts.Lookup("/live").Feed() == nil)
	}
}

// TestActionMethods checks that the /admin actions act only on GET:
// HEAD, OPTIONS and POST with valid credentials are answered with 405
// and change nothing.
func TestActionMethods(t *testing.T) {
	f := newFixture(t)
	for _, method := range []string{http.MethodHead, http.MethodOptions, http.MethodPost} {
		w := get(t, f.handler.ServeKillSource, method, KillSourcePath+"?mount=/live", "admin", "adminpw")
		if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != http.MethodGet {
			t.Errorf("%s /admin/killsource answered %d with Allow %q, want 405 with Allow GET", method, w.Code, w.Header().Get("Allow"))
		}
		w = get(t, f.handler.ServeMetadata, method, MetadataPath+"?mount=/live&mode=updinfo&song=x", "admin", "adminpw")
		if w.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s /admin/metadata answered %d, want 405", method, w.Code)
		}
	}
	if f.mounts.Lookup("/live").Feed() == nil {
		t.Error("a refused method disconnected the source")
	}
}
