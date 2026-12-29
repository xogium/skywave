// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package httpstream

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/codec/ogg/oggtest"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/eventually"
	"github.com/xogium/skywave/internal/hls/hlstest"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/observe/observetest"
	"github.com/xogium/skywave/internal/stream"
)

// hlsHarness serves one mount's HLS playlist and segments.
type hlsHarness struct {
	handler *Handler
	mount   *mount.Mount
	srv     *httptest.Server
	logs    *observetest.Logs
}

// newHLSHarness serves the HLS endpoints of a mount at /live with
// one-second segments, as changed by change, to at most serverMax
// listeners.
func newHLSHarness(t *testing.T, serverMax int, change func(*config.Mount)) *hlsHarness {
	t.Helper()
	return newHLSHarnessFor(t, testMountWith(t, func(mc *config.Mount) {
		mc.HLSSegment = config.Duration(time.Second)
		mc.HLSWindow = 3
		change(mc)
	}), serverMax)
}

// newHLSHarnessFor serves the HLS endpoints of m, a mount at /live.
func newHLSHarnessFor(t *testing.T, m *mount.Mount, serverMax int) *hlsHarness {
	t.Helper()
	h := &hlsHarness{mount: m, logs: &observetest.Logs{}}
	log := observe.NewLogger(h.logs, observe.Options{Level: slog.LevelDebug})
	h.handler = NewHandler(Options{WriteTimeout: 5 * time.Second, MaxListeners: serverMax}, auth.NewVerifier(2), &observe.Counters{}, log)
	life, cancel := context.WithCancel(context.Background())
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/live/hls.m3u8", r.URL.Path == "/live/hls-rewind.m3u8":
			h.handler.ServeHLSPlaylist(life, w, r, m, strings.HasSuffix(r.URL.Path, "/hls-rewind.m3u8"))
		case strings.HasPrefix(r.URL.Path, "/hls/live/"):
			h.handler.ServeHLSSegment(w, r, m, strings.TrimPrefix(r.URL.Path, "/hls/live/"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(func() {
		cancel()
		h.srv.Close()
		h.handler.Wait()
	})
	return h
}

// response is what a request got.
type response struct {
	status int
	header http.Header
	body   []byte
}

// get requests rawURL, relative to the harness's server, with the
// headers given as name, value pairs.
func (h *hlsHarness) get(t *testing.T, method, rawURL string, headers ...string) response {
	t.Helper()
	u, err := url.Parse(h.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	u, err = u.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, u.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("User-Agent", "test-player")
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := h.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Error(err)
		}
	}()
	if cache := resp.Header.Get("Cache-Control"); resp.StatusCode != http.StatusOK && cache != "no-store" {
		t.Errorf("%s %s answered %d with Cache-Control %q, want no-store", method, rawURL, resp.StatusCode, cache)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response{status: resp.StatusCode, header: resp.Header, body: body}
}

// adts returns an AAC LC frame at 44.1 kHz in stereo of 100 bytes.
func adts(fill byte) []byte {
	f := bytes.Repeat([]byte{fill}, 100)
	f[0], f[1], f[2], f[3], f[4], f[5], f[6] = 0xFF, 0xF1, 1<<6|4<<2, 2<<6, 100>>3, (100&7)<<5|0x1F, 0xFC
	return f
}

// writeSegments attaches an AAC source to m and writes enough frames for
// n one-second segments and the first two of the next, since a full
// segment is cut once two frames follow it.
func writeSegments(t *testing.T, m *mount.Mount, n int) *mount.Source {
	t.Helper()
	src, err := m.Attach("audio/aac", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(src.Close)
	// 43 frames of 1024 samples fit in one second at 44.1 kHz.
	for i := range 43*n + 2 {
		src.WriteMedia(adts(byte(i)), true, stream.Media{Samples: 1024, Rate: 44100})
	}
	return src
}

// open loads the mount's playlist as a new player would, and returns the
// media playlist URL with its session.
func (h *hlsHarness) open(t *testing.T, headers ...string) string {
	t.Helper()
	r := h.get(t, http.MethodGet, "/live/hls.m3u8", headers...)
	if r.status != http.StatusOK {
		t.Fatalf("the playlist answered %d: %s", r.status, r.body)
	}
	v := hlstest.CheckMultivariant(t, r.body)
	if got := r.header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("the multivariant playlist, which holds a session, has Cache-Control %q, want no-store", got)
	}
	return "/live/" + v.URI
}

func TestHLSPlaylistAndSegments(t *testing.T) {
	h := newHLSHarness(t, 100, func(*config.Mount) {})
	writeSegments(t, h.mount, 4)
	variant := h.open(t)
	if !strings.HasPrefix(variant, "/live/hls.m3u8?session=") {
		t.Fatalf("variant URL %q", variant)
	}
	r := h.get(t, http.MethodGet, variant)
	if r.status != http.StatusOK || r.header.Get("Content-Type") != "application/vnd.apple.mpegurl" || r.header.Get("Cache-Control") != "max-age=1" {
		t.Fatalf("media playlist: %d %v", r.status, r.header)
	}
	if got := r.header.Get("Access-Control-Allow-Origin"); got != "*" {
		t.Errorf("media playlist has Access-Control-Allow-Origin %q, want *", got)
	}
	media := hlstest.CheckMedia(t, r.body)
	// Three segments of 0.998 s last less than three target durations.
	if media.Target != 1 || len(media.Segments) != 4 {
		t.Fatalf("media playlist %+v, want target 1 and 4 segments", media)
	}
	snap := h.mount.HLS()
	for _, s := range media.Segments {
		if !strings.HasPrefix(s.URI, "../hls/live/") || strings.Contains(s.URI, "session") {
			t.Errorf("segment URI %q, want ../hls/live/ and no session on an open mount", s.URI)
		}
		seg := h.get(t, http.MethodGet, "/live/"+s.URI)
		if seg.status != http.StatusOK || seg.header.Get("Content-Type") != "audio/aac" || seg.header.Get("Cache-Control") != "public, max-age=7" {
			t.Errorf("segment %s: %d %v", s.URI, seg.status, seg.header)
		}
		if got := seg.header.Get("Access-Control-Allow-Origin"); got != "*" {
			t.Errorf("segment %s has Access-Control-Allow-Origin %q, want *", s.URI, got)
		}
		if !bytes.Equal(seg.body, snap.Segment(s.Seq).Data) {
			t.Errorf("segment %s is not the segment cut", s.URI)
		}
		hlstest.Timestamp(t, seg.body)
	}
	if n := h.mount.Listeners(); n != 1 {
		t.Errorf("%d listeners after one player's requests, want 1", n)
	}
	if l := h.mount.ListListeners(); len(l) != 1 || l[0].UserAgent != "test-player" {
		t.Errorf("listeners %+v", l)
	}
	again := h.get(t, http.MethodGet, variant)
	hlstest.CheckReload(t, media, hlstest.CheckMedia(t, again.body))
	if n := h.mount.Listeners(); n != 1 {
		t.Errorf("%d listeners after a reload, want 1", n)
	}
	for _, c := range []struct{ path, want string }{
		{"/hls/live/1.mp3", "404"},
		{"/hls/live/x.aac", "404"},
		{"/hls/live/" + strconv.FormatUint(snap.Segments[0].Seq-1, 10) + ".aac", "404"},
	} {
		if r := h.get(t, http.MethodGet, c.path); strconv.Itoa(r.status) != c.want {
			t.Errorf("%s answered %d, want %s", c.path, r.status, c.want)
		}
	}
	if r := h.get(t, http.MethodPost, "/live/hls.m3u8"); r.status != http.StatusMethodNotAllowed || r.header.Get("Allow") != "GET, HEAD" {
		t.Errorf("POST answered %d %v", r.status, r.header)
	}
	if r := h.get(t, http.MethodHead, "/live/hls.m3u8"); r.status != http.StatusOK || h.mount.Listeners() != 1 {
		t.Errorf("HEAD answered %d and left %d listeners, want 200 and 1", r.status, h.mount.Listeners())
	}
}

func TestHLSUnavailable(t *testing.T) {
	h := newHLSHarness(t, 100, func(*config.Mount) {})
	want := func(what, substr string) {
		t.Helper()
		r := h.get(t, http.MethodGet, "/live/hls.m3u8")
		if r.status != http.StatusNotFound || !strings.Contains(string(r.body), substr) {
			t.Errorf("%s: %d %q, want 404 with %q", what, r.status, r.body, substr)
		}
		if n := h.mount.Listeners(); n != 0 {
			t.Errorf("%s: %d listeners, want 0", what, n)
		}
	}
	want("no source", "no source")
	src, err := h.mount.Attach("audio/aac", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	src.WriteMedia(adts(0), true, stream.Media{Samples: 1024, Rate: 44100})
	want("no segment", "no HLS segment yet")
	src.Close()
	ogg, err := h.mount.Attach("application/ogg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer ogg.Close()
	ogg.WriteMedia(oggtest.Page(1, 0, 2, 0, false, append([]byte("\x01vorbis"), make([]byte, 23)...)), false, stream.Media{})
	ogg.WriteMedia(oggtest.Page(1, 1, 0, 0, false, []byte{0}), true, stream.Media{})
	want("Ogg Vorbis", "(Ogg Vorbis) cannot be served over HLS")

	off := newHLSHarness(t, 100, func(mc *config.Mount) { mc.HLS = false })
	writeSegments(t, off.mount, 2)
	if r := off.get(t, http.MethodGet, "/live/hls.m3u8"); r.status != http.StatusNotFound || !strings.Contains(string(r.body), "turned off") {
		t.Errorf("hls = false: %d %q", r.status, r.body)
	}
}

// TestHLSOffAir checks that the playlist of a mount whose stream ended is
// answered with 404, for new players and for sessions, once the segments
// it lists are as old as they are long, while the rewind playlist stays.
func TestHLSOffAir(t *testing.T) {
	h := newHLSHarness(t, 100, func(mc *config.Mount) {
		mc.HLSRewind, mc.HLSRewindStorage = config.Duration(time.Minute), config.StorageMemory
	})
	src := writeSegments(t, h.mount, 4)
	variant := h.open(t)
	src.Close()
	if r := h.get(t, http.MethodGet, variant); r.status != http.StatusOK {
		t.Errorf("right after the stream ended, a session was answered %d: %s", r.status, r.body)
	}
	h.open(t)
	eventually.True(t, 10*time.Second, "the playlist to end", func() bool {
		return h.get(t, http.MethodGet, variant).status == http.StatusNotFound
	})
	if r := h.get(t, http.MethodGet, "/live/hls.m3u8"); r.status != http.StatusNotFound || !strings.Contains(string(r.body), "no source") {
		t.Errorf("a new player was answered %d %q, want 404 saying that there is no source", r.status, r.body)
	}
	if r := h.get(t, http.MethodGet, "/live/hls-rewind.m3u8"); r.status != http.StatusOK {
		t.Errorf("the rewind playlist was answered %d: %s", r.status, r.body)
	}
	writeSegments(t, h.mount, 1)
	r := h.get(t, http.MethodGet, variant)
	if m := hlstest.CheckMedia(t, r.body); r.status != http.StatusOK || len(m.Segments) != 1 {
		t.Errorf("once a source is back, the session was answered %d with %d segments, want the new one alone", r.status, len(m.Segments))
	}
}

func TestHLSRestricted(t *testing.T) {
	users := usersFile(t)
	h := newHLSHarness(t, 100, func(mc *config.Mount) { mc.ListenerUsersFile = users })
	writeSegments(t, h.mount, 4)
	if r := h.get(t, http.MethodGet, "/live/hls.m3u8"); r.status != http.StatusUnauthorized {
		t.Fatalf("without credentials: %d", r.status)
	}
	variant := h.open(t, "Authorization", "Basic YWxpY2U6d29uZGVybGFuZA==")
	// The session admits the player's later requests, which do not
	// repeat the credentials.
	r := h.get(t, http.MethodGet, variant)
	if r.status != http.StatusOK || r.header.Get("Cache-Control") != "private, max-age=1" {
		t.Fatalf("media playlist: %d %v", r.status, r.header)
	}
	media := hlstest.CheckMedia(t, r.body)
	id := strings.TrimPrefix(variant, "/live/hls.m3u8?session=")
	for _, s := range media.Segments {
		if !strings.HasSuffix(s.URI, "?session="+id) {
			t.Fatalf("segment URI %q does not carry the session", s.URI)
		}
		if seg := h.get(t, http.MethodGet, "/live/"+s.URI); seg.status != http.StatusOK || !strings.HasPrefix(seg.header.Get("Cache-Control"), "private,") {
			t.Errorf("segment with session: %d %v", seg.status, seg.header)
		}
	}
	bare, _, _ := strings.Cut(media.Segments[0].URI, "?")
	if seg := h.get(t, http.MethodGet, "/live/"+bare); seg.status != http.StatusForbidden {
		t.Errorf("a segment without a session answered %d, want 403", seg.status)
	}
	if seg := h.get(t, http.MethodGet, "/live/"+bare+"?session=AAAAAAAAAAAAAAAAAAAAAAAAAA"); seg.status != http.StatusForbidden {
		t.Errorf("a segment with an unknown session answered %d, want 403", seg.status)
	}

	// A session ID the player chose itself is never kept on a restricted
	// mount: whoever chose it could otherwise use the session a listener
	// with the right to play the mount opens under it. The player is
	// sent to the media playlist of a new session instead.
	const chosen = "BBBBBBBBBBBBBBBBBBBBBBBBBB"
	r = h.get(t, http.MethodGet, "/live/hls.m3u8?session="+chosen, "Authorization", "Basic YWxpY2U6d29uZGVybGFuZA==")
	if r.status != http.StatusOK {
		t.Fatalf("a chosen session with credentials answered %d after redirects", r.status)
	}
	if fresh := hlstest.CheckMedia(t, r.body); strings.Contains(fresh.Segments[0].URI, chosen) {
		t.Errorf("the session ID the player chose was kept: %q", fresh.Segments[0].URI)
	}
	if seg := h.get(t, http.MethodGet, "/live/"+bare+"?session="+chosen); seg.status != http.StatusForbidden {
		t.Errorf("a segment with the chosen session answered %d, want 403", seg.status)
	}

	// A session that ended is admitted again under its ID, so its
	// player's reloads keep working, but only with credentials.
	h.handler.sweep(time.Now().Add(time.Hour))
	eventually.True(t, 5*time.Second, "the session to end", func() bool { return h.mount.Listeners() == 0 })
	if r := h.get(t, http.MethodGet, variant); r.status != http.StatusUnauthorized {
		t.Errorf("an ended session without credentials answered %d, want 401", r.status)
	}
	r = h.get(t, http.MethodGet, variant, "Authorization", "Basic YWxpY2U6d29uZGVybGFuZA==")
	if r.status != http.StatusOK {
		t.Fatalf("an ended session with credentials answered %d", r.status)
	}
	if again := hlstest.CheckMedia(t, r.body); !strings.HasSuffix(again.Segments[0].URI, "?session="+id) {
		t.Errorf("the session was not resumed under its ID: %q", again.Segments[0].URI)
	}
}

// TestHLSNewSessionSurvivesSweep checks that a sweep running while a
// session starts never ends it as idle before its first request is
// counted.
func TestHLSNewSessionSurvivesSweep(t *testing.T) {
	h := newHLSHarness(t, 1000, func(*config.Mount) {})
	writeSegments(t, h.mount, 4)
	done := make(chan struct{})
	swept := make(chan struct{})
	go func() {
		defer close(swept)
		for {
			select {
			case <-done:
				return
			default:
				h.handler.sweep(time.Now())
			}
		}
	}()
	const sessions = 200
	for range sessions {
		if r := h.get(t, http.MethodGet, "/live/hls.m3u8"); r.status != http.StatusOK {
			t.Fatalf("opening a session got status %d", r.status)
		}
	}
	close(done)
	<-swept
	if strings.Contains(h.logs.String(), "stopped asking for the playlist") {
		t.Fatalf("a sweep ended a session that had just started as idle; %d of %d sessions remain", h.mount.Listeners(), sessions)
	}
}

func TestHLSSessionEnds(t *testing.T) {
	h := newHLSHarness(t, 100, func(*config.Mount) {})
	writeSegments(t, h.mount, 4)
	variant := h.open(t)
	h.handler.sweep(time.Now())
	if n := h.mount.Listeners(); n != 1 {
		t.Fatalf("a session that was just used ended: %d listeners", n)
	}
	// Ten seconds is the shortest idle time.
	h.handler.sweep(time.Now().Add(11 * time.Second))
	eventually.True(t, 5*time.Second, "the idle session to end", func() bool { return h.mount.Listeners() == 0 })
	eventually.True(t, 5*time.Second, "the end to be logged", func() bool {
		return strings.Contains(h.logs.String(), "An HLS listener's session ended because its player stopped asking for the playlist.")
	})

	// The player's next reload admits it again under the same session.
	if r := h.get(t, http.MethodGet, variant); r.status != http.StatusOK {
		t.Fatalf("an ended session's reload answered %d", r.status)
	}
	hlstest.CheckMedia(t, h.get(t, http.MethodGet, variant).body)
	list := h.mount.ListListeners()
	if len(list) != 1 || !h.mount.Kick(list[0].ID) {
		t.Fatalf("listeners %+v", list)
	}
	eventually.True(t, 5*time.Second, "the kicked session to end", func() bool { return h.mount.Listeners() == 0 })
	if r := h.get(t, http.MethodGet, variant); r.status != http.StatusForbidden || !strings.Contains(string(r.body), "administrator") {
		t.Errorf("a kicked session's reload answered %d %q, want 403", r.status, r.body)
	}
	h.handler.sweep(time.Now().Add(2 * time.Minute))
	if r := h.get(t, http.MethodGet, variant); r.status != http.StatusOK {
		t.Errorf("a kicked session's ID is still refused after a minute: %d", r.status)
	}
}

// TestHLSListenerDuration checks that a session ends once the mount's
// max_listener_duration has passed, and that its player cannot go on with
// it at its next reload.
func TestHLSListenerDuration(t *testing.T) {
	h := newHLSHarness(t, 100, func(mc *config.Mount) { mc.MaxListenerDuration = config.Duration(time.Second) })
	writeSegments(t, h.mount, 4)
	variant := h.open(t)
	eventually.True(t, 5*time.Second, "the session to end", func() bool {
		return strings.Contains(h.logs.String(), "An HLS listener's session ended because the mount's max_listener_duration has passed.")
	})
	if r := h.get(t, http.MethodGet, variant); r.status != http.StatusForbidden || !strings.Contains(string(r.body), "as long as this mount lets one listener stay") {
		t.Errorf("the session's reload answered %d %q, want 403", r.status, r.body)
	}
	h.open(t) // A new session may start.
}

func TestHLSLimits(t *testing.T) {
	h := newHLSHarness(t, 100, func(mc *config.Mount) { mc.MaxListeners = 1 })
	writeSegments(t, h.mount, 2)
	h.open(t)
	if r := h.get(t, http.MethodGet, "/live/hls.m3u8"); r.status != http.StatusServiceUnavailable {
		t.Errorf("a second session past max_listeners answered %d, want 503", r.status)
	}
	server := newHLSHarness(t, 1, func(*config.Mount) {})
	writeSegments(t, server.mount, 2)
	server.open(t)
	if r := server.get(t, http.MethodGet, "/live/hls.m3u8"); r.status != http.StatusServiceUnavailable {
		t.Errorf("a second session past server.max_listeners answered %d, want 503", r.status)
	}
	if n := server.handler.Listeners(); n != 1 {
		t.Errorf("the server counts %d listeners, want 1", n)
	}
}

// TestHLSAddressLimit checks that one address cannot hold more HLS
// sessions than server.max_listeners_per_address by asking for
// playlists without a session, which costs it no connection, and that
// the sessions it has free their places when they end.
// TestHLSAddressListsNotShared checks that shared caches may keep nothing
// of a mount that only some addresses may play: they would give it to
// the others too.
func TestHLSAddressListsNotShared(t *testing.T) {
	for name, change := range map[string]func(*config.Mount){
		"allow": func(mc *config.Mount) { mc.ListenerAllowFrom = []string{"127.0.0.0/8"} },
		"deny":  func(mc *config.Mount) { mc.ListenerDenyFrom = []string{"192.0.2.0/24"} },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHLSHarness(t, 100, func(mc *config.Mount) {
				mc.HLSPart = config.Duration(250 * time.Millisecond)
				change(mc)
			})
			writeSegments(t, h.mount, 4)
			variant := h.open(t)
			r := h.get(t, http.MethodGet, variant)
			if got := r.header.Get("Cache-Control"); got != "private, max-age=1" {
				t.Errorf("the media playlist has Cache-Control %q", got)
			}
			media := hlstest.CheckMedia(t, r.body)
			reload := h.get(t, http.MethodGet, variant+"&_HLS_msn="+strconv.FormatUint(media.Segments[2].Seq, 10))
			if got := reload.header.Get("Cache-Control"); got != "private, max-age=6" {
				t.Errorf("a blocking reload has Cache-Control %q", got)
			}
			for _, uri := range []string{media.Segments[0].URI, media.Parts[0].URI} {
				if strings.Contains(uri, "session") {
					t.Errorf("%s carries a session, which address lists do not need", uri)
				}
				if got := h.get(t, http.MethodGet, "/live/"+uri); got.status != http.StatusOK || !strings.HasPrefix(got.header.Get("Cache-Control"), "private,") {
					t.Errorf("%s answered %d with Cache-Control %q", uri, got.status, got.header.Get("Cache-Control"))
				}
			}
		})
	}
}

// TestHLSAddressRefused checks that an address that the mount's lists
// refuse gets neither segments nor parts, whose URLs carry no session
// on such a mount, nor a playlist with a session opened before a reload
// refused it.
func TestHLSAddressRefused(t *testing.T) {
	settings := func(deny ...string) config.Mount {
		return testMountWith(t, func(mc *config.Mount) {
			mc.HLSSegment, mc.HLSPart = config.Duration(time.Second), config.Duration(250*time.Millisecond)
			mc.ListenerDenyFrom = deny
		}).Config()
	}
	open := settings()
	reg, err := mount.NewRegistry(open.MountSettings, []config.Mount{open}, 0)
	if err != nil {
		t.Fatal(err)
	}
	m := reg.Lookup("/live")
	h := newHLSHarnessFor(t, m, 100)
	writeSegments(t, m, 4)
	variant := h.open(t)
	media := hlstest.CheckMedia(t, h.get(t, http.MethodGet, variant).body)
	urls := []string{variant, "/live/" + media.Segments[0].URI, "/live/" + media.Parts[0].URI}
	for _, tt := range []struct {
		deny   []string
		status int
	}{{nil, http.StatusOK}, {[]string{"127.0.0.0/8"}, http.StatusForbidden}} {
		mc := settings(tt.deny...)
		u, err := reg.Prepare(mc.MountSettings, []config.Mount{mc}, 0)
		if err != nil {
			t.Fatal(err)
		}
		reg.Apply(u)
		for _, target := range urls {
			if r := h.get(t, http.MethodGet, target); r.status != tt.status {
				t.Errorf("with listener_deny_from %v, %s answered %d, want %d", tt.deny, target, r.status, tt.status)
			}
		}
	}
}

func TestHLSAddressLimit(t *testing.T) {
	const perAddress = 3
	h := newHLSHarness(t, 100, func(*config.Mount) {})
	h.handler.SetOptions(Options{WriteTimeout: 5 * time.Second, MaxListeners: 100, MaxListenersPerAddress: perAddress})
	writeSegments(t, h.mount, 2)
	refused := 0
	for range 10 {
		if r := h.get(t, http.MethodGet, "/live/hls.m3u8"); r.status == http.StatusServiceUnavailable {
			refused++
		}
	}
	if refused != 10-perAddress || h.handler.Listeners() != perAddress {
		t.Fatalf("%d of 10 sessions were refused and %d admitted, want %d and %d", refused, h.handler.Listeners(), 10-perAddress, perAddress)
	}
	if !strings.Contains(h.logs.String(), "limit=server.max_listeners_per_address") {
		t.Errorf("logs lack the per-address refusal:\n%s", h.logs.String())
	}
	h.handler.sweep(time.Now().Add(2 * time.Minute))
	eventually.True(t, 5*time.Second, "the idle sessions to end", func() bool { return h.handler.Listeners() == 0 })
	if r := h.get(t, http.MethodGet, "/live/hls.m3u8"); r.status != http.StatusOK {
		t.Errorf("a session after the others ended answered %d, want 200", r.status)
	}
}

func TestHLSWebhook(t *testing.T) {
	hook := newFakeHook(t, func(url.Values) map[string]string {
		return map[string]string{"icecast-auth-user": "1"}
	})
	h := newHLSHarness(t, 100, func(mc *config.Mount) { mc.ListenerWebhookURL = hook.URL })
	writeSegments(t, h.mount, 4)
	variant := h.open(t)
	media := hlstest.CheckMedia(t, h.get(t, http.MethodGet, variant).body)
	for range 3 {
		h.get(t, http.MethodGet, variant)
		for _, s := range media.Segments {
			h.get(t, http.MethodGet, "/live/"+s.URI)
		}
	}
	adds := hook.actions("listener_add")
	if len(adds) != 1 {
		t.Fatalf("%d listener_add requests for one session, want 1", len(adds))
	}
	if list := h.mount.ListListeners(); len(list) != 1 || strconv.FormatUint(list[0].ID, 10) != adds[0].Get("client") {
		t.Errorf("the client sent to the webhook is not the session's listener ID: %+v %v", list, adds[0])
	}
	h.handler.sweep(time.Now().Add(time.Hour))
	eventually.True(t, 5*time.Second, "listener_remove", func() bool { return len(hook.actions("listener_remove")) == 1 })
	if got := hook.actions("listener_remove")[0].Get("client"); got != adds[0].Get("client") {
		t.Errorf("listener_remove for client %s, want %s", got, adds[0].Get("client"))
	}
}

func TestSegmentPrefix(t *testing.T) {
	for path, want := range map[string]string{
		"/live":      "../hls/live/",
		"/a/b.aac":   "../../hls/a/b.aac/",
		"/a/b/c.mp3": "../../../hls/a/b/c.mp3/",
	} {
		if got := segmentPrefix(path); got != want {
			t.Errorf("segmentPrefix(%q) = %q, want %q", path, got, want)
		}
	}
}

// FuzzHLSRequest sends the HLS handlers arbitrary segment names and
// session parameters, which come from requests, and checks that they do
// not panic and answer only with a status they document.
func FuzzHLSRequest(f *testing.F) {
	f.Add("1765000000.aac", "")
	f.Add("1.mp3", "session=AAAAAAAAAAAAAAAAAAAAAAAAAA")
	f.Add("18446744073709551616.aac", "session=%zz")
	f.Add(".aac", "session=")
	f.Add("-1.aac", "session=a&session=b")
	f.Add("1765000000.0.aac", "_HLS_msn=1765000000&_HLS_part=0")
	f.Add("1.99999.aac", "_HLS_part=1")
	m := testMountWith(f, func(mc *config.Mount) { mc.HLSSegment = config.Duration(time.Second) })
	src, err := m.Attach("audio/aac", func(error) {})
	if err != nil {
		f.Fatal(err)
	}
	defer src.Close()
	for i := range 100 {
		src.WriteMedia(adts(byte(i)), true, stream.Media{Samples: 1024, Rate: 44100})
	}
	h := NewHandler(Options{WriteTimeout: time.Second, MaxListeners: 10}, auth.NewVerifier(2), &observe.Counters{}, slog.New(slog.DiscardHandler))
	life, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		h.Wait()
	}()
	f.Fuzz(func(t *testing.T, name, query string) {
		// A request for the part a playlist hints at waits for it, so
		// that a fuzzer that finds one is not held up.
		ctx, stop := context.WithTimeout(life, 20*time.Millisecond)
		defer stop()
		for _, path := range []string{"/hls/live/x", "/live/hls.m3u8"} {
			r := httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil)
			r.URL.RawQuery = query
			w := httptest.NewRecorder()
			if path == "/live/hls.m3u8" {
				h.ServeHLSPlaylist(life, w, r, m, false)
			} else {
				h.ServeHLSSegment(w, r, m, name)
			}
			switch w.Code {
			case http.StatusOK, http.StatusFound, http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound, http.StatusServiceUnavailable:
			default:
				t.Fatalf("%s?%s with %q answered %d", path, query, name, w.Code)
			}
		}
	})
}

// TestHLSResumable checks which returning session IDs a new session may
// keep: any well-formed one on an open mount, unless it is live on
// another mount, and on a restricted mount only one this process issued
// for that mount whose session has ended.
func TestHLSResumable(t *testing.T) {
	users := usersFile(t)
	open := testMountWith(t, func(*config.Mount) {})
	other := testMountWith(t, func(*config.Mount) {})
	restricted := testMountWith(t, func(mc *config.Mount) { mc.ListenerUsersFile = users })
	ss := &sessions{byID: map[string]*session{}, refused: map[string]refusedSession{}, ended: map[string]endedSession{}}
	const live, ended, chosen = "LIVELIVELIVELIVELIVELIVE22", "ENDEDENDEDENDEDENDEDENDED2", "CHOSENCHOSENCHOSENCHOSEN22"
	ss.byID[live] = &session{id: live, mount: other}
	ss.ended[ended] = endedSession{mount: restricted, at: time.Now()}
	for _, tt := range []struct {
		name, id string
		m        *mount.Mount
		want     string
	}{
		{"chosen on an open mount", chosen, open, chosen},
		{"malformed", "chosen", open, ""},
		{"live on another mount", live, open, ""},
		{"live on its own mount", live, other, live},
		{"chosen on a restricted mount", chosen, restricted, ""},
		{"ended on the restricted mount", ended, restricted, ended},
		{"ended on another mount", ended, other, ended},
	} {
		if got := ss.resumable(tt.id, tt.m); got != tt.want {
			t.Errorf("%s: resumable(%q) = %q, want %q", tt.name, tt.id, got, tt.want)
		}
	}
	ss.ended[chosen] = endedSession{mount: open, at: time.Now()}
	if got := ss.resumable(chosen, restricted); got != "" {
		t.Errorf("an ID that ended on another mount was resumed on a restricted one: %q", got)
	}
}

// TestHLSSessionIDs checks the IDs Skywave issues: 26 characters of the
// base32 alphabet rand.Text uses, 128 random bits, never the same twice.
func TestHLSSessionIDs(t *testing.T) {
	h := newHLSHarness(t, 100, func(*config.Mount) {})
	writeSegments(t, h.mount, 4)
	seen := map[string]bool{}
	for range 20 {
		id := strings.TrimPrefix(h.open(t), "/live/hls.m3u8?session=")
		if len(id) != sessionIDLen || !validID(id) {
			t.Errorf("the issued session ID %q is not %d characters of A to Z and 2 to 7", id, sessionIDLen)
		}
		if seen[id] {
			t.Errorf("the session ID %q was issued twice", id)
		}
		seen[id] = true
	}
}

// TestHLSEndedOnlyRestricted checks that the sessions of an open mount,
// which anyone may start and let end, are not remembered among the
// ended IDs that restricted mounts let players resume, where they could
// crowd those out.
func TestHLSEndedOnlyRestricted(t *testing.T) {
	for _, restricted := range []bool{false, true} {
		users := usersFile(t)
		h := newHLSHarness(t, 100, func(mc *config.Mount) {
			if restricted {
				mc.ListenerUsersFile = users
			}
		})
		writeSegments(t, h.mount, 4)
		if restricted {
			h.open(t, "Authorization", "Basic YWxpY2U6d29uZGVybGFuZA==")
		} else {
			h.open(t)
		}
		h.handler.sweep(time.Now().Add(11 * time.Second))
		eventually.True(t, 5*time.Second, "the idle session to end", func() bool { return h.mount.Listeners() == 0 })
		h.handler.hls.mu.Lock()
		n := len(h.handler.hls.ended)
		h.handler.hls.mu.Unlock()
		if want := map[bool]int{false: 0, true: 1}[restricted]; n != want {
			t.Errorf("restricted %v: %d ended sessions remembered, want %d", restricted, n, want)
		}
	}
}

// TestWaitingSessionIsNotIdle checks that a session whose player waits for
// audio that does not come is not ended as idle, neither meanwhile nor
// right after the player was told that nothing came.
func TestWaitingSessionIsNotIdle(t *testing.T) {
	h := newHLSHarness(t, 100, func(*config.Mount) {})
	writeSegments(t, h.mount, 5)
	variant := h.open(t)
	snap := h.mount.HLS()
	answered := make(chan int, 1)
	go func() {
		answered <- h.get(t, http.MethodGet, fmt.Sprintf("%s&_HLS_msn=%d&_HLS_part=%d", variant, snap.Next, len(snap.Current))).status
	}()
	var s *session
	eventually.True(t, 5*time.Second, "the playlist request to wait", func() bool {
		h.handler.hls.mu.Lock()
		defer h.handler.hls.mu.Unlock()
		for _, s = range h.handler.hls.byID {
			return s.waiting.Load() == 1
		}
		return false
	})
	s.last.Store(time.Now().Add(-time.Hour).UnixNano())
	h.handler.sweep(time.Now())
	if n := h.handler.Sessions(); n != 1 {
		t.Fatalf("%d sessions are open while a player waits, want 1", n)
	}
	if status := <-answered; status != http.StatusServiceUnavailable {
		t.Fatalf("the request that waited in vain was answered %d, want 503", status)
	}
	h.handler.sweep(time.Now())
	if n := h.handler.Sessions(); n != 1 {
		t.Errorf("%d sessions are open right after a player waited in vain, want 1", n)
	}
	h.handler.sweep(time.Now().Add(time.Hour))
	eventually.True(t, 5*time.Second, "the session of a player that asks no more to end", func() bool { return h.handler.Sessions() == 0 })
}
