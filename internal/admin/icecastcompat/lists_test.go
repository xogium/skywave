// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package icecastcompat

import (
	"context"
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xogium/skywave/internal/mount"
)

// get sends a GET request for target with the given credentials to
// serve, and returns the response.
func get(t *testing.T, serve http.HandlerFunc, method, target, user, pass string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(context.Background(), method, "http://radio.example.com:8000"+target, nil)
	if user != "" {
		r.SetBasicAuth(user, pass)
	}
	w := httptest.NewRecorder()
	serve(w, r)
	return w
}

// listen connects a listener record to the mount at path and returns
// it; it leaves when the test ends.
func (f *fixture) listen(t *testing.T, path, remote, agent string) *mount.Listener {
	t.Helper()
	l := mount.NewListener(remote, agent, func(error) {})
	if !f.mounts.Lookup(path).AddListener(l) {
		t.Fatalf("the listener was not added to %s", path)
	}
	t.Cleanup(l.Leave)
	return l
}

// decodeXML decodes w's XML body into v, after checking its status and
// Content-Type.
func decodeXML(t *testing.T, w *httptest.ResponseRecorder, v any) {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); ct != "text/xml; charset=utf-8" {
		t.Errorf("Content-Type = %q", ct)
	}
	if !strings.HasPrefix(w.Body.String(), "<?xml version=\"1.0\"") {
		t.Errorf("the body lacks an XML declaration: %q", w.Body.String())
	}
	if err := xml.Unmarshal(w.Body.Bytes(), v); err != nil {
		t.Fatalf("the body %q does not decode: %v", w.Body.String(), err)
	}
}

func TestListMounts(t *testing.T) {
	f := newFixture(t)
	f.listen(t, "/live", "192.0.2.10:40000", "player/1.0")
	var got mountList
	decodeXML(t, get(t, f.handler.ServeListMounts, http.MethodGet, ListMountsPath, "admin", "adminpw"), &got)
	// /idle has neither a source nor listeners, so it is not listed.
	if len(got.Mounts) != 1 {
		t.Fatalf("mounts = %+v, want /live only", got.Mounts)
	}
	m := got.Mounts[0]
	if m.Mount != "/live" || m.Listeners != 1 || m.ContentType != "audio/mpeg" || m.Fallback != "" || m.Connected < 0 {
		t.Errorf("/live = %+v", m)
	}
}

func TestListClients(t *testing.T) {
	f := newFixture(t)
	a := f.listen(t, "/live", "192.0.2.10:40000", "player/1.0")
	b := f.listen(t, "/live", "[2001:db8::7]:40001", "other <player>")
	for _, cred := range [][2]string{{"admin", "adminpw"}, {"source", "secret"}} {
		var got clientList
		decodeXML(t, get(t, f.handler.ServeListClients, http.MethodGet, ListClientsPath+"?mount=/live", cred[0], cred[1]), &got)
		want := clientMount{Mount: "/live", Count: 2, Listeners: []clientEntry{
			{IP: "192.0.2.10", UserAgent: "player/1.0", ID: a.ID()},
			{IP: "2001:db8::7", UserAgent: "other <player>", ID: b.ID()},
		}}
		if got.Mount.Mount != want.Mount || got.Mount.Count != want.Count || len(got.Mount.Listeners) != 2 {
			t.Fatalf("as %s: %+v", cred[0], got.Mount)
		}
		for i, l := range got.Mount.Listeners {
			l.Connected = 0
			if l != want.Listeners[i] {
				t.Errorf("as %s: listener %d = %+v, want %+v", cred[0], i, l, want.Listeners[i])
			}
		}
	}

	// A mount without listeners lists none.
	var idle clientList
	decodeXML(t, get(t, f.handler.ServeListClients, http.MethodGet, ListClientsPath+"?mount=/idle", "admin", "adminpw"), &idle)
	if idle.Mount.Mount != "/idle" || idle.Mount.Count != 0 || len(idle.Mount.Listeners) != 0 {
		t.Errorf("/idle = %+v", idle.Mount)
	}
}

func TestStats(t *testing.T) {
	f := newFixture(t)
	f.source.Identify("192.0.2.1:50000", "encoder/2.0")
	f.listen(t, "/live", "192.0.2.10:40000", "player/1.0")
	for _, path := range []string{StatsPath, StatsXMLPath} {
		var got stats
		decodeXML(t, get(t, f.handler.ServeStats, http.MethodGet, path, "admin", "adminpw"), &got)
		if got.Host != "radio.example.com" || got.Sources != 1 || !strings.HasPrefix(got.ServerID, "Skywave ") ||
			got.ServerStart == "" || got.ServerStartISO8601 == "" {
			t.Errorf("%s: server = %+v", path, got)
		}
		if len(got.Mounts) != 1 {
			t.Fatalf("%s: mounts = %+v, want /live only", path, got.Mounts)
		}
		m := got.Mounts[0]
		if m.Mount != "/live" || m.Listeners != 1 || m.ListenURL != "http://radio.example.com:8000/live" ||
			m.MaxListeners != "unlimited" || m.ServerType != "audio/mpeg" || m.SourceIP != "192.0.2.1" ||
			m.UserAgent != "encoder/2.0" || m.StreamStart == "" || m.StreamStartISO8601 == "" {
			t.Errorf("%s: /live = %+v", path, m)
		}
	}
}

func TestListsRefused(t *testing.T) {
	type serve = func(*Handler, http.ResponseWriter, *http.Request)
	tests := []struct {
		name   string
		serve  serve
		method string
		target string
		user   string
		pass   string
		status int
	}{
		{"listmounts without credentials", (*Handler).ServeListMounts, "GET", ListMountsPath, "", "", http.StatusUnauthorized},
		{"listmounts with source credentials", (*Handler).ServeListMounts, "GET", ListMountsPath, "source", "secret", http.StatusUnauthorized},
		{"listmounts by POST", (*Handler).ServeListMounts, "POST", ListMountsPath, "admin", "adminpw", http.StatusMethodNotAllowed},
		{"stats with a wrong password", (*Handler).ServeStats, "GET", StatsPath, "admin", "nope", http.StatusUnauthorized},
		{"stats with source credentials", (*Handler).ServeStats, "GET", StatsPath, "source", "secret", http.StatusUnauthorized},
		{"listclients without a mount", (*Handler).ServeListClients, "GET", ListClientsPath, "admin", "adminpw", http.StatusBadRequest},
		{"listclients for an unknown mount", (*Handler).ServeListClients, "GET", ListClientsPath + "?mount=/nope", "admin", "adminpw", http.StatusNotFound},
		{"listclients with a wrong password", (*Handler).ServeListClients, "GET", ListClientsPath + "?mount=/live", "source", "nope", http.StatusUnauthorized},
	}
	for _, tt := range tests {
		f := newFixture(t)
		w := get(t, func(w http.ResponseWriter, r *http.Request) { tt.serve(f.handler, w, r) }, tt.method, tt.target, tt.user, tt.pass)
		if w.Code != tt.status {
			t.Errorf("%s: status %d, want %d", tt.name, w.Code, tt.status)
		}
		if got := iceReturn(t, w); got.Return != 0 || got.Message == "" {
			t.Errorf("%s: body %q", tt.name, w.Body.String())
		}
		if tt.status != http.StatusUnauthorized {
			continue
		}
		if w.Header().Get("WWW-Authenticate") == "" {
			t.Errorf("%s: 401 without WWW-Authenticate", tt.name)
		}
		if !strings.Contains(f.logs.String(), "id=SW-ADMIN-AUTH-FAILED") {
			t.Errorf("%s: logs lack SW-ADMIN-AUTH-FAILED:\n%s", tt.name, f.logs.String())
		}
	}
}
