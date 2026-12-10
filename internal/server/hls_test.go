// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/xogium/skywave/internal/codec/flac/flactest"
	"github.com/xogium/skywave/internal/hls/hlstest"
	"github.com/xogium/skywave/internal/observe/observetest"
	"github.com/xogium/skywave/internal/stream"
)

// TestHLSRoutes checks that a mount's HLS playlist and segments are
// served at /{mount}/hls.m3u8 and /hls/{mount}/{seq}.{ext}, and that a
// mount that does not exist gives 404.
func TestHLSRoutes(t *testing.T) {
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr := freeAddr(t)
	s, _ := reloadable(t, &logs, fmt.Sprintf("%q", addr), "\n[[mount]]\npath = \"/radio/main\"\nhls_segment = \"1s\"\n")
	_, done := start(ctx, t, s)
	get := func(path string) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close() //nolint:errcheck // Test cleanup.
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(body)
	}
	for _, c := range []struct {
		path   string
		status int
		body   string
	}{
		{"/radio/main/hls.m3u8", http.StatusNotFound, "This mount has no source."},
		{"/nowhere/hls.m3u8", http.StatusNotFound, "Not found."},
		{"/hls/radio/main/1.aac", http.StatusNotFound, "This HLS segment does not exist"},
		{"/hls/nowhere/1.aac", http.StatusNotFound, "Not found."},
	} {
		if status, body := get(c.path); status != c.status || !strings.Contains(body, c.body) {
			t.Errorf("GET %s: %d %q, want %d with %q", c.path, status, body, c.status, c.body)
		}
	}
	src, err := s.mounts.Lookup("/radio/main").Attach("audio/aac", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	frame := bytes.Repeat([]byte{0}, 100)
	copy(frame, []byte{0xFF, 0xF1, 1<<6 | 4<<2, 2 << 6, 100 >> 3, (100&7)<<5 | 0x1F, 0xFC})
	for range 43*2 + 1 {
		src.WriteMedia(bytes.Clone(frame), true, stream.Media{Samples: 1024, Rate: 44100})
	}
	status, body := get("/radio/main/hls.m3u8")
	if status != http.StatusOK {
		t.Fatalf("the playlist answered %d %q", status, body)
	}
	v := hlstest.CheckMultivariant(t, []byte(body))
	status, body = get("/radio/main/" + v.URI)
	if status != http.StatusOK {
		t.Fatalf("the media playlist answered %d %q", status, body)
	}
	media := hlstest.CheckMedia(t, []byte(body))
	if len(media.Segments) != 2 || !strings.HasPrefix(media.Segments[0].URI, "../../hls/radio/main/") {
		t.Fatalf("media playlist %+v", media)
	}
	// Players resolve segment URIs against the playlist's URL.
	base, err := url.Parse("/radio/main/hls.m3u8")
	if err != nil {
		t.Fatal(err)
	}
	ref, err := url.Parse(media.Segments[0].URI)
	if err != nil {
		t.Fatal(err)
	}
	if status, body := get(base.ResolveReference(ref).String()); status != http.StatusOK {
		t.Errorf("the segment answered %d %q", status, body)
	}
	src.Close()
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Run returned %v after the context ended", err)
	}
}

// TestHLSFMP4Routes checks that a FLAC mount's media playlist names its
// initialization segment with EXT-X-MAP, and that both it and the media
// segments are served.
func TestHLSFMP4Routes(t *testing.T) {
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr := freeAddr(t)
	s, _ := reloadable(t, &logs, fmt.Sprintf("%q", addr), "\n[[mount]]\npath = \"/lossless\"\nhls_segment = \"1s\"\n")
	_, done := start(ctx, t, s)
	base, err := url.Parse("http://" + addr + "/lossless/hls.m3u8")
	if err != nil {
		t.Fatal(err)
	}
	get := func(ref string) (int, http.Header, []byte) {
		t.Helper()
		u, err := base.Parse(ref)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close() //nolint:errcheck // Test cleanup.
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, resp.Header, body
	}
	src, err := s.mounts.Lookup("/lossless").Attach("audio/flac", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	src.SetSetup(stream.NewSetup([]byte("fLaC"), flactest.StreamInfo(true)))
	// 4096-sample frames at 44.1 kHz: 10 make one segment of 1 s or less.
	for i := range 25 {
		src.WriteMedia(flactest.Frame(byte(i), 100, 0), true, stream.Media{Samples: 4096, Rate: 44100})
	}
	status, _, body := get("hls.m3u8")
	if status != http.StatusOK {
		t.Fatalf("the playlist answered %d %q", status, body)
	}
	v := hlstest.CheckMultivariant(t, body)
	if v.Codecs != "fLaC" {
		t.Errorf("CODECS %q, want fLaC", v.Codecs)
	}
	_, _, body = get(v.URI)
	media := hlstest.CheckMedia(t, body)
	if media.Version != 6 || len(media.Segments) != 2 || !strings.HasSuffix(media.Segments[0].Map, ".mp4") || !strings.HasSuffix(media.Segments[0].URI, ".m4s") {
		t.Fatalf("media playlist %+v", media)
	}
	for _, ref := range []string{media.Segments[0].Map, media.Segments[0].URI} {
		status, header, body := get(ref)
		if status != http.StatusOK || header.Get("Content-Type") != "audio/mp4" || len(body) < 8 {
			t.Errorf("%s answered %d with %q, %d bytes", ref, status, header.Get("Content-Type"), len(body))
		}
	}
	if status, _, _ := get("../../hls/lossless/1.mp4"); status != http.StatusNotFound {
		t.Errorf("an initialization segment no segment uses answered %d, want 404", status)
	}
	src.Close()
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Run returned %v after the context ended", err)
	}
}
