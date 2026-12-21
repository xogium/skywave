// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/auth/authtest"
	"github.com/xogium/skywave/internal/codec/mp3/mp3test"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/eventually"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/stream"
)

// hash returns a cheap argon2id hash of password.
func hash(t *testing.T, password string) string {
	t.Helper()
	h := authtest.Hash(t, password)
	return h
}

// fixture is a Service over a registry with the listed mounts /live and
// /other, whose source password is "source-pw", and its log.
type fixture struct {
	svc  *Service
	reg  *mount.Registry
	logs *bytes.Buffer
}

// newFixture returns a fixture whose administrator password is adminPW,
// or that has no administrator when adminPW is empty.
func newFixture(t *testing.T, adminPW string) *fixture {
	t.Helper()
	settings := config.DefaultMountSettings()
	settings.SourcePasswordHash = hash(t, "source-pw")
	live := config.Mount{Path: "/live", MountSettings: settings}
	live.MaxListeners = 5
	other := config.Mount{Path: "/other", MountSettings: settings}
	other.SourceUser = "other"
	reg, err := mount.NewRegistry(settings, []config.Mount{live, other}, 4)
	if err != nil {
		t.Fatal(err)
	}
	admin := config.Admin{User: "admin"}
	if adminPW != "" {
		admin.PasswordHash = hash(t, adminPW)
	}
	logs := &bytes.Buffer{}
	svc, err := New(Options{Admin: admin, Mounts: reg, Verifier: auth.NewVerifier(1),
		Listeners: func() int64 { return 7 }, MaxListeners: 100, Log: slog.New(slog.NewTextHandler(logs, nil))})
	if err != nil {
		t.Fatal(err)
	}
	return &fixture{svc: svc, reg: reg, logs: logs}
}

// do sends a request to handler, with Basic credentials unless user is
// empty, and returns the response.
func do(t *testing.T, handler http.HandlerFunc, method, target, user, password string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(context.Background(), method, target, nil)
	r.RemoteAddr = "192.0.2.10:5000"
	if user != "" {
		r.SetBasicAuth(user, password)
	}
	w := httptest.NewRecorder()
	handler(w, r)
	return w
}

// decode decodes w's JSON body into v.
func decode(t *testing.T, w *httptest.ResponseRecorder, v any) {
	t.Helper()
	if ct := w.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Errorf("Content-Type = %q, want JSON", ct)
	}
	if err := json.Unmarshal(w.Body.Bytes(), v); err != nil {
		t.Fatalf("the body is not the expected JSON (%v): %s", err, w.Body)
	}
}

func TestAuthorize(t *testing.T) {
	f := newFixture(t, "admin-pw")
	for _, tt := range []struct {
		name, target, user, password string
		status                       int
	}{
		{"server status without credentials", StatusPath, "", "", http.StatusUnauthorized},
		{"server status as administrator", StatusPath, "admin", "admin-pw", http.StatusOK},
		{"server status with a wrong password", StatusPath, "admin", "nope", http.StatusUnauthorized},
		{"server status with source credentials", StatusPath, "source", "source-pw", http.StatusUnauthorized},
		{"mount as administrator", MountPath + "?mount=/live", "admin", "admin-pw", http.StatusOK},
		{"mount with its source credentials", MountPath + "?mount=/live", "source", "source-pw", http.StatusOK},
		{"mount with another mount's source user", MountPath + "?mount=/live", "other", "source-pw", http.StatusUnauthorized},
		{"listeners with its source credentials", ListenersPath + "?mount=/other", "other", "source-pw", http.StatusOK},
	} {
		t.Run(tt.name, func(t *testing.T) {
			handler := f.svc.ServeStatus
			switch {
			case strings.HasPrefix(tt.target, MountPath+"?"):
				handler = f.svc.ServeMount
			case strings.HasPrefix(tt.target, ListenersPath):
				handler = f.svc.ServeListeners
			}
			w := do(t, handler, http.MethodGet, tt.target, tt.user, tt.password)
			if w.Code != tt.status {
				t.Fatalf("status = %d, want %d; body %s", w.Code, tt.status, w.Body)
			}
			if w.Code == http.StatusUnauthorized && !strings.HasPrefix(w.Header().Get("WWW-Authenticate"), "Basic ") {
				t.Errorf("a 401 has WWW-Authenticate %q, want a Basic challenge", w.Header().Get("WWW-Authenticate"))
			}
		})
	}
	if !strings.Contains(f.logs.String(), "SW-ADMIN-AUTH-FAILED") {
		t.Errorf("refusals were not logged with SW-ADMIN-AUTH-FAILED:\n%s", f.logs)
	}
}

func TestAdminDisabled(t *testing.T) {
	f := newFixture(t, "")
	w := do(t, f.svc.ServeStatus, http.MethodGet, StatusPath, "admin", "anything")
	var e struct{ Error string }
	decode(t, w, &e)
	if w.Code != http.StatusForbidden || !strings.Contains(e.Error, "admin.password_hash") {
		t.Errorf("without an administrator, status answers %d %q, want 403 naming admin.password_hash", w.Code, e.Error)
	}
	if !strings.Contains(f.logs.String(), "SW-ADMIN-DISABLED") {
		t.Errorf("the refusal was not logged with SW-ADMIN-DISABLED:\n%s", f.logs)
	}
	if w := do(t, f.svc.ServeMount, http.MethodGet, MountPath+"?mount=/live", "source", "source-pw"); w.Code != http.StatusOK {
		t.Errorf("without an administrator, a mount's source credentials get %d, want 200", w.Code)
	}
	if w := do(t, f.svc.ServeHealth, http.MethodGet, HealthPath, "", ""); w.Code != http.StatusOK {
		t.Errorf("health answers %d without credentials, want 200", w.Code)
	}
	if w := do(t, f.svc.ServeHealth, http.MethodHead, HealthPath, "", ""); w.Code != http.StatusOK {
		t.Errorf("HEAD of health answers %d, want 200", w.Code)
	}
	if w := do(t, f.svc.ServeHealth, http.MethodPost, HealthPath, "", ""); w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "GET, HEAD" {
		t.Errorf("POST of health answers %d allowing %q, want 405 allowing GET, HEAD", w.Code, w.Header().Get("Allow"))
	}
}

func TestRequestErrors(t *testing.T) {
	f := newFixture(t, "admin-pw")
	for _, tt := range []struct {
		name    string
		handler http.HandlerFunc
		method  string
		target  string
		status  int
		message string
	}{
		{"wrong method", f.svc.ServeMounts, http.MethodPost, MountsPath, http.StatusMethodNotAllowed, "/api/v1/mounts accepts only GET."},
		{"missing mount", f.svc.ServeMount, http.MethodGet, MountPath, http.StatusBadRequest, "The mount parameter is missing."},
		{"unknown mount", f.svc.ServeListeners, http.MethodGet, ListenersPath + "?mount=/nope", http.StatusNotFound, "There is no mount at /nope."},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := do(t, tt.handler, tt.method, tt.target, "admin", "admin-pw")
			var e struct{ Error string }
			decode(t, w, &e)
			if w.Code != tt.status || e.Error != tt.message {
				t.Errorf("answer = %d %q, want %d %q", w.Code, e.Error, tt.status, tt.message)
			}
		})
	}
}

func TestDescriptions(t *testing.T) {
	f := newFixture(t, "admin-pw")
	live := f.reg.Lookup("/live")
	src, err := live.Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	src.Identify("192.0.2.20:6000", "encoder/1")
	src.SetTiming(mount.Timing{Audio: 90 * time.Second, Speed: 1.0004, Burst: 1500 * time.Millisecond,
		PeakBurst: 2 * time.Second, Estimated: true, DriftPPM: 42.04, Jitter: 3250 * time.Microsecond, Silence: 31500 * time.Millisecond})
	src.WriteMedia([]byte("frame"), true, stream.Media{Samples: 66150, Rate: 44100})
	src.SetDejitter(func() mount.Dejitter {
		return mount.Dejitter{Target: 2 * time.Second, Depth: 1250 * time.Millisecond, Underruns: 1}
	})
	src.SetLink(func() mount.Link {
		return mount.Link{RTT: 12345 * time.Microsecond, Latency: 120 * time.Millisecond, Received: 900, Lost: 7, Retransmitted: 6, Dropped: 1}
	})
	l := mount.NewListener("192.0.2.30:7000", "player/1", func(error) {})
	if !live.AddListener(l) {
		t.Fatal("AddListener refused a listener")
	}
	l.AddSent(1234)

	var st ServerStatus
	decode(t, do(t, f.svc.ServeStatus, http.MethodGet, StatusPath, "admin", "admin-pw"), &st)
	if st.Listeners != 7 || st.MaxListeners != 100 || st.Mounts != 2 || st.Version == "" || st.Started.IsZero() {
		t.Errorf("status = %+v", st)
	}

	var list MountList
	decode(t, do(t, f.svc.ServeMounts, http.MethodGet, MountsPath, "admin", "admin-pw"), &list)
	if len(list.Mounts) != 2 || list.Mounts[0].Path != "/live" || list.Mounts[1].Path != "/other" {
		t.Fatalf("mounts = %+v, want /live and /other in order", list.Mounts)
	}
	m := list.Mounts[0]
	if !m.Listed || m.ContentType != "audio/mpeg" || m.Listeners != 1 || m.MaxListeners != 5 || m.Source == nil || m.MediaSeconds != 1.5 {
		t.Fatalf("/live = %+v", m)
	}
	if m.Source.Remote != "192.0.2.20:6000" || m.Source.UserAgent != "encoder/1" || m.Source.ContentType != "audio/mpeg" || m.Source.Connected.IsZero() {
		t.Errorf("/live's source = %+v", *m.Source)
	}
	if tm := m.Source.Timing; tm == nil || tm.AudioSeconds != 90 || tm.Speed != 1 || tm.BurstSeconds != 1.5 || tm.PeakBurstSeconds != 2 ||
		tm.DriftPPM == nil || *tm.DriftPPM != 42 || tm.JitterMS == nil || *tm.JitterMS != 3.3 || tm.SilenceSeconds != 31.5 {
		t.Errorf("/live's source timing = %+v", tm)
	}
	if d := m.Source.Dejitter; d == nil || d.TargetSeconds != 2 || d.DepthSeconds != 1.25 || d.Underruns != 1 {
		t.Errorf("/live's source de-jitter buffer = %+v", d)
	}
	if l := m.Source.SRT; l == nil || l.RTTMS != 12.345 || l.LatencyMS != 120 || l.PacketsReceived != 900 || l.PacketsLost != 7 ||
		l.PacketsRetransmitted != 6 || l.PacketsDropped != 1 {
		t.Errorf("/live's source SRT link = %+v", l)
	}
	if list.Mounts[1].Source != nil || list.Mounts[1].ContentType != "" {
		t.Errorf("/other, which has no source, = %+v", list.Mounts[1])
	}

	var ls ListenerList
	decode(t, do(t, f.svc.ServeListeners, http.MethodGet, ListenersPath+"?mount=/live", "admin", "admin-pw"), &ls)
	if ls.Mount != "/live" || len(ls.Listeners) != 1 {
		t.Fatalf("listeners = %+v", ls)
	}
	if got := ls.Listeners[0]; got.ID != l.ID() || got.Remote != "192.0.2.30:7000" || got.UserAgent != "player/1" || got.BytesSent != 1234 {
		t.Errorf("listener = %+v", got)
	}
}

// TestDescribeFallbackFile checks that a mount playing its fallback file
// says so, with the file's name and not where it is.
func TestDescribeFallbackFile(t *testing.T) {
	f := newFixture(t, "admin-pw")
	path := filepath.Join(t.TempDir(), "back.mp3")
	if err := os.WriteFile(path, bytes.Repeat(mp3test.Frame(1), 50), 0o600); err != nil {
		t.Fatal(err)
	}
	live := f.reg.Lookup("/live").Config()
	live.FallbackFile = path
	u, err := f.reg.Prepare(live.MountSettings, []config.Mount{live}, 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	f.reg.Start(ctx, slog.New(slog.DiscardHandler), observe.NoEvents{})
	t.Cleanup(func() {
		cancel()
		f.reg.Wait()
	})
	f.reg.Apply(u)
	eventually.True(t, 5*time.Second, "the mount to play its file", func() bool {
		return f.reg.Lookup("/live").Status().PlayingFallbackFile
	})
	w := do(t, f.svc.ServeMount, http.MethodGet, MountPath+"?mount=/live", "admin", "admin-pw")
	for _, want := range []string{`"fallback": ""`, `"fallback_file": "back.mp3"`, `"playing_fallback": true`, `"playing_fallback_file": true`} {
		if !strings.Contains(w.Body.String(), want) && !strings.Contains(w.Body.String(), strings.Replace(want, ": ", ":", 1)) {
			t.Errorf("the description lacks %s:\n%s", want, w.Body)
		}
	}
	if strings.Contains(w.Body.String(), filepath.Dir(path)) {
		t.Errorf("the description says where the file is:\n%s", w.Body)
	}
}

func TestActions(t *testing.T) {
	f := newFixture(t, "admin-pw")
	live := f.reg.Lookup("/live")
	var srcCause error
	src, err := live.Attach("audio/mpeg", func(err error) { srcCause = err })
	if err != nil {
		t.Fatal(err)
	}
	src.Write([]byte("frame"))
	var kicked error
	l := mount.NewListener("192.0.2.30:7000", "player/1", func(err error) { kicked = err })
	if !live.AddListener(l) {
		t.Fatal("AddListener refused a listener")
	}
	id := strconv.FormatUint(l.ID(), 10)

	for _, tt := range []struct {
		name    string
		handler http.HandlerFunc
		target  string
		status  int
		message string
	}{
		{"kick an unknown listener", f.svc.ServeKickListener, KickListenerPath + "?mount=/live&id=999", http.StatusNotFound, "The mount /live has no listener with the ID 999."},
		{"kick with a bad id", f.svc.ServeKickListener, KickListenerPath + "?mount=/live&id=x", http.StatusBadRequest, "The id parameter must be a listener ID, as GET /api/v1/listeners lists them."},
		{"kick a listener", f.svc.ServeKickListener, KickListenerPath + "?mount=/live&id=" + id, http.StatusOK, "The listener " + id + " was disconnected from /live."},
		{"title without song", f.svc.ServeMetadata, MetadataPath + "?mount=/live", http.StatusBadRequest, "The update has no song, and no artist or title to make one from."},
		{"title", f.svc.ServeMetadata, MetadataPath + "?mount=/live&song=Artist%20-%20Song", http.StatusOK, "The metadata of /live was updated."},
		{"title of a mount without a source", f.svc.ServeMetadata, MetadataPath + "?mount=/other&song=x", http.StatusConflict, "The mount /other has no source, so its metadata cannot be updated."},
		{"mid-roll without files", f.svc.ServeMidroll, MidrollPath + "?mount=/live", http.StatusConflict, "No file was started on /live, because the mount has no midroll_files."},
		{"kill the source", f.svc.ServeKillSource, KillSourcePath + "?mount=/live", http.StatusOK, "The source of /live was disconnected."},
		{"kill a missing source", f.svc.ServeKillSource, KillSourcePath + "?mount=/other", http.StatusConflict, "The mount /other has no source."},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := do(t, tt.handler, http.MethodPost, tt.target, "admin", "admin-pw")
			var body struct{ Message, Error string }
			decode(t, w, &body)
			if got := body.Message + body.Error; w.Code != tt.status || got != tt.message {
				t.Errorf("answer = %d %q, want %d %q", w.Code, got, tt.status, tt.message)
			}
		})
	}
	if !errors.Is(kicked, mount.ErrKicked) {
		t.Errorf("the kicked listener was stopped with %v, want ErrKicked", kicked)
	}
	if !errors.Is(srcCause, mount.ErrKilled) {
		t.Errorf("the source was stopped with %v, want ErrKilled", srcCause)
	}
	if b := live.Output().Metadata(); b == nil || b.Title() != "Artist - Song" {
		t.Errorf("the title is %v, want Artist - Song", b)
	}
	if w := do(t, f.svc.ServeKillSource, http.MethodGet, KillSourcePath+"?mount=/live", "admin", "admin-pw"); w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != http.MethodPost {
		t.Errorf("a GET to kill-source answers %d with Allow %q, want 405 with Allow POST", w.Code, w.Header().Get("Allow"))
	}
	src.Close()
}

func TestActionFormBody(t *testing.T) {
	f := newFixture(t, "admin-pw")
	live := f.reg.Lookup("/live")
	src, err := live.Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	src.Write([]byte("frame"))
	r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, MetadataPath, strings.NewReader("mount=%2Flive&song=From+a+form"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.SetBasicAuth("source", "source-pw")
	w := httptest.NewRecorder()
	f.svc.ServeMetadata(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("a form-encoded title update answered %d: %s", w.Code, w.Body)
	}
	if b := live.Output().Metadata(); b == nil || b.Title() != "From a form" {
		t.Errorf("the title is %v, want From a form", b)
	}
}

func TestMove(t *testing.T) {
	f := newFixture(t, "admin-pw")
	live, other := f.reg.Lookup("/live"), f.reg.Lookup("/other")
	const key = "codec=mpeg mpeg_version=1 layer=3 sample_rate=44100 channels=2"
	for _, m := range []*mount.Mount{live, other} {
		src, err := m.Attach("audio/mpeg", func(error) {})
		if err != nil {
			t.Fatal(err)
		}
		defer src.Close()
		src.SetKey(key)
		src.Write([]byte("frame"))
	}
	for range 2 {
		if !live.AddListener(mount.NewListener("192.0.2.30:7000", "player", func(error) {})) {
			t.Fatal("AddListener refused a listener")
		}
	}
	for _, tt := range []struct {
		name, target string
		status       int
		message      string
	}{
		{"no destination", MovePath + "?mount=/live", http.StatusBadRequest, "The destination parameter is missing."},
		{"unknown destination", MovePath + "?mount=/live&destination=/nope", http.StatusNotFound, "There is no mount at /nope."},
		{"same mount", MovePath + "?mount=/live&destination=/live", http.StatusBadRequest, "The listeners of /live cannot be moved to the same mount."},
		{"move", MovePath + "?mount=/live&destination=/other", http.StatusOK, "2 listeners were moved from /live to /other."},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := do(t, f.svc.ServeMove, http.MethodPost, tt.target, "admin", "admin-pw")
			var body struct {
				Message, Error string
				Moved, Stayed  int
			}
			decode(t, w, &body)
			if got := body.Message + body.Error; w.Code != tt.status || got != tt.message {
				t.Errorf("answer = %d %q, want %d %q", w.Code, got, tt.status, tt.message)
			}
		})
	}
	if other.Listeners() != 2 || live.Listeners() != 0 {
		t.Errorf("after the move /other counts %d listeners and /live %d", other.Listeners(), live.Listeners())
	}
}

func TestApplySettings(t *testing.T) {
	f := newFixture(t, "admin-pw")
	same, err := f.svc.Prepare(config.Admin{User: "admin", PasswordHash: f.svc.settings.Load().adminText}, 100, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if same.adminHash != f.svc.settings.Load().adminHash {
		t.Error("an unchanged password hash was parsed again")
	}
	if _, err := f.svc.Prepare(config.Admin{User: "admin", PasswordHash: "not a hash"}, 100, 10*time.Second); err == nil {
		t.Error("Prepare accepted an invalid hash")
	}

	l, err := f.svc.Prepare(config.Admin{User: "root", PasswordHash: hash(t, "new-pw")}, 50, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	f.svc.Apply(l)
	for _, tt := range []struct {
		user, password string
		status         int
	}{
		{"admin", "admin-pw", http.StatusUnauthorized},
		{"root", "new-pw", http.StatusOK},
	} {
		if w := do(t, f.svc.ServeStatus, http.MethodGet, StatusPath, tt.user, tt.password); w.Code != tt.status {
			t.Errorf("as %s: status %d, want %d", tt.user, w.Code, tt.status)
		}
	}
	var st ServerStatus
	decode(t, do(t, f.svc.ServeStatus, http.MethodGet, StatusPath, "root", "new-pw"), &st)
	if st.MaxListeners != 50 {
		t.Errorf("max_listeners = %d, want 50", st.MaxListeners)
	}

	// Without a password hash, no administrator exists.
	l, err = f.svc.Prepare(config.Admin{User: "root"}, 50, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	f.svc.Apply(l)
	if w := do(t, f.svc.ServeStatus, http.MethodGet, StatusPath, "root", "new-pw"); w.Code != http.StatusForbidden {
		t.Errorf("status %d without an administrator, want 403", w.Code)
	}
}

func TestReload(t *testing.T) {
	f := newFixture(t, "admin-pw")
	if w := do(t, f.svc.ServeReload, http.MethodPost, ReloadPath, "admin", "admin-pw"); w.Code != http.StatusServiceUnavailable {
		t.Errorf("status %d without a Reloader, want 503", w.Code)
	}
	var problems []string
	f.svc.opt.Reload = func(context.Context) (Reloaded, []string, error) {
		if problems != nil {
			return Reloaded{}, problems, nil
		}
		return Reloaded{MountsAdded: []string{"/new"}}, nil, nil
	}
	if w := do(t, f.svc.ServeReload, http.MethodGet, ReloadPath, "admin", "admin-pw"); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET got %d", w.Code)
	}
	if w := do(t, f.svc.ServeReload, http.MethodPost, ReloadPath, "source", "source-pw"); w.Code != http.StatusUnauthorized {
		t.Errorf("source credentials got %d", w.Code)
	}
	var ok Reloaded
	w := do(t, f.svc.ServeReload, http.MethodPost, ReloadPath, "admin", "admin-pw")
	decode(t, w, &ok)
	if w.Code != http.StatusOK || ok.Message != "The configuration was reloaded." || len(ok.MountsAdded) != 1 || ok.ListenAdded == nil {
		t.Errorf("answer = %d %+v", w.Code, ok)
	}
	if !strings.Contains(w.Body.String(), `"mounts_removed": []`) {
		t.Errorf("empty lists are not empty arrays: %s", w.Body.String())
	}

	problems = []string{"The first problem.", "The second problem."}
	var rej ReloadRejected
	w = do(t, f.svc.ServeReload, http.MethodPost, ReloadPath, "admin", "admin-pw")
	decode(t, w, &rej)
	if w.Code != http.StatusUnprocessableEntity || len(rej.Problems) != 2 || rej.Error == "" {
		t.Errorf("answer = %d %+v", w.Code, rej)
	}
}

// TestMoveBySource checks that a mount's source credentials move its
// listeners only to a mount that accepts the same credentials: the
// listeners join the destination without passing its access rules, so
// moving them into a mount that needs a login, or has other source
// credentials, needs the administrator.
func TestMoveBySource(t *testing.T) {
	users := filepath.Join(t.TempDir(), "users")
	if err := os.WriteFile(users, []byte("alice:"+hash(t, "wonderland")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	settings := config.DefaultMountSettings()
	settings.SourcePasswordHash = hash(t, "public-pw")
	public := config.Mount{Path: "/public", MountSettings: settings}
	shared := config.Mount{Path: "/shared", MountSettings: settings}
	private := config.Mount{Path: "/private", MountSettings: settings}
	private.SourcePasswordHash = hash(t, "private-pw")
	private.ListenerUsersFile = users
	reg, err := mount.NewRegistry(settings, []config.Mount{public, shared, private}, 4)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := New(Options{Admin: config.Admin{User: "admin", PasswordHash: hash(t, "admin-pw")}, Mounts: reg, Verifier: auth.NewVerifier(1),
		Listeners: func() int64 { return 0 }, MaxListeners: 100, Log: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/public", "/shared", "/private"} {
		src, err := reg.Lookup(path).Attach("audio/mpeg", func(error) {})
		if err != nil {
			t.Fatal(err)
		}
		defer src.Close()
		src.SetKey("codec=mpeg mpeg_version=1 layer=3 sample_rate=44100 channels=2")
		src.Write([]byte("frame"))
	}
	pub, priv := reg.Lookup("/public"), reg.Lookup("/private")
	if !pub.AddListener(mount.NewListener("192.0.2.30:7000", "player", func(error) {})) {
		t.Fatal("AddListener refused a listener")
	}

	w := do(t, svc.ServeMove, http.MethodPost, MovePath+"?mount=/public&destination=/private", "source", "public-pw")
	if w.Code != http.StatusForbidden || priv.Listeners() != 0 || pub.Listeners() != 1 {
		t.Fatalf("the source of /public moving into /private got %d; /private counts %d listeners, /public %d", w.Code, priv.Listeners(), pub.Listeners())
	}
	w = do(t, svc.ServeMove, http.MethodPost, MovePath+"?mount=/public&destination=/shared", "source", "public-pw")
	if w.Code != http.StatusOK || reg.Lookup("/shared").Listeners() != 1 {
		t.Fatalf("the source of /public moving into /shared, with the same credentials, got %d", w.Code)
	}
	w = do(t, svc.ServeMove, http.MethodPost, MovePath+"?mount=/shared&destination=/private", "admin", "admin-pw")
	if w.Code != http.StatusOK || priv.Listeners() != 1 {
		t.Fatalf("the administrator moving into /private got %d; /private counts %d listeners", w.Code, priv.Listeners())
	}
}

// TestActionCredentials checks who may act on a mount: another mount's
// source credentials are refused, a user name that is the
// administrator's is checked only against the administrator's password
// even when a mount's source user has the same name, and methods other
// than POST, HEAD and OPTIONS included, change nothing.
func TestActionCredentials(t *testing.T) {
	settings := config.DefaultMountSettings()
	settings.SourcePasswordHash = hash(t, "source-pw")
	live := config.Mount{Path: "/live", MountSettings: settings}
	clash := config.Mount{Path: "/clash", MountSettings: settings}
	clash.SourceUser = "admin"
	clash.SourcePasswordHash = hash(t, "clash-pw")
	reg, err := mount.NewRegistry(settings, []config.Mount{live, clash}, 0)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := New(Options{Admin: config.Admin{User: "admin", PasswordHash: hash(t, "admin-pw")}, Mounts: reg, Verifier: auth.NewVerifier(1),
		Listeners: func() int64 { return 0 }, MaxListeners: 100, Log: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/live", "/clash"} {
		src, err := reg.Lookup(path).Attach("audio/mpeg", func(error) {})
		if err != nil {
			t.Fatal(err)
		}
		defer src.Close()
	}
	for _, tt := range []struct {
		name, method, target, user, password string
		status                               int
	}{
		{"another mount's source credentials", http.MethodPost, KillSourcePath + "?mount=/clash", "source", "source-pw", http.StatusUnauthorized},
		{"the administrator's name with a source's password", http.MethodPost, KillSourcePath + "?mount=/clash", "admin", "clash-pw", http.StatusUnauthorized},
		{"HEAD", http.MethodHead, KillSourcePath + "?mount=/live", "admin", "admin-pw", http.StatusMethodNotAllowed},
		{"OPTIONS", http.MethodOptions, KillSourcePath + "?mount=/live", "admin", "admin-pw", http.StatusMethodNotAllowed},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := do(t, svc.ServeKillSource, tt.method, tt.target, tt.user, tt.password)
			if w.Code != tt.status {
				t.Errorf("answer = %d, want %d; body %s", w.Code, tt.status, w.Body)
			}
		})
	}
	for _, path := range []string{"/live", "/clash"} {
		if reg.Lookup(path).Feed() == nil {
			t.Errorf("the source of %s was disconnected by a refused request", path)
		}
	}
}
