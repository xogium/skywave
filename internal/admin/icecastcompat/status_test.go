// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package icecastcompat

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/xogium/skywave/internal/config"
)

// statusOf fetches /status-json.xsl with query and decodes its
// icestats object.
func statusOf(t *testing.T, f *fixture, query string) map[string]json.RawMessage {
	t.Helper()
	w := get(t, f.handler.ServeStatusJSON, http.MethodGet, StatusJSONPath+query, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	if ct, cors := w.Header().Get("Content-Type"), w.Header().Get("Access-Control-Allow-Origin"); ct != "application/json; charset=utf-8" || cors != "*" {
		t.Errorf("Content-Type %q, Access-Control-Allow-Origin %q", ct, cors)
	}
	var body struct {
		Icestats map[string]json.RawMessage `json:"icestats"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("the body %q does not decode: %v", w.Body.String(), err)
	}
	return body.Icestats
}

func TestStatusJSON(t *testing.T) {
	f := newFixture(t)
	f.listen(t, "/live", "192.0.2.10:40000", "player/1.0")

	// One mount: source is an object.
	st := statusOf(t, f, "")
	for _, key := range []string{"host", "server_id", "server_start", "server_start_iso8601"} {
		if _, ok := st[key]; !ok {
			t.Errorf("icestats lacks %s", key)
		}
	}
	var one statusMount
	if err := json.Unmarshal(st["source"], &one); err != nil {
		t.Fatalf("source %s is not one object: %v", st["source"], err)
	}
	if one.Listeners != 1 || one.ListenURL != "http://radio.example.com:8000/live" || one.ServerType != "audio/mpeg" || one.StreamStart == "" {
		t.Errorf("source = %+v", one)
	}

	// Two mounts: source is a list, in order of path.
	f.listen(t, "/idle", "192.0.2.11:40000", "player/1.0")
	var two []statusMount
	if err := json.Unmarshal(statusOf(t, f, "")["source"], &two); err != nil || len(two) != 2 {
		t.Fatalf("source is not a list of two: %v %+v", err, two)
	}
	if !strings.HasSuffix(two[0].ListenURL, "/idle") || !strings.HasSuffix(two[1].ListenURL, "/live") {
		t.Errorf("sources = %+v", two)
	}
	// /idle has listeners but no source, so no start time.
	if two[0].StreamStart != "" {
		t.Errorf("/idle has a stream_start: %+v", two[0])
	}

	// The mount parameter picks one; an unknown or idle mount leaves
	// source out.
	if err := json.Unmarshal(statusOf(t, f, "?mount=/live")["source"], &one); err != nil || !strings.HasSuffix(one.ListenURL, "/live") {
		t.Errorf("?mount=/live gave %+v, %v", one, err)
	}
	for _, q := range []string{"?mount=/nope", "?mount=/spare"} {
		if src, ok := statusOf(t, f, q)["source"]; ok {
			t.Errorf("%s gave source %s", q, src)
		}
	}
}

func TestStatusJSONMethod(t *testing.T) {
	f := newFixture(t)
	if w := get(t, f.handler.ServeStatusJSON, http.MethodPost, StatusJSONPath, "", ""); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST got status %d", w.Code)
	}
}

// TestStatusJSONLeavesPrivateOut checks that /status-json.xsl gives no
// version, and leaves out the mounts that have no public page: those
// that public_page takes off the station index and those whose
// listeners must sign in.
func TestStatusJSONLeavesPrivateOut(t *testing.T) {
	f := newFixture(t)
	settings := f.mounts.Lookup("/live").Config().MountSettings
	hidden, signed := settings, settings
	hidden.PublicPage = false
	signed.ListenerWebhookURL = "https://hooks.example.com/listener"
	u, err := f.mounts.Prepare(settings, []config.Mount{{Path: "/live", MountSettings: settings}, {Path: "/idle", MountSettings: hidden}, {Path: "/spare", MountSettings: signed}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.mounts.Apply(u)
	f.listen(t, "/idle", "192.0.2.11:40000", "player/1.0")
	src, err := f.mounts.Lookup("/spare").Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()

	st := statusOf(t, f, "")
	if string(st["server_id"]) != `"Skywave"` {
		t.Errorf("server_id is %s, want \"Skywave\" without a version", st["server_id"])
	}
	var one statusMount
	if err := json.Unmarshal(st["source"], &one); err != nil || !strings.HasSuffix(one.ListenURL, "/live") {
		t.Errorf("source is %s, want /live alone", st["source"])
	}
	for _, q := range []string{"?mount=/idle", "?mount=/spare"} {
		if src, ok := statusOf(t, f, q)["source"]; ok {
			t.Errorf("%s gave source %s", q, src)
		}
	}
}

// TestStatusJSONFollowsAddressLists checks that a mount is left out for
// a client its listener address lists refuse, as its public page and
// metadata are.
func TestStatusJSONFollowsAddressLists(t *testing.T) {
	f := newFixture(t)
	settings := f.mounts.Lookup("/live").Config().MountSettings
	elsewhere := settings
	elsewhere.ListenerAllowFrom = []string{"198.51.100.0/24"}
	u, err := f.mounts.Prepare(settings, []config.Mount{{Path: "/live", MountSettings: elsewhere}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.mounts.Apply(u)
	for _, q := range []string{"", "?mount=/live"} {
		if src, ok := statusOf(t, f, q)["source"]; ok {
			t.Errorf("%s gave a client the address list refuses source %s", q, src)
		}
	}
}
