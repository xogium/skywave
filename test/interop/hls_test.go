// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build interop

package interop

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/adts"
	"github.com/xogium/skywave/internal/codec/mp3"
	"github.com/xogium/skywave/internal/eventually"
	"github.com/xogium/skywave/internal/hls/hlstest"
)

// hlsCodec is a format HLS packages, with the ffmpeg arguments that
// encode it. Packed audio has a frame parser; fMP4 has none, and the
// name ffprobe gives its codec instead.
type hlsCodec struct {
	path   string
	encode []string
	format string
	parse  codec.ParseFunc
	probe  string
}

var hlsCodecs = []hlsCodec{
	{"/hls.aac", []string{"-c:a", "aac", "-b:a", "96k", "-content_type", "audio/aac"}, "adts", adts.Parse, ""},
	{"/hls.mp3", []string{"-c:a", "libmp3lame", "-b:a", "128k", "-content_type", "audio/mpeg"}, "mp3", mp3.Parse, ""},
	{"/hls.opus", []string{"-ac", "2", "-ar", "48000", "-c:a", "libopus", "-b:a", "96k", "-content_type", "audio/ogg"}, "ogg", nil, "opus"},
	{"/hls.flac", []string{"-ac", "2", "-c:a", "flac", "-content_type", "audio/flac"}, "flac", nil, "flac"},
	{"/hls.oggflac", []string{"-ac", "2", "-c:a", "flac", "-content_type", "audio/ogg"}, "ogg", nil, "flac"},
}

// hlsSeconds is how long each player plays.
const hlsSeconds = 24

// httpGet fetches rawURL and returns its status and body.
func httpGet(t *testing.T, rawURL string) (int, []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", rawURL, err)
	}
	defer resp.Body.Close() //nolint:errcheck // Read to the end; nothing to report on close.
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("GET %s: %v", rawURL, err)
	}
	return resp.StatusCode, body
}

// resolve resolves ref against base.
func resolve(t *testing.T, base, ref string) string {
	t.Helper()
	b, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	r, err := url.Parse(ref)
	if err != nil {
		t.Fatal(err)
	}
	return b.ResolveReference(r).String()
}

// waitSegments waits until the mount at path lists at least n segments
// and returns its media playlist's URL.
func waitSegments(t *testing.T, s *server, path string, n int) string {
	t.Helper()
	entry := "http://" + s.addr + path + "/hls.m3u8"
	var media string
	eventually.True(t, 40*time.Second, fmt.Sprintf("%d HLS segments on %s", n, path), func() bool {
		if media == "" {
			status, body := httpGet(t, entry)
			if status != http.StatusOK {
				return false
			}
			media = resolve(t, entry, hlstest.CheckMultivariant(t, body).URI)
		}
		status, body := httpGet(t, media)
		return status == http.StatusOK && len(hlstest.CheckMedia(t, body).Segments) >= n
	})
	return media
}

// checkHLS checks the playlists of a mount against RFC 8216 across
// reloads, and that every segment starts with its timestamp, holds
// whole frames and decodes without errors. fMP4 segments are joined to
// their initialization segment, whose codec ffprobe must find, and
// their decode times must rise.
func checkHLS(t *testing.T, s *server, c hlsCodec) {
	t.Helper()
	media := waitSegments(t, s, c.path, 3)
	_, body := httpGet(t, media)
	prev := hlstest.CheckMedia(t, body)
	var audio []byte
	var last uint64
	for i := range 3 {
		time.Sleep(2 * time.Second)
		_, body := httpGet(t, media)
		next := hlstest.CheckMedia(t, body)
		hlstest.CheckReload(t, prev, next)
		prev = next
		if i < 2 {
			continue
		}
		for _, seg := range next.Segments {
			status, data := httpGet(t, resolve(t, media, seg.URI))
			if status != http.StatusOK {
				t.Fatalf("segment %s answered %d", seg.URI, status)
			}
			if c.parse == nil {
				if audio == nil {
					status, init := httpGet(t, resolve(t, media, seg.Map))
					if status != http.StatusOK {
						t.Fatalf("initialization segment %s answered %d", seg.Map, status)
					}
					audio = init
				}
				if ts := hlstest.DecodeTime(t, data); last != 0 && ts <= last {
					t.Errorf("segment %s decodes at %d, not after the previous %d", seg.URI, ts, last)
				} else {
					last = ts
				}
				audio = append(audio, data...)
				continue
			}
			ts, rest := hlstest.Timestamp(t, data)
			_, rest = hlstest.Metadata(t, rest)
			if last != 0 && ts <= last {
				t.Errorf("segment %s has timestamp %d, not after the previous %d", seg.URI, ts, last)
			}
			last = ts
			audio = append(audio, rest...)
		}
	}
	file := filepath.Join(tempDir(t), "segments")
	if err := os.WriteFile(file, audio, 0o600); err != nil {
		t.Fatal(err)
	}
	if c.parse != nil {
		wholeFrames(t, file, c.parse)
	} else {
		probe(t, file, c.probe, 4)
	}
	decodes(t, file)
}

// TestHLS streams AAC and MP3 to Skywave and checks its HLS output: the
// playlists and segments against RFC 8216, then playback for half a
// minute by AVPlayer on macOS and GStreamer elsewhere, each of which
// must play in real time without stalls or errors.
func TestHLS(t *testing.T) {
	ffmpeg := need(t, "ffmpeg")
	var mounts strings.Builder
	for _, c := range hlsCodecs {
		fmt.Fprintf(&mounts, "\n[[mount]]\npath = %q\nhls_segment = \"2s\"\nhls_window = 5\n", c.path)
	}
	s := startServerWith(t, mounts.String())
	for _, c := range hlsCodecs {
		startSource(t, ffmpeg, ffmpegArgsFor(s, c.path, c.encode, c.format)...)
	}
	for _, c := range hlsCodecs {
		t.Run("rfc8216"+c.path, func(t *testing.T) {
			t.Parallel()
			checkHLS(t, s, c)
		})
	}
	var play func(t *testing.T, url string) string
	if runtime.GOOS == "darwin" {
		play = avPlayer(t)
	} else {
		play = gstPlayer(t)
	}
	for _, c := range hlsCodecs {
		t.Run("play"+c.path, func(t *testing.T) {
			t.Parallel()
			waitSegments(t, s, c.path, 3)
			out := play(t, "http://"+s.addr+c.path+"/hls.m3u8")
			checkPlayed(t, out)
		})
	}
}

// TestHLSLowLatency plays two AAC mounts of 4 s segments with AVPlayer
// over HTTP/1.1, one with low-latency HLS in parts of 1 s and one
// without. Over HTTP/1.1, which is not the transport the low-latency
// profile of draft-pantos-hls-rfc8216bis assumes, AVPlayer reads the
// parts, preload hint and blocking reloads but plays as it would
// without them, three target durations behind; the test checks, by the
// playlists' dates, that both play without stalls and that the parts
// put the player no further behind.
func TestHLSLowLatency(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("only AVPlayer, on macOS, reports how far behind it plays")
	}
	ffmpeg := need(t, "ffmpeg")
	s := startServerWith(t, "\n[[mount]]\npath = \"/ll.aac\"\n\n[[mount]]\npath = \"/plain.aac\"\nhls_part = \"0s\"\n")
	aac := hlsCodecs[0]
	behind := map[string]float64{}
	play := avPlayer(t)
	for _, path := range []string{"/ll.aac", "/plain.aac"} {
		startSource(t, ffmpeg, ffmpegArgsFor(s, path, aac.encode, aac.format)...)
	}
	for _, path := range []string{"/ll.aac", "/plain.aac"} {
		waitSegments(t, s, path, 3)
	}
	var mu sync.Mutex
	t.Run("play", func(t *testing.T) {
		for _, path := range []string{"/ll.aac", "/plain.aac"} {
			t.Run(path, func(t *testing.T) {
				t.Parallel()
				out := play(t, "http://"+s.addr+path+"/hls.m3u8")
				checkPlayed(t, out)
				mu.Lock()
				defer mu.Unlock()
				behind[path] = lastBehind(t, out)
				t.Logf("AVPlayer plays %s %.2f s behind", path, behind[path])
			})
		}
	})
	if ll, plain := behind["/ll.aac"], behind["/plain.aac"]; ll <= 0 || ll > plain+1 {
		t.Errorf("AVPlayer plays %.2f s behind with low-latency HLS and %.2f s without, want no more than 1 s further behind", ll, plain)
	}
}

// avBehind is the AVPlayer harness's line saying how far it plays
// behind.
var avBehind = regexp.MustCompile(`(?m)^behind ([\d.-]+)$`)

// lastBehind returns the median of the last ten readings of how far
// behind the AVPlayer harness played.
func lastBehind(t *testing.T, out string) float64 {
	t.Helper()
	var all []float64
	for _, m := range avBehind.FindAllStringSubmatch(out, -1) {
		f, err := strconv.ParseFloat(m[1], 64)
		if err != nil {
			t.Fatalf("the player printed %q, not a number", m[1])
		}
		all = append(all, f)
	}
	if len(all) < 10 {
		t.Fatalf("the player printed %d readings of how far behind it plays, want 10 or more:\n%s", len(all), out)
	}
	last := slices.Clone(all[len(all)-10:])
	slices.Sort(last)
	return last[5]
}

// avPlayer compiles the AVPlayer harness and returns a function that
// plays a URL with it for hlsSeconds and returns its output.
func avPlayer(t *testing.T) func(*testing.T, string) string {
	t.Helper()
	swiftc := need(t, "swiftc")
	bin := filepath.Join(t.TempDir(), "hlsplay")
	out, err := exec.CommandContext(context.Background(), swiftc, "-O", "-o", bin, filepath.Join("players", "hlsplay.swift")).CombinedOutput() //nolint:gosec // swiftc is found by need; the paths are the test's own.
	if err != nil {
		t.Fatalf("swiftc failed: %v\n%s", err, out)
	}
	return func(t *testing.T, url string) string {
		t.Helper()
		return runPlayer(t, bin, url, strconv.Itoa(hlsSeconds))
	}
}

// gstPlayer finds a Python with GStreamer's bindings and an HLS
// demuxer, and returns a function that plays a URL with the GStreamer
// harness for hlsSeconds and returns its output. The system Python comes
// first: a virtual environment earlier in PATH lacks the bindings.
func gstPlayer(t *testing.T) func(*testing.T, string) string {
	t.Helper()
	const probe = `import gi; gi.require_version("Gst", "1.0"); from gi.repository import Gst; Gst.init(None); ` +
		`assert Gst.ElementFactory.find("hlsdemux2") or Gst.ElementFactory.find("hlsdemux")`
	var python string
	for _, p := range []string{"/usr/bin/python3", "python3"} {
		if err := exec.CommandContext(context.Background(), p, "-c", probe).Run(); err == nil { //nolint:gosec // Fixed interpreter names.
			python = p
			break
		}
	}
	if python == "" {
		if slices.Contains(strings.Split(os.Getenv("SKYWAVE_INTEROP_REQUIRE"), ","), "gstreamer") {
			t.Fatal("GStreamer with Python bindings and an HLS demuxer is required by SKYWAVE_INTEROP_REQUIRE but is not installed")
		}
		t.Skip("GStreamer with Python bindings and an HLS demuxer is not installed")
	}
	script, err := filepath.Abs(filepath.Join("players", "gstplay.py"))
	if err != nil {
		t.Fatal(err)
	}
	return func(t *testing.T, url string) string {
		t.Helper()
		return runPlayer(t, python, script, url, strconv.Itoa(hlsSeconds))
	}
}

// runPlayer runs a harness that plays for hlsSeconds and returns its
// output.
func runPlayer(t *testing.T, name string, args ...string) string {
	t.Helper()
	return runPlayerFor(t, hlsSeconds, name, args...)
}

// runPlayerFor is runPlayer for a harness that ends by itself within
// seconds. One that has not ended 30 seconds later is stopped.
func runPlayerFor(t *testing.T, seconds int, name string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(seconds+30)*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput() //nolint:gosec // name is a tool found by need or the harness built here.
	if err != nil {
		t.Fatalf("%s failed: %v\n%s", name, err, out)
	}
	return string(out)
}

var (
	// avSummary is the AVPlayer harness's summary line.
	avSummary = regexp.MustCompile(`(?m)^access segments=(\d+) stalls=(\d+) `)
	// gstSummary is the GStreamer harness's summary line.
	gstSummary = regexp.MustCompile(`(?m)^done elapsed=\d+ played=([\d.]+) stalls=(\d+) errors=(\d+)$`)
	// avPosition is the AVPlayer harness's position line.
	avPosition = regexp.MustCompile(`(?m)^position ([\d.]+) rate`)
)

// checkPlayed fails t unless a harness's output shows playback that kept
// pace for most of the time it ran, without stalls or errors.
func checkPlayed(t *testing.T, out string) {
	t.Helper()
	minPlayed := float64(hlsSeconds) - 10
	if strings.Contains(out, "status failed") || strings.Contains(out, "\nerror ") || strings.HasPrefix(out, "error ") {
		t.Errorf("the player reported an error:\n%s", out)
	}
	if m := avSummary.FindStringSubmatch(out); m != nil {
		var first, last float64
		if positions := avPosition.FindAllStringSubmatch(out, -1); len(positions) > 0 {
			var err1, err2 error
			first, err1 = strconv.ParseFloat(positions[0][1], 64)
			last, err2 = strconv.ParseFloat(positions[len(positions)-1][1], 64)
			if err := errors.Join(err1, err2); err != nil {
				t.Fatalf("the player printed a position that is not a number: %v", err)
			}
		}
		if m[2] != "0" || last-first < minPlayed || strings.Contains(out, "\nstalled") {
			t.Errorf("AVPlayer played %.0f s with %s stalls, want at least %.0f s and none:\n%s", last-first, m[2], minPlayed, out)
		}
		return
	}
	m := gstSummary.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("the player printed no summary:\n%s", out)
	}
	played, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		t.Fatal(err)
	}
	if m[2] != "0" || m[3] != "0" || played < minPlayed {
		t.Errorf("GStreamer played %.0f s with %s stalls and %s errors, want at least %.0f s and none:\n%s", played, m[2], m[3], minPlayed, out)
	}
}

// TestHLSFallback plays a mount over HLS while its source stops, the
// mount switches to its fallback, and a new source connects: the media
// playlist must mark both switches with EXT-X-DISCONTINUITY and date
// every segment, and the player must play through both without stalls
// or errors.
func TestHLSFallback(t *testing.T) {
	ffmpeg := need(t, "ffmpeg")
	var play func(t *testing.T, url string) string
	if runtime.GOOS == "darwin" {
		play = avPlayer(t)
	} else {
		play = gstPlayer(t)
	}
	for _, c := range hlsCodecs {
		if c.path == "/hls.mp3" || c.path == "/hls.oggflac" {
			continue // Packaged as AAC and Opus are.
		}
		t.Run(strings.TrimPrefix(c.path, "/hls."), func(t *testing.T) {
			t.Parallel()
			s := startServerWith(t, "\n[[mount]]\npath = \"/live\"\nfallback = \"/auto\"\nreconnect_grace = \"1s\"\nhls_segment = \"2s\"\nhls_window = 20\n"+quickTimeout)
			// The first source of /live stops after eight seconds, and the
			// mount plays /auto from a second later; the next source
			// connects fourteen seconds after the first started. /auto
			// starts after /live has a source, since a mount plays its
			// fallback until its first source connects, which would be a
			// switch of its own.
			startSource(t, ffmpeg, ffmpegArgsFor(s, "/live", c.encode, c.format, "-t", "8")...)
			startSource(t, "sh", append([]string{"-c", `sleep 14 && exec "$0" "$@"`, ffmpeg},
				ffmpegArgsFor(s, "/live", c.encode, c.format)...)...)
			waitSource(t, s, "/live")
			startSource(t, ffmpeg, ffmpegArgsFor(s, "/auto", c.encode, c.format)...)
			waitSource(t, s, "/auto")
			media := waitSegments(t, s, "/live", 3)
			checkPlayed(t, play(t, "http://"+s.addr+"/live/hls.m3u8"))
			_, body := httpGet(t, media)
			m := hlstest.CheckMedia(t, body)
			var disc int
			for _, seg := range m.Segments {
				if seg.Discontinuity {
					disc++
				}
				if seg.Date.IsZero() {
					t.Errorf("segment %s has no EXT-X-PROGRAM-DATE-TIME", seg.URI)
				}
			}
			if disc != 2 {
				t.Errorf("the media playlist marks %d discontinuities, want 2, at the switch to the fallback and back:\n%s", disc, body)
			}
			for _, want := range []string{
				"The mount has no source, so its listeners now receive its fallback's stream. mount=/live fallback=/auto",
				"A source connected to the mount while its listeners were receiving its fallback's stream. mount=/live",
			} {
				if !strings.Contains(s.logs.String(), want) {
					t.Errorf("logs lack %q", want)
				}
			}
		})
	}
}

// TestHLSFormatChange plays a mount over HLS whose source ends and is
// followed by one in a format packaged in another way, fMP4 and packed
// audio in either order. AVPlayer must go on with the new stream, and
// ffmpeg, which settles on the kind of the first segment it finds, must
// open the playlist after the change and decode it without errors.
func TestHLSFormatChange(t *testing.T) {
	ffmpeg := need(t, "ffmpeg")
	var play func(t *testing.T, url string) string
	if runtime.GOOS == "darwin" {
		play = avPlayer(t)
	}
	aac, mp3, opus, flac := hlsCodecs[0], hlsCodecs[1], hlsCodecs[2], hlsCodecs[3]
	for _, c := range []struct {
		name          string
		first, second hlsCodec
	}{{"opus to aac", opus, aac}, {"flac to mp3", flac, mp3}, {"aac to opus", aac, opus}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := startServerWith(t, "\n[[mount]]\npath = \"/live\"\nreconnect_grace = \"1s\"\nhls_segment = \"2s\"\nhls_window = 20\n"+quickTimeout)
			startSource(t, ffmpeg, ffmpegArgsFor(s, "/live", c.first.encode, c.first.format, "-t", "10")...)
			startSource(t, "sh", append([]string{"-c", `sleep 13 && exec "$0" "$@"`, ffmpeg},
				ffmpegArgsFor(s, "/live", c.second.encode, c.second.format)...)...)
			waitSegments(t, s, "/live", 3)
			address := "http://" + s.addr + "/live/hls.m3u8"
			if play != nil {
				out := play(t, address)
				positions := avPosition.FindAllStringSubmatch(out, -1)
				if len(positions) == 0 {
					t.Fatalf("AVPlayer played nothing:\n%s", out)
				}
				last, err := strconv.ParseFloat(positions[len(positions)-1][1], 64)
				// The first source's ten seconds end there at the latest.
				if err != nil || last < 13 || strings.Contains(out, "status failed") {
					t.Errorf("AVPlayer stopped at %.0f s, want it to play on after the change:\n%s", last, out)
				}
			} else {
				time.Sleep(hlsSeconds * time.Second)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			out, err := exec.CommandContext(ctx, ffmpeg, "-nostdin", "-hide_banner", "-loglevel", "error", "-live_start_index", "0", "-i", address, "-t", "6", "-f", "null", "-").CombinedOutput() //nolint:gosec // The arguments are the test's own.
			if err != nil || len(out) > 0 {
				t.Errorf("ffmpeg could not play the mount after the change: %v\n%s", err, out)
			}
		})
	}
}

// TestHLSFallbackFile plays a mount over HLS while its source stops, its
// fallback_file of three seconds plays several times over, and a new
// source connects. The media playlist must mark the switches with
// EXT-X-DISCONTINUITY and not the places where the file starts over, and
// the player must play through all of them without stalls or errors.
func TestHLSFallbackFile(t *testing.T) {
	ffmpeg := need(t, "ffmpeg")
	var play func(t *testing.T, url string) string
	if runtime.GOOS == "darwin" {
		play = avPlayer(t)
	} else {
		play = gstPlayer(t)
	}
	for _, c := range hlsCodecs {
		t.Run(strings.TrimPrefix(c.path, "/hls."), func(t *testing.T) {
			t.Parallel()
			file := makeFallbackFile(t, ffmpeg, "back-soon", 3, c.encode, c.format)
			s := startServerWith(t, fmt.Sprintf("\n[[mount]]\npath = \"/live\"\nfallback_file = %q\nreconnect_grace = \"1s\"\nhls_segment = \"2s\"\nhls_window = 30\n"+quickTimeout, file))
			// The file plays from startup until the first source connects,
			// and again from eight seconds later until the second does.
			startSource(t, ffmpeg, ffmpegArgsFor(s, "/live", c.encode, c.format, "-t", "8")...)
			startSource(t, "sh", append([]string{"-c", `sleep 18 && exec "$0" "$@"`, ffmpeg},
				ffmpegArgsFor(s, "/live", c.encode, c.format)...)...)
			eventually.True(t, 10*time.Second, "the first source to connect", func() bool {
				return strings.Contains(s.logs.String(), "while its listeners were receiving its fallback's stream. mount=/live")
			})
			media := waitSegments(t, s, "/live", 3)
			checkPlayed(t, play(t, "http://"+s.addr+"/live/hls.m3u8"))
			_, body := httpGet(t, media)
			m := hlstest.CheckMedia(t, body)
			var disc int
			for _, seg := range m.Segments {
				if seg.Discontinuity {
					disc++
				}
			}
			if disc != 3 {
				t.Errorf("the media playlist marks %d discontinuities, want 3, where the first source connects, leaves, and the second connects:\n%s", disc, body)
			}
			if !strings.Contains(s.logs.String(), "its listeners now receive its fallback_file, played in a loop. mount=/live") {
				t.Error("logs do not say that the file played")
			}
		})
	}
}

// TestHLSRewind streams three tones of 40 seconds each, faster than real
// time, to mounts that keep a rewind on disk. The rewind playlist must
// lead ffmpeg from the first segment through all of them, long after
// the normal playlist has left the first tones behind.
func TestHLSRewind(t *testing.T) {
	ffmpeg := need(t, "ffmpeg")
	const toneSeconds = 40
	tones := []int{400, 700, 1100}
	cache := filepath.Join(tempDir(t), "cache")
	extra := "unpaced_allowance = \"10m\"\nhls_rewind = \"10m\"\n"
	for _, c := range hlsCodecs {
		extra += fmt.Sprintf("\n[[mount]]\npath = %q\n", c.path)
	}
	s := startServerKeys(t, "127.0.0.1:"+strconv.Itoa(freePort(t)), fmt.Sprintf("cache_dir = %q\n", cache), extra)
	for _, c := range hlsCodecs {
		t.Run(strings.TrimPrefix(c.path, "/hls."), func(t *testing.T) {
			t.Parallel()
			args := []string{"-nostdin", "-v", "error"}
			for _, hz := range tones {
				args = append(args, "-f", "lavfi", "-i", fmt.Sprintf("sine=frequency=%d:duration=%d", hz, toneSeconds))
			}
			args = append(args, "-filter_complex", "concat=n=3:v=0:a=1")
			args = append(append(args, c.encode...), "-f", c.format, "-method", "PUT", fmt.Sprintf("http://source:%s@%s%s", password, s.addr, c.path))
			src := exec.CommandContext(t.Context(), ffmpeg, args...)
			if out, err := src.CombinedOutput(); err != nil {
				t.Fatalf("ffmpeg could not stream: %v\n%s", err, out)
			}
			// ffmpeg exits once the system has taken its stream, which
			// may be before Skywave has read all of it.
			eventually.True(t, 10*time.Second, "the source's stream to end", func() bool {
				return strings.Contains(s.logs.String(), "The source ended its stream. mount="+c.path+" ")
			})
			base := "http://" + s.addr + c.path
			_, body := httpGet(t, base+"/hls-rewind.m3u8")
			variant := hlstest.CheckMultivariant(t, body).URI
			// The last segment is cut a moment after the end is logged.
			total := 0.0
			eventually.True(t, 10*time.Second, fmt.Sprintf("the rewind playlist to list about %d seconds", 3*toneSeconds), func() bool {
				_, body = httpGet(t, base+"/"+variant)
				total = 0
				for _, seg := range hlstest.CheckMedia(t, body).Segments {
					total += seg.Duration
				}
				return total >= 3*toneSeconds-1
			})
			if total > 3*toneSeconds+1 {
				t.Fatalf("the rewind playlist lists %.3f seconds, want about %d:\n%s", total, 3*toneSeconds, body)
			}
			// ffmpeg's -t is a little less than the whole, since it
			// waits for more of a live playlist.
			const rate = 48000
			pcm, err := exec.CommandContext(t.Context(), ffmpeg, "-nostdin", "-v", "error", "-live_start_index", "0", "-i", base+"/hls-rewind.m3u8", //nolint:gosec // ffmpeg is found by need; the arguments are the test's own.
				"-t", strconv.Itoa(3*toneSeconds-3), "-f", "s16le", "-ac", "1", "-ar", strconv.Itoa(rate), "-").Output()
			if err != nil {
				t.Fatalf("ffmpeg could not play the rewind: %v", err)
			}
			if got := len(pcm) / 2 / rate; got < 3*toneSeconds-4 {
				t.Fatalf("ffmpeg decoded %d seconds of the rewind, want about %d", got, 3*toneSeconds-3)
			}
			for i, hz := range tones {
				from, to := (i*toneSeconds+1)*rate*2, ((i+1)*toneSeconds-4)*rate*2
				if got := toneOf(pcm[from:to], rate); got < float64(hz)-2 || got > float64(hz)+2 {
					t.Errorf("from second %d, the rewind holds a tone of %.0f Hz, want %d", i*toneSeconds+1, got, hz)
				}
			}
		})
	}
}

// TestHLSMetadata sets a mount's metadata with artist, title, album,
// year and artwork URL, then changes it while a player plays the mount
// over HLS. Every segment must carry its metadata, as a second ID3 tag
// in packed audio and an emsg box in fMP4, with the song in EXTINF, and
// AVPlayer must report both titles. GStreamer, which ignores emsg, must
// report both titles of packed audio and play fMP4 without errors.
func TestHLSMetadata(t *testing.T) {
	ffmpeg := need(t, "ffmpeg")
	var play func(t *testing.T, url string) string
	if runtime.GOOS == "darwin" {
		play = avPlayer(t)
	} else {
		play = gstPlayer(t)
	}
	for _, c := range hlsCodecs {
		if c.path == "/hls.mp3" || c.path == "/hls.oggflac" {
			continue // Packaged as AAC and Opus are.
		}
		t.Run(strings.TrimPrefix(c.path, "/hls."), func(t *testing.T) {
			t.Parallel()
			s := startServerWith(t, fmt.Sprintf("\n[[mount]]\npath = %q\nhls_segment = \"2s\"\nhls_window = 10\n", c.path))
			startSource(t, ffmpeg, ffmpegArgsFor(s, c.path, c.encode, c.format)...)
			waitSource(t, s, c.path)
			setTitle(t, s, c.path, "Artist One - Title One", "json",
				`{"artist":"Artist One","title":"Title One","album":"Album One","year":"2026","artwork_url":"https://example.com/one.jpg"}`)
			media := waitSegments(t, s, c.path, 1)
			eventually.True(t, 40*time.Second, "three segments with the first title", func() bool {
				_, body := httpGet(t, media)
				segs := hlstest.CheckMedia(t, body).Segments
				n := 0
				for _, seg := range segs {
					if seg.Title == "Artist One - Title One" {
						n++
					}
				}
				return n >= 3
			})
			checkSegmentMetadata(t, media, c, map[string]string{"TIT2": "Title One", "TPE1": "Artist One",
				"TALB": "Album One", "TDRC": "2026", "WXXX": "https://example.com/one.jpg"})
			changed := make(chan error, 1)
			second := time.AfterFunc(6*time.Second, func() {
				changed <- updateTitle(s, c.path, "Artist Two - Title Two")
			})
			defer second.Stop()
			out := play(t, "http://"+s.addr+c.path+"/hls.m3u8")
			if err := <-changed; err != nil {
				t.Fatal(err)
			}
			checkPlayed(t, out)
			fmp4 := c.parse == nil
			for _, title := range []string{"Title One", "Artist Two - Title Two"} {
				av, gst := "metadata id3/TIT2 "+title+"\n", " "+title+"\n"
				switch {
				case strings.Contains(out, "access segments="):
					if !strings.Contains(out, av) {
						t.Errorf("AVPlayer did not report the title %q:\n%s", title, out)
					}
				case !fmp4 && !regexp.MustCompile(`(?m)^title [\d.]+`+regexp.QuoteMeta(gst)).MatchString(out):
					t.Errorf("GStreamer did not report the title %q:\n%s", title, out)
				}
			}
			checkSegmentMetadata(t, media, c, map[string]string{"TIT2": "Artist Two - Title Two"})
		})
	}
}

// checkSegmentMetadata fails t unless the newest segment the media
// playlist at media lists carries exactly the ID3 frames want, and its
// EXTINF the song.
func checkSegmentMetadata(t *testing.T, media string, c hlsCodec, want map[string]string) {
	t.Helper()
	_, body := httpGet(t, media)
	segs := hlstest.CheckMedia(t, body).Segments
	seg := segs[len(segs)-1]
	status, data := httpGet(t, resolve(t, media, seg.URI))
	if status != http.StatusOK {
		t.Fatalf("segment %s answered %d", seg.URI, status)
	}
	var got map[string]string
	if c.parse == nil {
		got = hlstest.EmsgMetadata(t, data)
	} else {
		_, rest := hlstest.Timestamp(t, data)
		got, _ = hlstest.Metadata(t, rest)
	}
	if !maps.Equal(got, want) {
		t.Errorf("segment %s carries %q, want %q", seg.URI, got, want)
	}
	if song := want["TPE1"] + " - " + want["TIT2"]; want["TPE1"] != "" && seg.Title != song || want["TPE1"] == "" && seg.Title != want["TIT2"] {
		t.Errorf("segment %s has the EXTINF title %q", seg.URI, seg.Title)
	}
}
