// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package icecastcompat

import (
	"bytes"
	"context"
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/observe"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// fixture is a handler over one listed mount at /live, with a source
// attached, whose source password is "secret".
type fixture struct {
	handler *Handler
	mounts  *mount.Registry
	logs    *syncBuffer
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	hash, err := auth.HashPassword([]byte("secret"), auth.Params{Memory: 64, Time: 1, Threads: 1, SaltLen: 16, KeyLen: 32}, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	settings := config.DefaultMountSettings()
	settings.SourcePasswordHash = hash
	mounts, err := mount.NewRegistry(settings, []config.Mount{{Path: "/live", MountSettings: settings}, {Path: "/idle", MountSettings: settings}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	src, err := mounts.Lookup("/live").Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { src.Close() })
	logs := &syncBuffer{}
	return &fixture{handler: NewHandler(auth.NewVerifier(1), mounts, observe.NewLogger(logs, observe.Options{})), mounts: mounts, logs: logs}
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

func (f *fixture) title(t *testing.T) string {
	t.Helper()
	b := f.mounts.Lookup("/live").Current().Metadata()
	if b == nil {
		return "<none>"
	}
	return b.Title()
}

func TestUpdateTitle(t *testing.T) {
	f := newFixture(t)
	q := url.Values{"mount": {"/live"}, "mode": {"updinfo"}, "song": {"Guns N' Roses - Don't Cry"}}.Encode()
	w := f.update(t, http.MethodGet, q, "source", "secret")
	if w.Code != http.StatusOK || w.Body.String() != "The title was updated.\n" {
		t.Fatalf("response = %d %q", w.Code, w.Body.String())
	}
	if got := f.title(t); got != "Guns N' Roses - Don't Cry" {
		t.Errorf("title = %q", got)
	}
	if !strings.Contains(f.logs.String(), `INFO The mount's title was updated. mount=/live`) || !strings.Contains(f.logs.String(), "user_agent=test-encoder") {
		t.Errorf("logs lack the update:\n%s", f.logs.String())
	}

	// The same title again keeps the block, so listeners do not get it
	// twice.
	before := f.mounts.Lookup("/live").Current().Metadata()
	f.update(t, http.MethodGet, q, "source", "secret")
	if f.mounts.Lookup("/live").Current().Metadata() != before {
		t.Error("an unchanged title replaced the block")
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
		if tt.status == http.StatusUnauthorized && w.Header().Get("WWW-Authenticate") == "" {
			t.Errorf("%s: 401 without WWW-Authenticate", tt.name)
		}
		if tt.logID != "" && !strings.Contains(f.logs.String(), "id="+tt.logID) {
			t.Errorf("%s: logs lack %s:\n%s", tt.name, tt.logID, f.logs.String())
		}
		if got := f.title(t); got != "<none>" {
			t.Errorf("%s: a refused update set the title to %q", tt.name, got)
		}
		if strings.Contains(f.logs.String(), "secret") {
			t.Errorf("%s: the password was logged", tt.name)
		}
	}
}

func FuzzDecode(f *testing.F) {
	f.Add("Björk", "")
	f.Add("Bj\xf6rk", "latin1")
	f.Add("\xff\xfe", "UTF-8")
	f.Fuzz(func(t *testing.T, song, charset string) {
		got, ok := decode(song, charset)
		if ok && !utf8.ValidString(got) {
			t.Fatalf("decode(%q, %q) = %q, which is not valid UTF-8", song, charset, got)
		}
	})
}
