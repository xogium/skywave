// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/stream"
)

// multipartBody returns a multipart/form-data body with the fields kv,
// pairs of name and value, and, when art is not nil, an art file part,
// with its content type.
func multipartBody(t testing.TB, art []byte, kv ...string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for i := 0; i+1 < len(kv); i += 2 {
		if err := mw.WriteField(kv[i], kv[i+1]); err != nil {
			t.Fatal(err)
		}
	}
	if art != nil {
		fw, err := mw.CreateFormFile("art", "cover.jpg")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write(art); err != nil {
			t.Fatal(err)
		}
		if err := mw.WriteField("art_content_type", "image/jpeg"); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), mw.FormDataContentType()
}

// values returns the fields of f as a map.
func values(f *meta.Fields, names ...string) map[string]string {
	out := make(map[string]string)
	for _, n := range names {
		if v, ok := f.Get(n); ok {
			out[n] = v
		}
	}
	return out
}

// jpeg returns data that starts with a JPEG signature and holds n
// bytes in all.
func jpeg(n int) []byte {
	data := make([]byte, n)
	copy(data, []byte{0xFF, 0xD8, 0xFF, 0xE0})
	return data
}

func TestReadBody(t *testing.T) {
	names := []string{"song", "artist", "title", "duration", "art", "art_content_type"}
	want := map[string]string{"artist": "Example Artist", "title": "Example Song", "duration": "00:04:20"}
	const maxArt = 1 << 20

	var f meta.Fields
	form := url.Values{"Artist": {"Example Artist"}, "TITLE": {"Example Song"}, "duration": {"00:04:20"}}.Encode()
	image, err := readBody(&f, strings.NewReader(form), "application/x-www-form-urlencoded", maxArt)
	if err != nil || image != nil || !maps.Equal(values(&f, names...), want) {
		t.Errorf("form-encoded: art %d bytes, err %v, fields %v; want %v", len(image), err, values(&f, names...), want)
	}

	f = meta.Fields{}
	cover := jpeg(100 << 10)
	body, ctype := multipartBody(t, cover, "artist", "Example Artist", "Title", "Example Song", "duration", "00:04:20")
	image, err = readBody(&f, bytes.NewReader(body), ctype, maxArt)
	if err != nil || !bytes.Equal(image, cover) || !maps.Equal(values(&f, names...), want) {
		t.Errorf("multipart with art: art %d bytes, err %v, fields %v; want %d bytes and %v", len(image), err, values(&f, names...), len(cover), want)
	}

	f = meta.Fields{}
	image, err = readBody(&f, strings.NewReader("song=A&art_content_type=image%2Fpng"), "application/x-www-form-urlencoded; charset=utf-8", maxArt)
	if v, _ := f.Get("song"); err != nil || image != nil || v != "A" || f.Len() != 1 {
		t.Errorf("a form with art_content_type: art %d bytes, err %v, %d fields", len(image), err, f.Len())
	}

	// Art that cannot be used is left out, whatever comes after it.
	big, ctype := multipartBody(t, jpeg(maxArt+100_000), "song", "A")
	f = meta.Fields{}
	image, err = readBody(&f, bytes.NewReader(big), ctype, maxArt)
	if song, _ := f.Get("song"); err != nil || image != nil || song != "A" || f.LeftOutArtwork() == nil || !strings.Contains(f.LeftOutArtwork().Error(), "server.art_max_bytes") {
		t.Errorf("art over the limit: %d bytes, err %v, song %q, left out for %v", len(image), err, song, f.LeftOutArtwork())
	}
	f = meta.Fields{}
	image, err = readBody(&f, strings.NewReader("song=A&art=%FF%D8%FF"), "application/x-www-form-urlencoded", maxArt)
	if song, _ := f.Get("song"); err != nil || image != nil || song != "A" || f.Len() != 1 || f.LeftOutArtwork() == nil {
		t.Errorf("form-encoded art: %d bytes, err %v, song %q, %d fields, left out for %v", len(image), err, song, f.Len(), f.LeftOutArtwork())
	}

	for _, c := range []struct {
		name, ctype string
		body        []byte
		status      int
	}{
		{"no content type", "", []byte("song=A"), http.StatusUnsupportedMediaType},
		{"JSON", "application/json", []byte(`{"song": "A"}`), http.StatusUnsupportedMediaType},
		{"no boundary", "multipart/form-data", []byte("x"), http.StatusBadRequest},
		{"broken multipart", "multipart/form-data; boundary=zz", []byte("--zz\r\nbroken"), http.StatusBadRequest},
		{"bad name", "application/x-www-form-urlencoded", []byte("bad%21name=x"), http.StatusBadRequest},
		{"bad encoding", "application/x-www-form-urlencoded", []byte("song=%zz"), http.StatusBadRequest},
		{"too many fields", "application/x-www-form-urlencoded", []byte(manyFields(meta.MaxFields + 1)), http.StatusBadRequest},
		{"too large", "application/x-www-form-urlencoded", []byte("song=" + strings.Repeat("a", meta.MaxFieldBytes)), http.StatusRequestEntityTooLarge},
	} {
		f = meta.Fields{}
		_, err := readBody(&f, bytes.NewReader(c.body), c.ctype, maxArt)
		var be *bodyError
		if !errors.As(err, &be) || be.status != c.status {
			t.Errorf("%s: %v, want status %d", c.name, err, c.status)
		}
	}
	big, ctype = multipartBody(t, nil, "song", strings.Repeat("a", meta.MaxFieldBytes))
	_, err = readBody(&meta.Fields{}, bytes.NewReader(big), ctype, maxArt)
	if be := (*bodyError)(nil); !errors.As(err, &be) || be.status != http.StatusRequestEntityTooLarge {
		t.Errorf("multipart fields over the limit: %v, want 413", err)
	}
}

// manyFields returns a form-encoded body with n fields.
func manyFields(n int) string {
	v := url.Values{}
	for i := range n {
		v.Set("f"+strings.Repeat("x", i), "v")
	}
	return v.Encode()
}

// post sends a POST to /live/metadata with body of type ctype and
// Basic credentials unless user is empty.
func post(t *testing.T, f *fixture, body []byte, ctype, user, password string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/live/metadata", bytes.NewReader(body))
	r.RemoteAddr = "192.0.2.10:5000"
	r.Header.Set("Content-Type", ctype)
	if user != "" {
		r.SetBasicAuth(user, password)
	}
	w := httptest.NewRecorder()
	f.svc.ServeMountMetadata(w, r, "/live", "metadata")
	return w
}

func TestPostMountMetadata(t *testing.T) {
	f := newFixture(t, "admin-pw")
	form := "application/x-www-form-urlencoded"
	if w := post(t, f, []byte("song=A"), form, "", ""); w.Code != http.StatusUnauthorized {
		t.Errorf("without credentials: %d, want 401", w.Code)
	}
	if w := post(t, f, []byte("song=A"), form, "source", "source-pw"); w.Code != http.StatusConflict {
		t.Errorf("without a source: %d %s, want 409", w.Code, w.Body)
	}

	src, err := f.reg.Lookup("/live").Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	body, ctype := multipartBody(t, nil, "artist", "Example Artist", "title", "Example Song", "ISRC", "USRW29600007")
	w := post(t, f, body, ctype, "source", "source-pw")
	var res Result
	decode(t, w, &res)
	if w.Code != http.StatusOK || res.Message != "The metadata of /live was updated." {
		t.Fatalf("update: %d %+v", w.Code, res)
	}
	src.WriteMedia([]byte("frame"), true, stream.Media{Samples: 1152, Rate: 44100})
	b := f.reg.Lookup("/live").Output().Metadata()
	want := map[string]string{"song": "Example Artist - Example Song", "artist": "Example Artist", "title": "Example Song", "isrc": "USRW29600007"}
	if b == nil || b.Title() != "Example Artist - Example Song" || !maps.Equal(extended(b), want) {
		t.Errorf("the mount's metadata = %v, want %v", extended(b), want)
	}
	logs := f.logs.String()
	if !strings.Contains(logs, `msg="The mount's metadata was updated."`) || !strings.Contains(logs, "fields=3") {
		t.Errorf("the update was not logged:\n%s", logs)
	}

	for _, c := range []struct {
		body   string
		status int
	}{
		{"album=Only", http.StatusBadRequest},
		{"bad%21=x", http.StatusBadRequest},
	} {
		if w := post(t, f, []byte(c.body), form, "admin", "admin-pw"); w.Code != c.status {
			t.Errorf("%q: %d %s, want %d", c.body, w.Code, w.Body, c.status)
		}
	}
	if !strings.Contains(f.logs.String(), "SW-METADATA-REFUSED") {
		t.Errorf("a refused update was not logged:\n%s", f.logs.String())
	}
	// An empty song clears it, even with an artist.
	if w := post(t, f, []byte("song=&artist=X"), form, "admin", "admin-pw"); w.Code != http.StatusOK {
		t.Fatalf("an empty song: %d %s", w.Code, w.Body)
	}
	src.WriteMedia([]byte("frame"), true, stream.Media{Samples: 1152, Rate: 44100})
	if b := f.reg.Lookup("/live").Output().Metadata(); b.Title() != "" {
		t.Errorf("an empty song left the song %q", b.Title())
	}
}

func TestAPIMetadataFields(t *testing.T) {
	f := newFixture(t, "admin-pw")
	src, err := f.reg.Lookup("/live").Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	w := do(t, f.svc.ServeMetadata, http.MethodPost, MetadataPath+"?mount=/live&artist=Example%20Artist&title=Example%20Song&year=1997", "admin", "admin-pw")
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	src.WriteMedia([]byte("frame"), true, stream.Media{Samples: 1152, Rate: 44100})
	want := map[string]string{"song": "Example Artist - Example Song", "artist": "Example Artist", "title": "Example Song", "year": "1997"}
	if got := extended(f.reg.Lookup("/live").Output().Metadata()); !maps.Equal(got, want) {
		t.Errorf("metadata = %v, want %v, without the mount parameter", got, want)
	}
	if w := do(t, f.svc.ServeMetadata, http.MethodPost, MetadataPath+"?mount=/live&song=%ff", "admin", "admin-pw"); w.Code != http.StatusBadRequest {
		t.Errorf("invalid UTF-8: %d, want 400", w.Code)
	}
}

// FuzzReadBody checks that readBody never panics on any body and
// content type, and that what it accepts respects the limits.
func FuzzReadBody(f *testing.F) {
	mp, mpType := multipartBody(f, jpeg(64), "artist", "A", "title", "T")
	f.Add(mp, mpType)
	f.Add([]byte("song=A&artist=B&art_content_type=image%2Fjpeg"), "application/x-www-form-urlencoded")
	f.Add([]byte("--zz\r\nContent-Disposition: form-data; name=\"x\"\r\n\r\nv\r\n--zz--\r\n"), "multipart/form-data; boundary=zz")
	f.Add([]byte("x"), "multipart/form-data")
	f.Add([]byte("%zz"), "application/x-www-form-urlencoded")
	f.Fuzz(func(t *testing.T, body []byte, ctype string) {
		var fields meta.Fields
		const maxArt = 1 << 10
		image, err := readBody(&fields, bytes.NewReader(body), ctype, maxArt)
		if len(image) > maxArt {
			t.Fatalf("%d bytes of art accepted", len(image))
		}
		var be *bodyError
		if err != nil && !errors.As(err, &be) {
			t.Fatalf("readBody returned %T, not a *bodyError: %v", err, err)
		}
		if fields.Len() > meta.MaxFields {
			t.Fatalf("%d fields accepted", fields.Len())
		}
	})
}

// TestPostArtworkURL checks that an update cannot set artwork_url to an
// address that is not http or https, or is too long, in a form or a
// multipart body, while its song is set and the answer and the log say
// why the address was left out.
func TestPostArtworkURL(t *testing.T) {
	f := newFixture(t, "admin-pw")
	src, err := f.reg.Lookup("/live").Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	const form = "application/x-www-form-urlencoded"
	body, ctype := multipartBody(t, nil, "song", "Song 2", "ArtworkUrl", "data:image/svg+xml,<svg/>")
	for i, c := range []struct {
		body        []byte
		ctype, want string
	}{
		{[]byte("song=Song+1&artwork_url=javascript%3Aalert(1)"), form, "http or https"},
		{body, ctype, "http or https"},
		{[]byte("song=Song+3&artwork_url=https%3A%2F%2Fexample.com%2F" + strings.Repeat("a", meta.MaxValue)), form, "longer than 1024 bytes"},
	} {
		f.logs.Reset()
		w := post(t, f, c.body, c.ctype, "source", "source-pw")
		var got MetadataResult
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK || !strings.Contains(got.ArtLeftOut, c.want) {
			t.Errorf("update %d got %d %s, want 200 and %q", i+1, w.Code, w.Body, c.want)
		}
		if logs := f.logs.String(); !strings.Contains(logs, "SW-METADATA-ART-LEFT-OUT") || !strings.Contains(logs, c.want) {
			t.Errorf("update %d logged %s", i+1, logs)
		}
		src.WriteMedia([]byte("frame"), true, stream.Media{Samples: 1152, Rate: 44100})
		if ext := extended(f.reg.Lookup("/live").Output().Metadata()); len(ext) != 1 || ext["song"] != fmt.Sprintf("Song %d", i+1) {
			t.Errorf("update %d set %v, want its song alone", i+1, ext)
		}
	}
}
