// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package icecastcompat

import (
	"context"
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/xogium/skywave/internal/admin/api"
	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/auth/authtest"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/observe/observetest"
)

// fixture is a handler over one listed mount at /live, with a source
// attached, whose source password is "secret", and a listed mount at
// /idle and /spare without one. The administrator is "admin" with the password
// "adminpw".
type fixture struct {
	handler *Handler
	mounts  *mount.Registry
	source  *mount.Source
	logs    *observetest.Logs
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	hash, adminHash := testHash(t, "secret"), testHash(t, "adminpw")
	settings := config.DefaultMountSettings()
	settings.SourcePasswordHash = hash
	mounts, err := mount.NewRegistry(settings, []config.Mount{{Path: "/live", MountSettings: settings}, {Path: "/idle", MountSettings: settings}, {Path: "/spare", MountSettings: settings}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	src, err := mounts.Lookup("/live").Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { src.Close() })
	logs := &observetest.Logs{}
	log := observe.NewLogger(logs, observe.Options{})
	svc, err := api.New(api.Options{
		Admin: config.Admin{User: "admin", PasswordHash: adminHash}, Mounts: mounts, Verifier: auth.NewVerifier(1),
		Listeners: func() int64 { return 0 }, MaxListeners: 100, Log: log,
	})
	if err != nil {
		t.Fatal(err)
	}
	return &fixture{handler: NewHandler(svc, mounts, log), mounts: mounts, source: src, logs: logs}
}

// testHash returns a cheap argon2id hash of password.
func testHash(t *testing.T, password string) string {
	t.Helper()
	hash := authtest.Hash(t, password)
	return hash
}

// update sends a metadata request with the given query and credentials,
// and returns the response.
func (f *fixture) update(t *testing.T, method, query, user, pass string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(context.Background(), method, MetadataPath+"?"+query, nil)
	if user != "" {
		r.SetBasicAuth(user, pass)
	}
	r.Header.Set("User-Agent", "test-encoder")
	w := httptest.NewRecorder()
	f.handler.ServeMetadata(w, r)
	return w
}

// iceReturn decodes the iceresponse in w's body.
func iceReturn(t *testing.T, w *httptest.ResponseRecorder) iceresponse {
	t.Helper()
	var r iceresponse
	if err := xml.Unmarshal(w.Body.Bytes(), &r); err != nil {
		t.Fatalf("the body %q is not an iceresponse: %v", w.Body.String(), err)
	}
	r.XMLName = xml.Name{}
	return r
}

func (f *fixture) title(t *testing.T) string {
	t.Helper()
	b := f.mounts.Lookup("/live").Feed().Metadata()
	if b == nil {
		return "<none>"
	}
	return b.Title()
}

func TestUpdateTitle(t *testing.T) {
	f := newFixture(t)
	q := url.Values{"mount": {"/live"}, "mode": {"updinfo"}, "song": {"Guns N' Roses - Don't Cry"}}.Encode()
	w := f.update(t, http.MethodGet, q, "source", "secret")
	if w.Code != http.StatusOK || iceReturn(t, w) != (iceresponse{Message: "The metadata was updated.", Return: 1}) {
		t.Fatalf("response = %d %q", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); ct != "text/xml; charset=utf-8" {
		t.Errorf("Content-Type = %q", ct)
	}
	if got := f.title(t); got != "Guns N' Roses - Don't Cry" {
		t.Errorf("title = %q", got)
	}
	if !strings.Contains(f.logs.String(), `INFO The mount's metadata was updated. mount=/live`) || !strings.Contains(f.logs.String(), "user_agent=test-encoder") {
		t.Errorf("logs lack the update:\n%s", f.logs.String())
	}

	// The same title again keeps the block, so listeners do not get it
	// twice.
	before := f.mounts.Lookup("/live").Feed().Metadata()
	f.update(t, http.MethodGet, q, "source", "secret")
	if f.mounts.Lookup("/live").Feed().Metadata() != before {
		t.Error("an unchanged title replaced the block")
	}
}

func TestUpdateTitleAsAdministrator(t *testing.T) {
	f := newFixture(t)
	q := url.Values{"mount": {"/live"}, "mode": {"updinfo"}, "song": {"By the administrator"}}.Encode()
	if w := f.update(t, http.MethodGet, q, "admin", "adminpw"); w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	if got := f.title(t); got != "By the administrator" {
		t.Errorf("title = %q", got)
	}
}

func TestUpdateTitleCharsets(t *testing.T) {
	tests := []struct {
		name, song, charset, want string
	}{
		{"UTF-8", "Björk – Jóga", "", "Björk – Jóga"},
		{"declared UTF-8", "Björk", "UTF-8", "Björk"},
		{"ISO-8859-1", "Bj\xf6rk", "ISO-8859-1", "Björk"},
		{"undeclared ISO-8859-1", "Bj\xf6rk", "", "Björk"},
		{"ISO-8859-1 read as windows-1252", "\x93Hi\x94 \x96 \x80", "ISO-8859-1", "\u201cHi\u201d \u2013 \u20ac"},
		{"undeclared windows-1252", "It\x92s", "", "It\u2019s"},
		{"windows-1252", "\x85", "windows-1252", "\u2026"},
		{"cp1252", "\x9c", "CP1252", "\u0153"},
		{"controls", "a\nb\tc", "", "a b c"},
	}
	for _, tt := range tests {
		f := newFixture(t)
		v := url.Values{"mount": {"/live"}, "mode": {"updinfo"}, "song": {tt.song}}
		if tt.charset != "" {
			v.Set("charset", tt.charset)
		}
		if w := f.update(t, http.MethodGet, v.Encode(), "source", "secret"); w.Code != http.StatusOK {
			t.Errorf("%s: status %d: %s", tt.name, w.Code, w.Body.String())
			continue
		}
		if got := f.title(t); got != tt.want {
			t.Errorf("%s: title = %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestUpdateRefused(t *testing.T) {
	tests := []struct {
		name, method, query, user, pass string
		status                          int
		logID                           string
	}{
		{"wrong password", "GET", "mount=/live&mode=updinfo&song=x", "source", "nope", http.StatusUnauthorized, "SW-METADATA-AUTH-FAILED"},
		{"wrong user", "GET", "mount=/live&mode=updinfo&song=x", "dj", "secret", http.StatusUnauthorized, "SW-METADATA-AUTH-FAILED"},
		{"source password for the administrator", "GET", "mount=/live&mode=updinfo&song=x", "admin", "secret", http.StatusUnauthorized, "SW-METADATA-AUTH-FAILED"},
		{"no credentials", "GET", "mount=/live&mode=updinfo&song=x", "", "", http.StatusUnauthorized, "SW-METADATA-AUTH-FAILED"},
		{"no mount", "GET", "mode=updinfo&song=x", "source", "secret", http.StatusBadRequest, "SW-METADATA-REFUSED"},
		{"other mode", "GET", "mount=/live&mode=stats&song=x", "source", "secret", http.StatusBadRequest, "SW-METADATA-REFUSED"},
		{"no song", "GET", "mount=/live&mode=updinfo", "source", "secret", http.StatusBadRequest, "SW-METADATA-REFUSED"},
		{"unknown mount", "GET", "mount=/other&mode=updinfo&song=x", "source", "secret", http.StatusNotFound, "SW-METADATA-REFUSED"},
		{"no source", "GET", "mount=/idle&mode=updinfo&song=x", "source", "secret", http.StatusConflict, "SW-METADATA-REFUSED"},
		{"unknown charset", "GET", "mount=/live&mode=updinfo&song=x&charset=koi8-r", "source", "secret", http.StatusBadRequest, "SW-METADATA-REFUSED"},
		{"POST", "POST", "mount=/live&mode=updinfo&song=x", "source", "secret", http.StatusMethodNotAllowed, ""},
	}
	for _, tt := range tests {
		f := newFixture(t)
		w := f.update(t, tt.method, tt.query, tt.user, tt.pass)
		if w.Code != tt.status {
			t.Errorf("%s: status %d, want %d", tt.name, w.Code, tt.status)
		}
		if got := iceReturn(t, w); got.Return != 0 || got.Message == "" {
			t.Errorf("%s: body %q, want a message and return 0", tt.name, w.Body.String())
		}
		if tt.status == http.StatusUnauthorized && w.Header().Get("WWW-Authenticate") == "" {
			t.Errorf("%s: 401 without WWW-Authenticate", tt.name)
		}
		if tt.logID != "" && !strings.Contains(f.logs.String(), "id="+tt.logID) {
			t.Errorf("%s: logs lack %s:\n%s", tt.name, tt.logID, f.logs.String())
		}
		if got := f.title(t); got != "<none>" {
			t.Errorf("%s: a refused update set the title to %q", tt.name, got)
		}
		if strings.Contains(f.logs.String(), "secret") || strings.Contains(f.logs.String(), "adminpw") {
			t.Errorf("%s: the password was logged", tt.name)
		}
	}
}

func TestWindows1252HighRange(t *testing.T) {
	// The WHATWG index for windows-1252, bytes 0x80 to 0x9F; the five
	// undefined bytes are their C1 controls.
	want := []rune{
		0x20AC, 0x0081, 0x201A, 0x0192, 0x201E, 0x2026, 0x2020, 0x2021,
		0x02C6, 0x2030, 0x0160, 0x2039, 0x0152, 0x008D, 0x017D, 0x008F,
		0x0090, 0x2018, 0x2019, 0x201C, 0x201D, 0x2022, 0x2013, 0x2014,
		0x02DC, 0x2122, 0x0161, 0x203A, 0x0153, 0x009D, 0x017E, 0x0178,
	}
	for i, w := range want {
		c := byte(0x80 + i)
		for _, charset := range []string{"ISO-8859-1", "latin1", "latin-1", "windows-1252", "cp1252", ""} {
			got, ok := decode(string([]byte{'a', c, 'b'}), charset)
			if !ok || got != "a"+string(w)+"b" {
				t.Errorf("decode(0x%02X, %q) = %q, %v; want U+%04X", c, charset, got, ok, w)
			}
		}
	}
	// Bytes outside that range are the code point with the same value.
	if got, _ := decode("\x7f\xa0\xe9\xff", "latin1"); got != "\u007f\u00a0\u00e9\u00ff" {
		t.Errorf("decode of bytes outside 0x80 to 0x9F = %q", got)
	}
}

func FuzzDecode(f *testing.F) {
	f.Add("Björk", "")
	f.Add("Bj\xf6rk", "latin1")
	f.Add("\xff\xfe", "UTF-8")
	f.Add("\x80\x81\x8d\x8f\x90\x9d\x9f", "ISO-8859-1")
	f.Add("\x93quoted\x94 \x96 \x85", "")
	f.Add("\x92", "windows-1252")
	f.Add("\x9c", "cp1252")
	f.Fuzz(func(t *testing.T, song, charset string) {
		got, ok := decode(song, charset)
		if ok && !utf8.ValidString(got) {
			t.Fatalf("decode(%q, %q) = %q, which is not valid UTF-8", song, charset, got)
		}
	})
}

func TestUpdateBackedOff(t *testing.T) {
	f := newFixture(t)
	q := url.Values{"mount": {"/live"}, "mode": {"updinfo"}, "song": {"x"}}.Encode()
	for range 3 {
		if w := f.update(t, http.MethodGet, q, "source", "nope"); w.Code != http.StatusUnauthorized {
			t.Fatalf("a wrong password got status %d, want 401", w.Code)
		}
	}
	w := f.update(t, http.MethodGet, q, "source", "secret")
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "2" {
		t.Errorf("status %d with Retry-After %q, want 429 with 2", w.Code, w.Header().Get("Retry-After"))
	}
	if !strings.Contains(w.Body.String(), "try again in 2 seconds") {
		t.Errorf("body = %q", w.Body.String())
	}
	if n := strings.Count(f.logs.String(), "id=SW-AUTH-BACKOFF"); n != 1 {
		t.Errorf("SW-AUTH-BACKOFF logged %d times, want once:\n%s", n, f.logs.String())
	}
	if strings.Contains(f.logs.String(), "SW-METADATA-REFUSED") {
		t.Error("a backed-off request was logged as a refusal")
	}
	if f.title(t) != "<none>" {
		t.Error("a backed-off request set the title")
	}
}

// TestUpdateExtended checks the url and json parameters RSAS added to
// /admin/metadata: url sets artwork_url, json adds fields, and the song
// parameter wins over a song in json.
func TestUpdateExtended(t *testing.T) {
	f := newFixture(t)
	q := url.Values{"mount": {"/live"}, "mode": {"updinfo"}, "song": {"Example Artist - Example Song"},
		"url":  {"https://example.com/cover.jpg"},
		"json": {`{"artist": "Example Artist", "Title": "Example Song", "year": 1997, "song": "ignored"}`}}.Encode()
	w := f.update(t, http.MethodGet, q, "source", "secret")
	if w.Code != http.StatusOK || iceReturn(t, w) != (iceresponse{Message: "The metadata was updated.", Return: 1}) {
		t.Fatalf("response = %d %q", w.Code, w.Body.String())
	}
	b := f.mounts.Lookup("/live").Feed().Metadata()
	want := []meta.Field{{Name: "artist", Value: "Example Artist"}, {Name: "artwork_url", Value: "https://example.com/cover.jpg"},
		{Name: "title", Value: "Example Song"}, {Name: "year", Value: "1997"}}
	if b.Title() != "Example Artist - Example Song" || !slices.Equal(b.Fields(), want) {
		t.Errorf("metadata = %q %v, want the song parameter and %v", b.Title(), b.Fields(), want)
	}
	if !strings.Contains(f.logs.String(), "fields=4") {
		t.Errorf("the update's field count was not logged:\n%s", f.logs.String())
	}

	for _, c := range []struct{ param, value, reason string }{
		{"json", `{"a": [1]}`, "The json parameter cannot be used: the field \"a\" holds an object or a list"},
		{"json", `not json`, "The json parameter cannot be used: the JSON is not an object of fields."},
	} {
		q := url.Values{"mount": {"/live"}, "mode": {"updinfo"}, "song": {"x"}, c.param: {c.value}}.Encode()
		w := f.update(t, http.MethodGet, q, "source", "secret")
		if got := iceReturn(t, w); w.Code != http.StatusBadRequest || !strings.HasPrefix(got.Message, c.reason) {
			t.Errorf("%s=%s: %d %q, want 400 starting %q", c.param, c.value, w.Code, got.Message, c.reason)
		}
	}
	big := url.Values{"mount": {"/live"}, "mode": {"updinfo"}, "song": {"x"}, "json": {`{"a": "` + strings.Repeat("b", meta.MaxFieldBytes) + `"}`}}.Encode()
	if w := f.update(t, http.MethodGet, big, "source", "secret"); w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("an oversized json parameter got %d, want 413", w.Code)
	}
	if f.title(t) != "Example Artist - Example Song" {
		t.Errorf("a refused update changed the title to %q", f.title(t))
	}

	// An address that cannot be used costs only the image.
	q = url.Values{"mount": {"/live"}, "mode": {"updinfo"}, "song": {"Another Song"}, "url": {"ftp://example.com/a.jpg"}}.Encode()
	w = f.update(t, http.MethodGet, q, "source", "secret")
	const want2 = "The metadata was updated, but its image was left out. The artwork URL must be an absolute http or https URL."
	if got := iceReturn(t, w); w.Code != http.StatusOK || got.Return != 1 || got.Message != want2 {
		t.Errorf("an update with an ftp address: %d %+v, want 200, 1 and %q", w.Code, got, want2)
	}
	if f.title(t) != "Another Song" || !strings.Contains(f.logs.String(), "SW-METADATA-ART-LEFT-OUT") {
		t.Errorf("the title is %q after an update with an ftp address, and the log:\n%s", f.title(t), f.logs.String())
	}
}
