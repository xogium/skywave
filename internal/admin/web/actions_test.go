// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/xogium/skywave/internal/admin/api"
	"github.com/xogium/skywave/internal/audiofile"
	"github.com/xogium/skywave/internal/audiofile/audiofiletest"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/stream"
)

// live attaches a source to the fixture's mount at path, which streams
// one frame, and returns it.
func (f *fixture) live(t *testing.T, path string) *mount.Source {
	t.Helper()
	return f.liveStopped(t, path, new(error))
}

// liveStopped is live, with stopped receiving the cause when the source
// is told to stop.
func (f *fixture) liveStopped(t *testing.T, path string, stopped *error) *mount.Source {
	t.Helper()
	src, err := f.reg.Lookup(path).Attach("audio/mpeg", func(err error) { *stopped = err })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(src.Close)
	src.Identify("192.0.2.20:6000", "encoder/1")
	src.WriteMedia([]byte("frame"), true, stream.Media{Samples: 1152, Rate: 44100})
	return src
}

// listen adds a listener to the mount at path and returns it.
func (f *fixture) listen(t *testing.T, path string, gone *error) *mount.Listener {
	t.Helper()
	l := mount.NewListener("198.51.100.30:7000", "player/1", func(err error) { *gone = err })
	if !f.reg.Lookup(path).AddListener(l) {
		t.Fatal("AddListener refused a listener")
	}
	return l
}

// follow returns the page that a 303 answer w leads to, for cookie.
func (f *fixture) follow(t *testing.T, w interface{ Result() *http.Response }, cookie *http.Cookie) string {
	t.Helper()
	res := w.Result()
	if err := res.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusSeeOther {
		t.Fatalf("the action answered %d, want 303", res.StatusCode)
	}
	return f.serve(t, http.MethodGet, res.Header.Get("Location"), nil, cookie).Body.String()
}

func TestKickAsksFirst(t *testing.T) {
	f := newFixture(t, true)
	f.live(t, "/live")
	var gone error
	f.listen(t, "/live", &gone)
	c := f.signIn(t, "admin", "admin-pw", "")
	page := f.serve(t, http.MethodGet, MountPagePath+"?mount=/live", nil, c).Body.String()
	if !strings.Contains(page, `action="/admin/mount/kick?mount=/live"`) || !strings.Contains(page, `aria-label="Disconnect listener 1">Disconnect</button>`) {
		t.Fatalf("the mount page has no button to disconnect listener 1:\n%s", page)
	}

	target := KickPath + "?mount=/live"
	w := f.serve(t, http.MethodPost, target, url.Values{"id": {"1"}}, c)
	body := w.Body.String()
	if w.Code != http.StatusOK || !strings.Contains(body, "<h1>Disconnect listener 1?</h1>") || !strings.Contains(body, "198.51.100.30 with player/1") ||
		!strings.Contains(body, `name="confirm" value="yes"`) || !strings.Contains(body, `href="/admin/mount?mount=/live">Cancel</a>`) {
		t.Fatalf("the first post did not ask for confirmation: %d\n%s", w.Code, body)
	}
	if gone != nil {
		t.Fatal("the listener was disconnected before the confirmation")
	}

	page = f.follow(t, f.serve(t, http.MethodPost, target, url.Values{"id": {"1"}, "confirm": {"yes"}}, c), c)
	if gone == nil {
		t.Error("the confirmed post did not disconnect the listener")
	}
	if !strings.Contains(page, "<title>Done: Mount /live · Skywave</title>") || !strings.Contains(page, "Listener 1 was disconnected from /live.") || !strings.Contains(page, "data-notice") {
		t.Errorf("the mount page does not say the listener was disconnected:\n%s", page)
	}
	page = f.serve(t, http.MethodGet, MountPagePath+"?mount=/live", nil, c).Body.String()
	if strings.Contains(page, "data-notice") {
		t.Error("the notice was shown a second time")
	}

	page = f.follow(t, f.serve(t, http.MethodPost, target, url.Values{"id": {"99"}, "confirm": {"yes"}}, c), c)
	if !strings.Contains(page, "Not done: ") || !strings.Contains(page, "Listener 99 is no longer connected to /live.") {
		t.Errorf("kicking a listener that left does not say so:\n%s", page)
	}
}

func TestKillSource(t *testing.T) {
	f := newFixture(t, true)
	var stopped error
	f.liveStopped(t, "/live", &stopped)
	c := f.signIn(t, "source", "source-pw", "/live")
	target := KillSourcePath + "?mount=/live"
	w := f.serve(t, http.MethodPost, target, url.Values{}, c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Disconnect the source of /live?") {
		t.Fatalf("the first post did not ask for confirmation: %d\n%s", w.Code, w.Body)
	}
	page := f.follow(t, f.serve(t, http.MethodPost, target, url.Values{"confirm": {"yes"}}, c), c)
	if !strings.Contains(page, "The source of /live was disconnected.") {
		t.Errorf("the mount page does not say the source was disconnected:\n%s", page)
	}
	if !errors.Is(stopped, mount.ErrKilled) {
		t.Errorf("the source was stopped with %v, want mount.ErrKilled", stopped)
	}
	// A source user acts only on its own mount.
	if w := f.serve(t, http.MethodPost, KillSourcePath+"?mount=/other", url.Values{"confirm": {"yes"}}, c); w.Code != http.StatusForbidden {
		t.Errorf("a source user's action on another mount answered %d, want 403", w.Code)
	}
}

func TestMidroll(t *testing.T) {
	f := newFixtureWith(t, true, nil, config.Mount{Path: "/rolls", MidrollFiles: []string{audiofiletest.Write(t, "ad.mp3", audiofiletest.MP3(50))}})
	src, err := f.reg.Lookup("/rolls").Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	file, err := audiofile.Parse("live", audiofiletest.MP3(50))
	if err != nil {
		t.Fatal(err)
	}
	src.SetKey(file.Key)
	src.WriteMedia(file.Units[0].Data, true, file.Units[0].Media)
	c := f.signIn(t, "source", "source-pw", "/rolls")
	page := f.serve(t, http.MethodGet, MountPagePath+"?mount=/rolls", nil, c).Body.String()
	if !strings.Contains(page, "<dt>Mid-roll files</dt><dd>ad.mp3</dd>") || !strings.Contains(page, "Play a mid-roll now") {
		t.Errorf("the mount's page has no mid-roll file and button:\n%s", page)
	}
	page = f.follow(t, f.serve(t, http.MethodPost, MidrollPath+"?mount=/rolls", url.Values{}, c), c)
	if !strings.Contains(page, "Done: ") || !strings.Contains(page, "The file ad.mp3 takes the place of the stream of /rolls for 1.3 seconds.") {
		t.Errorf("the mount's page does not say that the file plays:\n%s", page)
	}
	page = f.follow(t, f.serve(t, http.MethodPost, MidrollPath+"?mount=/rolls", url.Values{}, c), c)
	if !strings.Contains(page, "Not done: ") || !strings.Contains(page, "No file was started on /rolls, because a mid-roll is already playing on the mount.") {
		t.Errorf("the mount's page does not say why no file plays:\n%s", page)
	}
	if w := f.serve(t, http.MethodPost, MidrollPath+"?mount=/live", url.Values{}, c); w.Code != http.StatusForbidden {
		t.Errorf("a source user's action on another mount answered %d, want 403", w.Code)
	}
}

func TestMoveIsForTheAdministrator(t *testing.T) {
	f := newFixture(t, true)
	f.live(t, "/live")
	f.live(t, "/other")
	var gone error
	f.listen(t, "/live", &gone)
	src := f.signIn(t, "source", "source-pw", "/live")
	if w := f.serve(t, http.MethodPost, MovePath+"?mount=/live", url.Values{"destination": {"/other"}}, src); w.Code != http.StatusForbidden {
		t.Errorf("a source user's move answered %d, want 403", w.Code)
	}
	if page := f.serve(t, http.MethodGet, MountPagePath+"?mount=/live", nil, src).Body.String(); strings.Contains(page, `name="destination"`) {
		t.Error("a source user's page offers to move listeners")
	}

	admin := f.signIn(t, "admin", "admin-pw", "")
	page := f.serve(t, http.MethodGet, MountPagePath+"?mount=/live", nil, admin).Body.String()
	if !strings.Contains(page, `<label for="destination">Move every listener to</label>`) || !strings.Contains(page, "<option>/other</option>") {
		t.Fatalf("the administrator's page offers no move:\n%s", page)
	}
	page = f.follow(t, f.serve(t, http.MethodPost, MovePath+"?mount=/live", url.Values{"destination": {"/other"}}, admin), admin)
	if !strings.Contains(page, "1 listener was moved from /live to /other.") {
		t.Errorf("the page does not say the listener moved:\n%s", page)
	}
	if n := f.reg.Lookup("/other").Status().Listeners; n != 1 {
		t.Errorf("/other has %d listeners, want 1", n)
	}
	page = f.follow(t, f.serve(t, http.MethodPost, MovePath+"?mount=/live", url.Values{"destination": {"/nowhere"}}, admin), admin)
	if !strings.Contains(page, "There is no mount at /nowhere.") {
		t.Errorf("a move to a missing mount does not say so:\n%s", page)
	}
}

// metadataForm returns a multipart form as a browser sends the
// metadata form: every field, and an empty file part unless art is set.
func metadataForm(t *testing.T, art []byte, fields map[string]string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, name := range []string{"song", "artist", "title", "album", "year", "genre", "label", "isrc", "duration", "artwork_url"} {
		if err := mw.WriteField(name, fields[name]); err != nil {
			t.Fatal(err)
		}
	}
	name := ""
	if art != nil {
		name = "cover.png"
	}
	fw, err := mw.CreateFormFile("art", name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(art); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), mw.FormDataContentType()
}

func TestMetadataForm(t *testing.T) {
	f := newFixture(t, true)
	c := f.signIn(t, "source", "source-pw", "/live")
	if page := f.serve(t, http.MethodGet, MountPagePath+"?mount=/live", nil, c).Body.String(); !strings.Contains(page, "The mount has no source, so its metadata cannot be updated.") {
		t.Errorf("the page offers a metadata form without a source:\n%s", page)
	}
	src := f.live(t, "/live")
	page := f.serve(t, http.MethodGet, MountPagePath+"?mount=/live", nil, c).Body.String()
	if !strings.Contains(page, `enctype="multipart/form-data"`) || !strings.Contains(page, `<label for="md-art">Cover art file</label>`) {
		t.Fatalf("the page has no metadata form:\n%s", page)
	}

	png := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 64)...)
	body, ctype := metadataForm(t, png, map[string]string{"artist": "Example Artist", "title": "Example Song", "year": "1997"})
	page = f.follow(t, f.serveBody(t, http.MethodPost, MetadataPath+"?mount=/live", body, ctype, c), c)
	if !strings.Contains(page, "The metadata of /live was updated.") {
		t.Fatalf("the update was not confirmed:\n%s", page)
	}
	src.WriteMedia([]byte("frame"), true, stream.Media{Samples: 1152, Rate: 44100})
	page = f.serve(t, http.MethodGet, MountPagePath+"?mount=/live", nil, c).Body.String()
	for _, want := range []string{"Example Artist - Example Song", "<dt>Year</dt><dd>1997</dd>", `<img class="art" src="/art/live/`} {
		if !strings.Contains(page, want) {
			t.Errorf("after the update the page lacks %q:\n%s", want, page)
		}
	}
	if strings.Contains(page, "<dt>Album</dt>") {
		t.Error("an empty field was stored")
	}

	body, ctype = metadataForm(t, []byte("not an image"), map[string]string{"title": "Example Song 2"})
	page = f.follow(t, f.serveBody(t, http.MethodPost, MetadataPath+"?mount=/live", body, ctype, c), c)
	if !strings.Contains(page, "The metadata of /live was updated, but its cover art was left out. The image is not a JPEG, PNG or WebP image.") {
		t.Errorf("the page does not say that the image was left out:\n%s", page)
	}

	body, ctype = metadataForm(t, nil, map[string]string{})
	page = f.follow(t, f.serveBody(t, http.MethodPost, MetadataPath+"?mount=/live", body, ctype, c), c)
	if !strings.Contains(page, "The metadata was not updated: The update has no song") {
		t.Errorf("an empty form does not say why nothing was updated:\n%s", page)
	}
}

// TestMetadataFormKept checks that an update that was refused, or made
// without its cover art, brings the form back as it was typed, with the
// problem at its field, once and on its own mount's page only.
func TestMetadataFormKept(t *testing.T) {
	f := newFixture(t, true)
	c := f.signIn(t, "source", "source-pw", "/live")
	src := f.live(t, "/live")
	const link = `<a href="#md-%s">Go to the field %s</a>`
	for _, tt := range []struct {
		name         string
		art          []byte
		fields       map[string]string
		wrong, label string
	}{
		{"no song", nil, map[string]string{"album": `An "Album" <b>`, "year": "1997"}, "song", "Song"},
		{"bad address", nil, map[string]string{"title": "Example Song", "artwork_url": "ftp://example.com/a.png"}, "artwork", "Artwork address"},
		{"bad file", []byte("not an image"), map[string]string{"title": "Example Song", "label": "Example Label"}, "art", "Cover art file"},
	} {
		body, ctype := metadataForm(t, tt.art, tt.fields)
		page := f.follow(t, f.serveBody(t, http.MethodPost, MetadataPath+"?mount=/live", body, ctype, c), c)
		want := []string{fmt.Sprintf(link, tt.wrong, tt.label), `aria-invalid="true" aria-describedby="md-` + tt.wrong + `-error md-` + tt.wrong + `-hint"`, `id="md-` + tt.wrong + `-error"`, "The form holds what you typed."}
		for name, v := range tt.fields {
			want = append(want, fmt.Sprintf(`name="%s" type="%s" value="%s"`, name, map[bool]string{true: "url", false: "text"}[name == "artwork_url"], html.EscapeString(v)))
		}
		for _, w := range want {
			if !strings.Contains(page, w) {
				t.Errorf("%s: the page lacks %q:\n%s", tt.name, w, page)
			}
		}
		if n := strings.Count(page, "aria-invalid"); n != 1 {
			t.Errorf("%s: %d fields are marked as wrong, want 1", tt.name, n)
		}
		if again := strings.Contains(page, "Choose the file again"); again != (tt.art != nil) {
			t.Errorf("%s: the page asks for the file again: %t", tt.name, again)
		}
		page = f.serve(t, http.MethodGet, MountPagePath+"?mount=/live", nil, c).Body.String()
		if strings.Contains(page, "The form holds what you typed.") || strings.Contains(page, "aria-invalid") {
			t.Errorf("%s: the form came back twice", tt.name)
		}
	}

	// The source left meanwhile: what was typed is not lost either.
	src.Close()
	body, ctype := metadataForm(t, nil, map[string]string{"title": "Example Song"})
	page := f.follow(t, f.serveBody(t, http.MethodPost, MetadataPath+"?mount=/live", body, ctype, c), c)
	if !strings.Contains(page, "has no source") || !strings.Contains(page, `value="Example Song"`) || strings.Contains(page, "aria-invalid") {
		t.Errorf("an update without a source lost the form:\n%s", page)
	}

	// The administrator goes to another mount's page first.
	admin := f.signIn(t, "admin", "admin-pw", "")
	f.serveBody(t, http.MethodPost, MetadataPath+"?mount=/live", body, ctype, admin)
	if page := f.serve(t, http.MethodGet, MountPagePath+"?mount=/other", nil, admin).Body.String(); strings.Contains(page, "Example Song") {
		t.Errorf("another mount's page shows the form:\n%s", page)
	}
}

func TestReload(t *testing.T) {
	var rejected bool
	f := newFixtureWith(t, true, func(context.Context) (api.Reloaded, []string, error) {
		if rejected {
			return api.Reloaded{}, []string{"cfg.toml:3:1: server.listen is not a list.", "cfg.toml:9:1: mount.path is missing."}, nil
		}
		return api.Reloaded{MountsAdded: []string{"/new"}}, nil, nil
	})
	src := f.signIn(t, "source", "source-pw", "/live")
	if w := f.serve(t, http.MethodPost, ReloadPath, url.Values{}, src); w.Code != http.StatusForbidden {
		t.Errorf("a source user's reload answered %d, want 403", w.Code)
	}
	if page := f.serve(t, http.MethodGet, IndexPath, nil, src).Body.String(); strings.Contains(page, "Reload configuration") {
		t.Error("a source user's overview offers a reload")
	}
	c := f.signIn(t, "admin", "admin-pw", "")
	page := f.follow(t, f.serve(t, http.MethodPost, ReloadPath, url.Values{}, c), c)
	if !strings.Contains(page, "The configuration was reloaded.") || !strings.Contains(page, "<li>Mounts added: /new.</li>") {
		t.Errorf("the overview does not say what the reload changed:\n%s", page)
	}
	rejected = true
	page = f.follow(t, f.serve(t, http.MethodPost, ReloadPath, url.Values{}, c), c)
	if !strings.Contains(page, "Not done: Overview") || !strings.Contains(page, "<li>cfg.toml:9:1: mount.path is missing.</li>") {
		t.Errorf("the overview does not list the problems:\n%s", page)
	}

	none := newFixture(t, true)
	c = none.signIn(t, "admin", "admin-pw", "")
	page = none.follow(t, none.serve(t, http.MethodPost, ReloadPath, url.Values{}, c), c)
	if !strings.Contains(page, "This server cannot reload its configuration.") {
		t.Errorf("a server that cannot reload does not say so:\n%s", page)
	}
}

func TestActionsNeedASession(t *testing.T) {
	f := newFixture(t, true)
	for _, target := range []string{KickPath + "?mount=/live", KillSourcePath + "?mount=/live", MovePath + "?mount=/live", MetadataPath + "?mount=/live", ReloadPath} {
		w := f.serve(t, http.MethodPost, target, url.Values{"confirm": {"yes"}}, nil)
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != SignInPath {
			t.Errorf("POST %s without a session answered %d to %q, want 303 to the sign-in page", target, w.Code, w.Header().Get("Location"))
		}
		if w := f.serve(t, http.MethodGet, target, nil, nil); w.Code != http.StatusMethodNotAllowed {
			t.Errorf("GET %s answered %d, want 405", target, w.Code)
		}
	}
}

func TestScript(t *testing.T) {
	f := newFixture(t, true)
	w := f.serve(t, http.MethodGet, ScriptPath+"?v="+scriptVersion, nil, nil)
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "text/javascript; charset=utf-8" || w.Body.Len() != len(script) {
		t.Errorf("GET the script answered %d with %v", w.Code, w.Header())
	}
	c := f.signIn(t, "admin", "admin-pw", "")
	page := f.serve(t, http.MethodGet, IndexPath, nil, c).Body.String()
	if !strings.Contains(page, `<script src="/admin/skywave.js?v=`+scriptVersion+`" defer></script>`) || !strings.Contains(page, `<div class="refresh" id="refresh" hidden>`) {
		t.Errorf("the overview does not load the script or offer updates hidden until it runs:\n%s", page)
	}
	if page := f.serve(t, http.MethodGet, SignInPath, nil, nil).Body.String(); strings.Contains(page, "<script") {
		t.Error("the sign-in page loads the script, which it does not need")
	}
}
