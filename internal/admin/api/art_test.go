// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"github.com/xogium/skywave/internal/art"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/stream"
)

// getArt sends method to /art/live/{name} and returns the response.
func getArt(t *testing.T, f *fixture, method, name string, header http.Header) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(context.Background(), method, "/art/live/"+name, nil)
	r.RemoteAddr = "192.0.2.10:5000"
	for k, v := range header {
		r.Header[k] = v
	}
	w := httptest.NewRecorder()
	f.svc.ServeArt(w, r, "/live", name)
	return w
}

func TestPostArt(t *testing.T) {
	f := newFixture(t, "admin-pw")
	src, err := f.reg.Lookup("/live").Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	cover := jpeg(2048)
	sum := sha256.Sum256(cover)
	name := hex.EncodeToString(sum[:]) + ".jpg"

	// An uploaded image replaces an artwork_url sent with it.
	body, ctype := multipartBody(t, cover, "song", "Example Song", "artwork_url", "https://example.net/cover.png")
	if w := post(t, f, body, ctype, "source", "source-pw"); w.Code != http.StatusOK {
		t.Fatalf("update with art: %d %s", w.Code, w.Body)
	}
	src.WriteMedia([]byte("frame"), true, stream.Media{Samples: 1152, Rate: 44100})
	b := f.reg.Lookup("/live").Output().Metadata()
	if got, want := extended(b)["artwork_url"], "/art/live/"+name; got != want {
		t.Errorf("artwork_url = %q, want %q", got, want)
	}
	if !strings.Contains(f.logs.String(), "art=/art/live/"+name) {
		t.Errorf("the stored art was not logged:\n%s", f.logs.String())
	}

	// The art stays while the mount's metadata names it.
	runtime.GC()
	w := getArt(t, f, http.MethodGet, name, nil)
	if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), cover) {
		t.Fatalf("GET: %d, %d bytes", w.Code, w.Body.Len())
	}
	h := w.Header()
	for k, v := range map[string]string{
		"Content-Type":                "image/jpeg",
		"Cache-Control":               "public, max-age=31536000, immutable",
		"Etag":                        `"` + strings.TrimSuffix(name, ".jpg") + `"`,
		"Access-Control-Allow-Origin": "*",
		"X-Content-Type-Options":      "nosniff",
	} {
		if h.Get(k) != v {
			t.Errorf("%s = %q, want %q", k, h.Get(k), v)
		}
	}
	if w := getArt(t, f, http.MethodHead, name, nil); w.Code != http.StatusOK || w.Header().Get("Content-Length") != "2048" {
		t.Errorf("HEAD: %d, Content-Length %q", w.Code, w.Header().Get("Content-Length"))
	}
	if w := getArt(t, f, http.MethodGet, name, http.Header{"If-None-Match": {h.Get("Etag")}}); w.Code != http.StatusNotModified {
		t.Errorf("GET with If-None-Match: %d, want 304", w.Code)
	}
	for _, c := range []struct {
		method, name string
		status       int
	}{
		{http.MethodGet, strings.TrimSuffix(name, ".jpg") + ".png", http.StatusNotFound},
		{http.MethodGet, strings.Repeat("0", 64) + ".jpg", http.StatusNotFound},
		{http.MethodGet, "cover", http.StatusNotFound},
		{http.MethodPost, name, http.StatusMethodNotAllowed},
	} {
		if w := getArt(t, f, c.method, c.name, nil); w.Code != c.status {
			t.Errorf("%s %s: %d, want %d", c.method, c.name, w.Code, c.status)
		}
	}

	// A shared cache may not keep the art of a mount with address lists,
	// or it would give it to addresses that the mount refuses.
	restrict := func(deny ...string) {
		t.Helper()
		settings := f.reg.Lookup("/live").Config().MountSettings
		settings.ListenerDenyFrom = deny
		u, err := f.reg.Prepare(settings, []config.Mount{{Path: "/live", MountSettings: settings}}, 0)
		if err != nil {
			t.Fatal(err)
		}
		f.reg.Apply(u)
	}
	restrict("192.0.2.200")
	if got := getArt(t, f, http.MethodGet, name, nil).Header().Get("Cache-Control"); got != "private, max-age=31536000, immutable" {
		t.Errorf("the art of a mount with a deny list has Cache-Control %q", got)
	}
	restrict()

	// The art stays while the history names it.
	if w := post(t, f, []byte("song=Without+art"), "application/x-www-form-urlencoded", "source", "source-pw"); w.Code != http.StatusOK {
		t.Fatalf("update without art: %d %s", w.Code, w.Body)
	}
	src.WriteMedia([]byte("frame"), true, stream.Media{Samples: 1152, Rate: 44100})
	runtime.GC()
	if w := getArt(t, f, http.MethodGet, name, nil); w.Code != http.StatusOK {
		t.Errorf("GET of art the history names: %d", w.Code)
	}

	// With a public URL, artwork_url is absolute.
	f.svc.opt.Art.Set(art.Settings{MaxBytes: 4096, MaxTotal: 6000, PublicURL: "https://radio.example.com"})
	body, ctype = multipartBody(t, cover, "song", "Example Song")
	if w := post(t, f, body, ctype, "source", "source-pw"); w.Code != http.StatusOK {
		t.Fatalf("update with art: %d %s", w.Code, w.Body)
	}
	src.WriteMedia([]byte("frame"), true, stream.Media{Samples: 1152, Rate: 44100})
	if got, want := extended(f.reg.Lookup("/live").Output().Metadata())["artwork_url"], "https://radio.example.com/art/live/"+name; got != want {
		t.Errorf("artwork_url = %q, want %q", got, want)
	}

	// Art that cannot be used is left out, and the song set.
	for _, c := range []struct {
		name  string
		image []byte
		want  string
	}{
		{"not an image", []byte("GIF89a, which is not accepted"), "not a JPEG, PNG or WebP image"},
		{"empty", []byte{}, "is empty"},
		{"too large", jpeg(4097), "server.art_max_bytes"},
		{"over the total", jpeg(4096), "server.art_total_bytes"},
	} {
		body, ctype := multipartBody(t, c.image, "song", c.name)
		if w := post(t, f, body, ctype, "source", "source-pw"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"art_left_out"`) || !strings.Contains(w.Body.String(), c.want) {
			t.Errorf("%s: %d %s, want 200 and an art_left_out with %q", c.name, w.Code, w.Body, c.want)
		}
		src.WriteMedia([]byte("frame"), true, stream.Media{Samples: 1152, Rate: 44100})
		if ext := extended(f.reg.Lookup("/live").Output().Metadata()); len(ext) != 1 || ext["song"] != c.name {
			t.Errorf("%s: the metadata is %v, want the song alone", c.name, ext)
		}
	}
}

// TestSongLogDropsArt checks that the song log keeps a song without its
// cover art: otherwise the images of old songs would fill the mount's
// share of the store, and every update with a new image be refused.
func TestSongLogDropsArt(t *testing.T) {
	const size = 4096
	f := newFixture(t, "admin-pw")
	f.svc.opt.Art.Set(art.Settings{MaxBytes: size, MaxTotal: 1 << 20})
	m := f.reg.Lookup("/live")
	src, err := m.Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	songs := 2 * (m.Config().MetadataHistory + 2)
	var names []string
	for i := range songs {
		cover := jpeg(size)
		binary.BigEndian.PutUint32(cover[100:], uint32(i))
		sum := sha256.Sum256(cover)
		names = append(names, hex.EncodeToString(sum[:])+".jpg")
		body, ctype := multipartBody(t, cover, "song", fmt.Sprintf("Song %d", i))
		if w := post(t, f, body, ctype, "source", "source-pw"); w.Code != http.StatusOK {
			t.Fatalf("the update of song %d was refused: %d %s", i, w.Code, w.Body)
		}
		// Enough audio for the buffer to let go of the song before.
		for range m.Config().BufferSize/(64<<10) + 2 {
			src.WriteMedia(make([]byte, 64<<10), true, stream.Media{Samples: 1152, Rate: 44100})
		}
		// The store itself collects at most once every 10 seconds.
		runtime.GC()
	}
	log, _ := m.Output().Songs()
	if len(log.Songs) != songs {
		t.Fatalf("the song log holds %d songs, want %d", len(log.Songs), songs)
	}
	if got, want := extended(log.Songs[songs-1].Block)["artwork_url"], "/art/live/"+names[0]; got != want {
		t.Errorf("the first song of the log has artwork_url %q, want %q", got, want)
	}
	if w := getArt(t, f, http.MethodGet, names[0], nil); w.Code != http.StatusNotFound {
		t.Errorf("GET of art only the song log names: %d, want 404", w.Code)
	}
	if w := getArt(t, f, http.MethodGet, names[songs-1], nil); w.Code != http.StatusOK {
		t.Errorf("GET of the current song's art: %d, want 200", w.Code)
	}
}
