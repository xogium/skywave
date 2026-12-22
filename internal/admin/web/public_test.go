// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package web

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/eventually"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/stream"
)

// onAir attaches a source to the mount at path that declares info, sets
// its metadata with form, and returns the source.
func (f *fixture) onAir(t *testing.T, path string, info meta.StreamInfo, form string) *mount.Source {
	t.Helper()
	src, err := f.reg.Lookup(path).Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(src.Close)
	src.SetInfo(info)
	if form != "" {
		r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, path+"/metadata", strings.NewReader(form))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		user := "source"
		if path == "/other" {
			user = "other"
		}
		r.SetBasicAuth(user, "source-pw")
		r.RemoteAddr = f.remote
		w := httptest.NewRecorder()
		f.svc.ServeMountMetadata(w, r, path, "metadata")
		if w.Code != http.StatusOK {
			t.Fatalf("the metadata update answered %d: %s", w.Code, w.Body)
		}
	}
	src.WriteMedia([]byte("frame"), true, stream.Media{Samples: 1152, Rate: 44100})
	return src
}

// reconfigure applies the fixture's mounts again, with change made to
// /live's settings, as a reload would.
func (f *fixture) reconfigure(t *testing.T, change func(*config.Mount)) {
	t.Helper()
	live, other := f.reg.Lookup("/live").Config(), f.reg.Lookup("/other").Config()
	change(&live)
	u, err := f.reg.Prepare(other.MountSettings, []config.Mount{live, other}, 4)
	if err != nil {
		t.Fatal(err)
	}
	f.reg.Apply(u)
}

// listenPage serves the public page of the mount at path.
func (f *fixture) listenPage(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, path+"/"+ListenName, nil)
	r.RemoteAddr = f.remote
	w := httptest.NewRecorder()
	f.h.ServeListen(w, r, path, ListenName)
	return w
}

// TestPublicPagesLinkToTheWebAdmin checks that every public page, even
// the one for a missing station, leads to the web admin, the
// documentation and the source code, and that other pages do not repeat
// those links or show the version to visitors.
func TestPublicPagesLinkToTheWebAdmin(t *testing.T) {
	f := newFixture(t, true)
	links := []string{`<a href="/admin/">`, `<a href="https://xogium.github.io/skywave/"`, `<a href="https://github.com/xogium/skywave"`}
	for name, page := range map[string]*httptest.ResponseRecorder{
		"stations":        f.serve(t, http.MethodGet, StationsPath, nil, nil),
		"listen":          f.listenPage(t, "/live"),
		"no such station": f.listenPage(t, "/missing"),
	} {
		body := page.Body.String()
		checkAccessible(t, name, body)
		_, footer, _ := strings.Cut(body, "<footer")
		for _, link := range links {
			if !strings.Contains(footer, link) {
				t.Errorf("%s: the footer has no %s:\n%s", name, link, body)
			}
		}
		if strings.Contains(footer, "<p>Skywave ") {
			t.Errorf("%s: the footer shows the version:\n%s", name, footer)
		}
	}
	if body := f.serve(t, http.MethodGet, SignInPath, nil, nil).Body.String(); strings.Contains(body, "<footer") {
		t.Errorf("the sign-in page has the public footer:\n%s", body)
	}
}

func TestStationIndexListsMountsOnAir(t *testing.T) {
	f := newFixture(t, true)
	page := f.serve(t, http.MethodGet, StationsPath, nil, nil)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "No station is on air right now.") {
		t.Fatalf("the empty index answered %d:\n%s", page.Code, page.Body)
	}
	f.onAir(t, "/live", meta.StreamInfo{Name: "Example Radio", Description: "Music & <talk>", Genre: "Jazz"}, "artist=Example+Artist&title=Example+Song")
	body := f.serve(t, http.MethodGet, StationsPath, nil, nil).Body.String()
	for _, want := range []string{
		`<a href="/live/listen">Example Radio</a>`,
		"Now playing:</span> Example Artist - Example Song",
		"Music &amp; &lt;talk&gt;",
		"Jazz. 0 listeners.",
		`<a href="/">Skywave</a>`,
		ScriptPath,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the index lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "/other") {
		t.Error("the index lists a mount that is off air")
	}
	if strings.Contains(body, "Sign out") || strings.Contains(body, "192.0.2.") {
		t.Errorf("the index shows the admin or an address:\n%s", body)
	}
}

func TestListenPage(t *testing.T) {
	f := newFixture(t, true)
	f.onAir(t, "/live", meta.StreamInfo{Name: "Example Radio", Genre: "Jazz", URL: "https://radio.example.com/", Bitrate: 128}, "artist=Example+Artist&title=Example+Song&album=Example+Album")
	w := f.listenPage(t, "/live")
	body := w.Body.String()
	if w.Code != http.StatusOK {
		t.Fatalf("the page answered %d:\n%s", w.Code, body)
	}
	for _, want := range []string{
		"<title>Example Radio · Skywave</title>",
		`data-stream="/live"`,
		`data-metadata="/live/metadata"`,
		`<audio controls preload="none" src="/live" data-audio>`,
		`<p class="song" data-song>Example Song</p>`,
		`<p class="artist" data-artist>Example Artist</p>`,
		`data-album>Example Album</p>`,
		`alt="Cover art of Example Album"`,
		`<button type="button" aria-pressed="false" data-mute>Mute</button>`,
		`<select id="announce" data-announce-choice>`,
		`<p class="visually-hidden" aria-live="polite" data-announce></p>`,
		"<dd>MP3, 128 kbit/s</dd>",
		`<a href="https://radio.example.com/" rel="nofollow noopener noreferrer">`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q:\n%s", want, body)
		}
	}
	if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "media-src 'self'") {
		t.Errorf("the page's policy blocks the stream: %s", csp)
	}

	// Off air, the page says so and offers no player.
	off := f.listenPage(t, "/other")
	if off.Code != http.StatusOK || !strings.Contains(off.Body.String(), "not on air right now") || strings.Contains(off.Body.String(), "<audio") {
		t.Errorf("the off-air page answered %d:\n%s", off.Code, off.Body)
	}
	// No mount, no page.
	if w := f.listenPage(t, "/nowhere"); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "There is no station at /nowhere.") ||
		!strings.Contains(w.Body.String(), `<a href="/">Go to the list of stations</a>`) || strings.Contains(w.Body.String(), "Go to the sign-in page") {
		t.Errorf("a missing mount answered %d", w.Code)
	}
}

func TestPrivateMountsHaveNoPublicPage(t *testing.T) {
	for name, change := range map[string]func(*config.Mount){
		"public_page off": func(c *config.Mount) { c.PublicPage = false },
		"listener logins": func(c *config.Mount) { c.ListenerWebhookURL = "https://auth.example.com/" },
		"address denied":  func(c *config.Mount) { c.ListenerDenyFrom = []string{"192.0.2.0/24"} },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, true)
			f.onAir(t, "/live", meta.StreamInfo{Name: "Hidden Radio"}, "")
			f.reconfigure(t, change)
			if body := f.serve(t, http.MethodGet, StationsPath, nil, nil).Body.String(); strings.Contains(body, "Hidden Radio") {
				t.Error("the index lists the mount")
			}
			if w := f.listenPage(t, "/live"); w.Code != http.StatusNotFound {
				t.Errorf("its page answered %d", w.Code)
			}
		})
	}
}

func TestPublicPagesAcceptOnlyReads(t *testing.T) {
	f := newFixture(t, true)
	if w := f.serve(t, http.MethodPost, StationsPath, nil, nil); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST / answered %d", w.Code)
	}
	r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/live/listen", nil)
	w := httptest.NewRecorder()
	f.h.ServeListen(w, r, "/live", ListenName)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /live/listen answered %d", w.Code)
	}
}

func TestFormat(t *testing.T) {
	for ct, want := range map[string]string{"audio/mpeg": "MP3", "audio/aacp": "AAC", "application/ogg": "Ogg", "audio/flac; x=1": "FLAC", "video/x": ""} {
		if got := format(ct); got != want {
			t.Errorf("format(%q) = %q, want %q", ct, got, want)
		}
	}
}

// TestPublicPagesNeverNameTheFallback checks that a mount that plays
// its fallback does not show the fallback's name and details as its
// own, since the fallback may have no public page.
func TestPublicPagesNeverNameTheFallback(t *testing.T) {
	f := newFixture(t, true)
	live, other := f.reg.Lookup("/live").Config(), f.reg.Lookup("/other").Config()
	live.Fallback, other.PublicPage = "/other", false
	apply := func() {
		t.Helper()
		u, err := f.reg.Prepare(other.MountSettings, []config.Mount{live, other}, 4)
		if err != nil {
			t.Fatal(err)
		}
		f.reg.Apply(u)
	}
	ctx, cancel := context.WithCancel(context.Background())
	f.reg.Start(ctx, slog.New(slog.DiscardHandler), observe.NoEvents{})
	t.Cleanup(func() {
		cancel()
		f.reg.Wait()
	})
	apply()
	src := f.onAir(t, "/other", meta.StreamInfo{Name: "Hidden Name", Description: "Hidden description", Genre: "Hidden genre", URL: "https://hidden.example.com/", Bitrate: 96}, "song=Fallback+Song")
	eventually.True(t, 5*time.Second, "the mount to play its fallback's song", func() bool {
		src.WriteMedia([]byte("frame"), true, stream.Media{Samples: 1152, Rate: 44100})
		st := f.reg.Lookup("/live").Status()
		return st.PlayingFallback && st.Metadata != nil
	})
	pages := func() (string, string) {
		return f.serve(t, http.MethodGet, StationsPath, nil, nil).Body.String(), f.listenPage(t, "/live").Body.String()
	}
	index, page := pages()
	for name, body := range map[string]string{"index": index, "page": page} {
		if strings.Contains(strings.ToLower(body), "hidden name") || strings.Contains(body, "Hidden description") || strings.Contains(body, "Hidden genre") || strings.Contains(body, "hidden.example.com") || strings.Contains(body, "/other") {
			t.Errorf("the %s shows the fallback's details:\n%s", name, body)
		}
		if !strings.Contains(body, "Fallback Song") {
			t.Errorf("the %s does not show what plays:\n%s", name, body)
		}
	}
	if !strings.Contains(index, `<a href="/live/listen">/live</a>`) || !strings.Contains(page, "<h1>/live</h1>") || !strings.Contains(page, "96 kbit/s") {
		t.Errorf("the mount is not shown by its path with its stream's bit rate:\n%s\n%s", index, page)
	}

	live.StreamName = "Example Radio"
	apply()
	if index, page := pages(); !strings.Contains(index, `<a href="/live/listen">Example Radio</a>`) || !strings.Contains(page, "<h1>Example Radio</h1>") {
		t.Errorf("the mount is not shown by its stream_name:\n%s\n%s", index, page)
	}
}
