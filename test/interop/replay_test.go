// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build interop

package interop

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/adts"
	"github.com/xogium/skywave/internal/codec/mp3"
	"github.com/xogium/skywave/internal/eventually"
	"github.com/xogium/skywave/internal/hls/hlstest"
)

// packScript is the web pages' code that puts packed audio in MP4.
const packScript = "../../internal/admin/web/static/mp4.js"

// TestReplayMP4 puts the HLS segments of MP3 and AAC mounts in MP4 as
// the replay of the public pages does in browsers that take these
// formats only that way. ffmpeg must decode the result to exactly what
// it decodes from the same frames without MP4.
func TestReplayMP4(t *testing.T) {
	node, ffmpeg := need(t, "node"), need(t, "ffmpeg")
	const seconds = 20
	tests := []struct {
		path, contentType string
		encode            []string
		format            string
		parse             codec.ParseFunc
	}{
		{"/stereo.mp3", "audio/mpeg", []string{"-ac", "2", "-ar", "44100", "-c:a", "libmp3lame", "-b:a", "128k", "-write_xing", "0"}, "mp3", mp3.Parse},
		{"/vbr.mp3", "audio/mpeg", []string{"-ac", "2", "-ar", "48000", "-c:a", "libmp3lame", "-q:a", "4", "-write_xing", "0"}, "mp3", mp3.Parse},
		{"/low.mp3", "audio/mpeg", []string{"-ac", "1", "-ar", "22050", "-c:a", "libmp3lame", "-b:a", "48k", "-write_xing", "0"}, "mp3", mp3.Parse},
		{"/stereo.aac", "audio/aac", []string{"-ac", "2", "-ar", "44100", "-c:a", "aac", "-b:a", "96k"}, "adts", adts.Parse},
		{"/mono.aac", "audio/aac", []string{"-ac", "1", "-ar", "32000", "-c:a", "aac", "-b:a", "48k"}, "adts", adts.Parse},
	}
	extra := "unpaced_allowance = \"10m\"\n"
	for _, tt := range tests {
		extra += fmt.Sprintf("\n[[mount]]\npath = %q\n", tt.path)
	}
	s := startServerWith(t, extra)
	for _, tt := range tests {
		t.Run(strings.TrimPrefix(tt.path, "/"), func(t *testing.T) {
			args := []string{"-nostdin", "-v", "error", "-f", "lavfi", "-i", fmt.Sprintf("sine=frequency=700:duration=%d", seconds)}
			args = append(args, tt.encode...)
			args = append(args, "-content_type", tt.contentType, "-f", tt.format, "-method", "PUT", fmt.Sprintf("http://source:%s@%s%s", password, s.addr, tt.path))
			if out, err := exec.CommandContext(t.Context(), ffmpeg, args...).CombinedOutput(); err != nil { //nolint:gosec // ffmpeg is found by need; the arguments are the test's own.
				t.Fatalf("ffmpeg could not stream: %v\n%s", err, out)
			}
			// ffmpeg exits once the system has taken its stream, which
			// may be before Skywave has read all of it.
			eventually.True(t, 10*time.Second, "the source's stream to end", func() bool {
				return strings.Contains(s.logs.String(), "The source ended its stream. mount="+tt.path+" ")
			})
			base := "http://" + s.addr + tt.path
			_, body := httpGet(t, base+"/hls.m3u8")
			playlist := resolve(t, base+"/hls.m3u8", hlstest.CheckMultivariant(t, body).URI)
			var segments []hlstest.Segment
			eventually.True(t, 10*time.Second, "the playlist to list the whole stream", func() bool {
				_, body = httpGet(t, playlist)
				segments = hlstest.CheckMedia(t, body).Segments
				total := 0.0
				for _, seg := range segments {
					total += seg.Duration
				}
				return total >= seconds-1
			})

			dir := tempDir(t)
			packed := filepath.Join(dir, "packed.mp4")
			pack := []string{"players/packmp4.js", packScript, tt.contentType, packed}
			var frames []byte
			for i, seg := range segments {
				_, data := httpGet(t, resolve(t, playlist, seg.URI))
				name := filepath.Join(dir, fmt.Sprintf("segment%d", i))
				if err := os.WriteFile(name, data, 0o600); err != nil {
					t.Fatal(err)
				}
				pack = append(pack, name)
				frames = append(frames, withoutTags(t, data, tt.parse)...)
			}
			plain := filepath.Join(dir, "plain"+filepath.Ext(tt.path))
			if err := os.WriteFile(plain, frames, 0o600); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.CommandContext(t.Context(), node, pack...).CombinedOutput(); err != nil { //nolint:gosec // node is found by need; the arguments are the test's own.
				t.Fatalf("node could not put the segments in MP4: %v\n%s", err, out)
			}
			want, got := decodePCM(t, ffmpeg, plain), decodePCM(t, ffmpeg, packed)
			if len(want) == 0 || !bytes.Equal(got, want) {
				t.Errorf("the audio in MP4 decodes to %d bytes that differ from the %d of the same frames without it", len(got), len(want))
			}
		})
	}
}

// withoutTags returns the frames of data, a segment of packed audio,
// without its ID3 tags.
func withoutTags(t *testing.T, data []byte, parse codec.ParseFunc) []byte {
	t.Helper()
	var out []byte
	for len(data) > 0 {
		h, st := parse(data)
		if st != codec.Valid || h.Length > len(data) {
			t.Fatalf("a segment does not hold whole frames: %d bytes before its end, the parser says %v", len(data), st)
		}
		if !h.Skip {
			out = append(out, data[:h.Length]...)
		}
		data = data[h.Length:]
	}
	return out
}

// decodePCM returns what ffmpeg decodes from file as 16-bit samples, and
// fails the test if ffmpeg reports any error.
func decodePCM(t *testing.T, ffmpeg, file string) []byte {
	t.Helper()
	var problems bytes.Buffer
	cmd := exec.CommandContext(t.Context(), ffmpeg, "-nostdin", "-v", "error", "-i", file, "-f", "s16le", "-") //nolint:gosec // ffmpeg is found by need; the arguments are the test's own.
	cmd.Stderr = &problems
	pcm, err := cmd.Output()
	if err != nil || problems.Len() > 0 {
		t.Fatalf("ffmpeg could not decode %s cleanly: %v\n%s", filepath.Base(file), err, problems.String())
	}
	return pcm
}

// replayed is what players/replay.js says of one song.
var replayed = regexp.MustCompile(`(?m)^replay song="([^"]*)" want=([-\d.]+) got=([-\d.]+) status="([^"]*)" then="([^"]*)"$`)

// replaying are the starts of what the page may say while a replay goes
// on, whether or not the player had to wait for more audio.
var replaying = regexp.MustCompile(`^(Playing from |Waiting for the stream\.$)`)

// playedLive finds what players/replay.js says of the live stream.
var playedLive = regexp.MustCompile(`(?m)^live address="([^"]*)" played=(\S+) status="([^"]*)"$`)

// replaySeconds is how long players/replay.js may take. It needs about 40
// seconds, of which it waits up to 8 for the next song to begin, and much
// longer when other programs keep the machine busy, since WebKit's
// processes then wait for each other.
const replaySeconds = 120

// TestReplayWebKit plays the live stream and earlier songs from a mount's public page in
// WebKit, as a listener with Safari does, through a proxy that serves
// HTTP/2 over TLS, which WebKit needs for low-latency HLS, and holds back
// each answer, as a network would. WebKit's player joins a stream at its
// live end and takes a moment to get there, longer on such a connection;
// one that is sent back to a song before that ends up live.
func TestReplayWebKit(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("WebKit plays HLS only on macOS")
	}
	ffmpeg, swiftc := need(t, "ffmpeg"), need(t, "swiftc")
	bin := filepath.Join(t.TempDir(), "webplay")
	if out, err := exec.CommandContext(t.Context(), swiftc, "-O", "-o", bin, filepath.Join("players", "webplay.swift")).CombinedOutput(); err != nil { //nolint:gosec // swiftc is found by need; the paths are the test's own.
		t.Fatalf("swiftc failed: %v\n%s", err, out)
	}
	extra := "hls_rewind = \"10m\"\nhls_rewind_storage = \"memory\"\n"
	for _, c := range hlsCodecs {
		extra += fmt.Sprintf("\n[[mount]]\npath = %q\n", c.path)
	}
	s := startServerWith(t, extra)

	target, err := url.Parse("http://" + s.addr)
	if err != nil {
		t.Fatal(err)
	}
	forward := httputil.NewSingleHostReverseProxy(target)
	proxy := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(150 * time.Millisecond):
			forward.ServeHTTP(w, r)
		case <-r.Context().Done():
		}
	}))
	proxy.EnableHTTP2 = true
	proxy.StartTLS()
	t.Cleanup(proxy.Close)

	for _, c := range hlsCodecs {
		startSource(t, ffmpeg, ffmpegArgsFor(s, c.path, c.encode, c.format)...)
		waitSource(t, s, c.path)
	}
	// Songs go on changing while the page is played, since it also
	// replays one that only just began.
	const replays = 4
	next := func(n int) error {
		for _, c := range hlsCodecs {
			if err := updateTitle(s, c.path, fmt.Sprintf("Artist - Song %d", n)); err != nil {
				return err
			}
		}
		return nil
	}
	const songLength = 8 * time.Second
	for n := 1; n <= 5; n++ {
		if err := next(n); err != nil {
			t.Fatal(err)
		}
		time.Sleep(songLength)
	}
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		tick := time.NewTicker(songLength)
		defer tick.Stop()
		for n := 6; ; n++ {
			if err := next(n); err != nil {
				t.Errorf("song %d could not be set: %v", n, err)
				return
			}
			select {
			case <-stop:
				return
			case <-tick.C:
			}
		}
	}()
	defer func() {
		close(stop)
		<-stopped
	}()
	for _, c := range hlsCodecs {
		t.Run(strings.TrimPrefix(c.path, "/hls."), func(t *testing.T) {
			out := runPlayerFor(t, replaySeconds, bin, proxy.URL+c.path+"/listen", filepath.Join("players", "replay.js"), strconv.Itoa(replaySeconds))
			all := replayed.FindAllStringSubmatch(out, -1)
			defer func() {
				if t.Failed() {
					t.Logf("the page's output:\n%s", out)
				}
			}()
			if live := playedLive.FindStringSubmatch(out); live == nil || live[1] != c.path+"/hls.m3u8" || live[3] != "Playing." {
				t.Errorf("the page did not play the live stream over HLS: %q", live)
			} else if played, err := strconv.ParseFloat(live[2], 64); err != nil || played < 4 {
				t.Errorf("the live stream played %s s within 5 s", live[2])
			}
			if len(all) != replays {
				t.Fatalf("the page replayed %d songs, want %d:\n%s", len(all), replays, out)
			}
			for _, m := range all {
				want, err1 := strconv.ParseFloat(m[2], 64)
				got, err2 := strconv.ParseFloat(m[3], 64)
				if err1 != nil || err2 != nil || math.Abs(got-want) > 2 || !strings.HasPrefix(m[4], "Playing from the start of ") || !replaying.MatchString(m[5]) {
					t.Errorf("%s starts at %s s of the rewind, but the page plays it from %s s and says %q, then %q", m[1], m[2], m[3], m[4], m[5])
				}
			}
		})
	}
}

// TestKeptSongsWebKit leaves a mount's public page open in WebKit while
// songs change, longer than the rewind reaches back. Songs that leave
// the newest 10 stay on the page, which must stop offering them once the
// rewind no longer holds them, as it does for the songs it updates.
func TestKeptSongsWebKit(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("webplay runs WebKit only on macOS")
	}
	ffmpeg, swiftc := need(t, "ffmpeg"), need(t, "swiftc")
	bin := filepath.Join(t.TempDir(), "webplay")
	if out, err := exec.CommandContext(t.Context(), swiftc, "-O", "-o", bin, filepath.Join("players", "webplay.swift")).CombinedOutput(); err != nil { //nolint:gosec // swiftc is found by need; the paths are the test's own.
		t.Fatalf("swiftc failed: %v\n%s", err, out)
	}
	const path = "/kept.mp3"
	s := startServerWith(t, fmt.Sprintf("hls_rewind = \"1m\"\nhls_rewind_storage = \"memory\"\n\n[[mount]]\npath = %q\n", path))
	startSource(t, ffmpeg, ffmpegArgsFor(s, path, []string{"-c:a", "libmp3lame", "-b:a", "128k", "-content_type", "audio/mpeg"}, "mp3")...)
	waitSource(t, s, path)

	// A song every 4 seconds lets 10 songs span less than the rewind, so
	// that a song leaves the newest 10 while it can still be played.
	const songLength = 4 * time.Second
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		tick := time.NewTicker(songLength)
		defer tick.Stop()
		for n := 1; ; n++ {
			if err := updateTitle(s, path, fmt.Sprintf("Artist - Song %d", n)); err != nil {
				t.Errorf("song %d could not be set: %v", n, err)
				return
			}
			select {
			case <-stop:
				return
			case <-tick.C:
			}
		}
	}()
	defer func() {
		close(stop)
		<-stopped
	}()
	// The page opens once it lists 10 songs, all of them still kept.
	time.Sleep(11 * songLength)

	const seconds = 240
	ctx, cancel := context.WithTimeout(t.Context(), (seconds+30)*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "http://"+s.addr+path+"/listen", filepath.Join("players", "kept.js"), strconv.Itoa(seconds)).CombinedOutput() //nolint:gosec // bin is the harness built here; the arguments are the test's own.
	if err != nil || !strings.Contains(string(out), "\ndone\n") {
		t.Fatalf("the page went on offering songs that the rewind no longer holds: %v\n%s", err, out)
	}
}
