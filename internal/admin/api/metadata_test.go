// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package api

import (
	"context"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/hls"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/stream"
)

// mountHandler adapts a handler of a mount's endpoint to do, for the
// mount /live.
func mountHandler(h func(http.ResponseWriter, *http.Request, string, string), mountPath, name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { h(w, r, mountPath, name) }
}

// entry returns a block with song and the fields in kv, pairs of name
// and value.
func entry(t *testing.T, song string, kv ...string) *meta.Block {
	t.Helper()
	var f meta.Fields
	for i := 0; i+1 < len(kv); i += 2 {
		if err := f.Set(kv[i], kv[i+1]); err != nil {
			t.Fatal(err)
		}
	}
	return meta.NewEntry(song, &f)
}

func TestMountMetadata(t *testing.T) {
	f := newFixture(t, "admin-pw")
	get := mountHandler(f.svc.ServeMountMetadata, "/live", "metadata")

	// Without a stream, the metadata is empty.
	w := do(t, get, http.MethodGet, "/live/metadata", "", "")
	var md MountMetadata
	decode(t, w, &md)
	if w.Code != http.StatusOK || md.Metadata != "" || len(md.MetadataExt) != 0 {
		t.Errorf("without a stream: %d %+v", w.Code, md)
	}
	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Errorf("Access-Control-Allow-Origin = %q, want *", got)
	}

	src, err := f.reg.Lookup("/live").Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	src.SetMetadata(entry(t, "Example Artist - Example Song", "artist", "Example Artist", "title", "Example Song", "year", "1997"))
	src.WriteMedia([]byte("frame"), true, stream.Media{Samples: 1152, Rate: 44100})
	decode(t, do(t, get, http.MethodGet, "/live/metadata", "", ""), &md)
	want := map[string]string{"song": "Example Artist - Example Song", "artist": "Example Artist", "title": "Example Song", "year": "1997"}
	if md.Metadata != "Example Artist - Example Song" || !maps.Equal(md.MetadataExt, want) {
		t.Errorf("metadata = %+v, want the song and %v", md, want)
	}

	if w := do(t, get, http.MethodPut, "/live/metadata", "", ""); w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "GET, POST" {
		t.Errorf("PUT got %d with Allow %q, want 405 with GET, POST", w.Code, w.Header().Get("Allow"))
	}
	missing := mountHandler(f.svc.ServeMountMetadata, "/nowhere", "metadata")
	if w := do(t, missing, http.MethodGet, "/nowhere/metadata", "", ""); w.Code != http.StatusNotFound {
		t.Errorf("a mount that does not exist got %d, want 404", w.Code)
	}

	// GET /api/v1/mount reports the same fields.
	var m Mount
	decode(t, do(t, f.svc.ServeMount, http.MethodGet, MountPath+"?mount=/live", "admin", "admin-pw"), &m)
	if m.Title != "Example Artist - Example Song" || !maps.Equal(m.MetadataExt, want) {
		t.Errorf("GET /api/v1/mount gave title %q and metadata_ext %v, want %v", m.Title, m.MetadataExt, want)
	}
}

func TestMetadataHistory(t *testing.T) {
	f := newFixture(t, "admin-pw")
	get := mountHandler(f.svc.ServeMetadataHistory, "/live", "metadata-history")
	var hist []HistoryEntry
	w := do(t, get, http.MethodGet, "/live/metadata-history", "", "")
	decode(t, w, &hist)
	if w.Code != http.StatusOK || hist == nil || len(hist) != 0 {
		t.Fatalf("an empty history: %d %v, want an empty list", w.Code, hist)
	}

	src, err := f.reg.Lookup("/live").Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	before := time.Now()
	for _, song := range []string{"First", "Second"} {
		src.SetMetadata(entry(t, song, "album", "Album of "+song))
		src.WriteMedia([]byte("frame"), true, stream.Media{Samples: 1152, Rate: 44100})
	}
	decode(t, do(t, get, http.MethodGet, "/live/metadata-history", "", ""), &hist)
	if len(hist) != 2 || hist[0].Metadata.Song != "Second" || hist[1].Metadata.Song != "First" {
		t.Fatalf("history = %+v, want Second then First", hist)
	}
	if hist[0].Metadata.MetadataExt["album"] != "Album of Second" || hist[0].Metadata.MetadataExt["song"] != "Second" {
		t.Errorf("the newest entry's fields = %v", hist[0].Metadata.MetadataExt)
	}
	if ts := hist[1].Timestamp; ts < before.UnixMilli() || ts > time.Now().UnixMilli() || hist[0].Timestamp < ts {
		t.Errorf("timestamps %d and %d are not Unix milliseconds of when they were recorded, in order", hist[0].Timestamp, ts)
	}
}

func TestSongLog(t *testing.T) {
	f := newFixture(t, "admin-pw")
	live := f.reg.Lookup("/live")
	get := mountHandler(f.svc.ServeSongLog, "/live", "song-log")
	read := func() (log SongLog, body string) {
		w := do(t, get, http.MethodGet, "/live/song-log", "", "")
		body = w.Body.String()
		decode(t, w, &log)
		return log, body
	}
	if _, body := read(); !strings.Contains(body, `"songs": []`) {
		t.Errorf("an empty song log is %s", body)
	}
	src, err := live.Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	second := stream.Media{Samples: 44100, Rate: 44100}
	src.WriteMedia([]byte("frame"), true, second)
	for _, song := range []string{"First", "Second"} {
		src.SetMetadata(entry(t, song, "duration", "00:04:20"))
		src.WriteMedia([]byte("frame"), true, second)
		src.WriteMedia([]byte("frame"), true, stream.Media{Samples: 22050, Rate: 44100})
	}
	log, body := read()
	if log.Timeline != live.Output().TimelineID() || log.PositionSeconds != 4 || len(log.Songs) != 2 {
		t.Fatalf("the song log is %s", body)
	}
	newest, oldest := log.Songs[0], log.Songs[1]
	if newest.Song != "Second" || *newest.PositionSeconds != 2.5 || newest.DurationSeconds != nil || *newest.DeclaredDurationSeconds != 260 || newest.MetadataExt["duration"] != "00:04:20" {
		t.Errorf("the song playing is %+v", newest)
	}
	if oldest.Song != "First" || *oldest.PositionSeconds != 1 || *oldest.DurationSeconds != 1.5 || oldest.Timestamp == 0 {
		t.Errorf("the song before is %+v", oldest)
	}
	if newest.Rewind != nil || !strings.Contains(body, `"rewind": null`) {
		t.Errorf("without a rewind, the song log is %s", body)
	}
	src.Close()

	// A format whose audio is not counted gives no positions.
	src, err = live.Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	src.SetMetadata(entry(t, "Third", "album", "Album"))
	src.Write([]byte("data"))
	if log, body = read(); len(log.Songs) != 3 || log.Songs[0].PositionSeconds != nil || log.Songs[0].DurationSeconds != nil || log.Songs[0].DeclaredDurationSeconds != nil {
		t.Errorf("with audio that is not counted, the song log is %s", body)
	}

	live.Output().SetSongLog(0)
	if w := do(t, get, http.MethodGet, "/live/song-log", "", ""); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "keeps no song log") {
		t.Errorf("without a song log, the answer is %d %s", w.Code, w.Body)
	}
}

// TestSongLogRewind checks that the song log of a mount with an HLS
// rewind says of each song whether the rewind holds it.
func TestSongLogRewind(t *testing.T) {
	settings := config.DefaultMountSettings()
	settings.SourcePasswordHash = hash(t, "source-pw")
	settings.HLSSegment, settings.HLSWindow = config.Duration(time.Second), 3
	settings.HLSRewind, settings.HLSRewindStorage = config.Duration(3*time.Second), config.StorageMemory
	reg, err := mount.NewRegistry(settings, []config.Mount{{Path: "/live", MountSettings: settings}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := New(Options{Mounts: reg, Verifier: auth.NewVerifier(1), Listeners: func() int64 { return 0 }, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	src, err := reg.Lookup("/live").Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	// Five seconds of MP3 frames at 128 kbit/s for each song: the second
	// fills the rewind.
	frame := append([]byte{0xff, 0xfb, 0x90, 0}, make([]byte, 413)...)
	for _, song := range []string{"First", "Second"} {
		src.SetMetadata(entry(t, song, "album", "Album"))
		for range 5 * 44100 / 1152 {
			src.WriteMedia(frame, true, stream.Media{Samples: 1152, Rate: 44100})
		}
	}
	src.SetMetadata(entry(t, "Third", "album", "Album"))
	src.WriteMedia(frame, true, stream.Media{Samples: 1152, Rate: 44100})
	var log SongLog
	w := do(t, mountHandler(svc.ServeSongLog, "/live", "song-log"), http.MethodGet, "/live/song-log", "", "")
	decode(t, w, &log)
	if len(log.Songs) != 3 {
		t.Fatalf("the song log is %s", w.Body)
	}
	// All of the second song arrived at once, which the rewind cannot
	// tell from its start, so only whether it is held is checked.
	for i, held := range []bool{true, true, false} {
		if r := log.Songs[i].Rewind; r == nil || (*r != hls.KeptNone) != held {
			t.Errorf("song %q is held: want %t in %s", log.Songs[i].Song, held, w.Body)
		}
	}
}

// TestMetadataAddressLists checks that a mount's listener address lists
// also decide who may read its metadata, and that nothing else is asked
// for.
func TestMetadataAddressLists(t *testing.T) {
	settings := config.DefaultMountSettings()
	settings.SourcePasswordHash = hash(t, "source-pw")
	settings.ListenerDenyFrom = []string{"192.0.2.0/28"}
	reg, err := mount.NewRegistry(settings, []config.Mount{{Path: "/live", MountSettings: settings}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := New(Options{Mounts: reg, Verifier: auth.NewVerifier(1), Listeners: func() int64 { return 0 }, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []http.HandlerFunc{
		mountHandler(svc.ServeMountMetadata, "/live", "metadata"),
		mountHandler(svc.ServeMetadataHistory, "/live", "metadata-history"),
		mountHandler(svc.ServeSongLog, "/live", "song-log"),
	} {
		// do sends from 192.0.2.10, which the deny list holds.
		w := do(t, h, http.MethodGet, "/live/metadata", "", "")
		if w.Code != http.StatusForbidden || w.Header().Get("Access-Control-Allow-Origin") != "*" {
			t.Errorf("a denied address got %d, want 403 readable by any page", w.Code)
		}
		r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/live/metadata", nil)
		r.RemoteAddr = "198.51.100.7:5000"
		w = httptest.NewRecorder()
		h(w, r)
		if w.Code != http.StatusOK {
			t.Errorf("an address the lists allow got %d, want 200", w.Code)
		}
	}
}
