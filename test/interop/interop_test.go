// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build interop

// Package interop runs the skywave binary against real third-party
// sources and checks what a listener receives with ffprobe. Every
// stream is a test tone generated on the fly; no audio files are used.
//
// The tests run only with -tags interop; scripts/interop.sh runs them.
// A test whose tool is not installed is skipped, unless the tool is
// listed in SKYWAVE_INTEROP_REQUIRE (comma-separated), as CI does, in
// which case it fails.
//
// SKYWAVE_INTEROP_KEEP names a directory that receives what a failed test
// worked with: recordings, decoded audio, generated files, configurations
// and the server's log.
package interop

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/codec/adts"
	"github.com/xogium/skywave/internal/codec/flac"
	"github.com/xogium/skywave/internal/codec/mp3"
	"github.com/xogium/skywave/internal/eventually"
)

func ffmpegArgs(s *server, path string, extra ...string) []string {
	return ffmpegArgsFor(s, path, []string{"-c:a", "libmp3lame", "-b:a", "128k", "-content_type", "audio/mpeg"}, "mp3", extra...)
}

// sourceToneSeconds is how long a test source's tone lasts. Each test
// stops its source when it ends, and one that needs a shorter stream
// passes -t, so the tone only has to outlast the longest test: one that
// starts several players per step, as TestICYTitles does, can take more
// than a minute on a busy machine.
const sourceToneSeconds = 600

// ffmpegArgsFor returns ffmpeg arguments that stream a tone encoded with
// encode, in the muxer format, to path.
func ffmpegArgsFor(s *server, path string, encode []string, format string, extra ...string) []string {
	args := []string{"-nostdin", "-hide_banner", "-loglevel", "warning", "-re",
		"-f", "lavfi", "-i", fmt.Sprintf("sine=frequency=440:duration=%d", sourceToneSeconds)}
	args = append(args, encode...)
	args = append(args, extra...)
	return append(args, "-f", format, "icecast://source:"+password+"@"+s.addr+path)
}

func TestFFmpegPut(t *testing.T) {
	ffmpeg := need(t, "ffmpeg")
	s := startServer(t, "/put")
	startSource(t, ffmpeg, ffmpegArgs(s, "/put")...)
	file := record(t, s, "/put", 3*time.Second)
	if line := sourceLine(t, s, "/put"); !strings.Contains(line, "method=PUT ") {
		t.Errorf("ffmpeg did not connect with PUT: %s", line)
	}
	probe(t, file, "mp3", 2)
	wholeFrames(t, file, mp3.Parse)
}

func TestFFmpegAAC(t *testing.T) {
	ffmpeg := need(t, "ffmpeg")
	s := startServer(t)
	startSource(t, ffmpeg, ffmpegArgsFor(s, "/aac", []string{"-c:a", "aac", "-b:a", "96k", "-content_type", "audio/aac"}, "adts")...)
	file := record(t, s, "/aac", 3*time.Second)
	if line := sourceLine(t, s, "/aac"); !strings.Contains(line, "format=aac") {
		t.Errorf("the AAC source was not framed: %s", line)
	}
	probe(t, file, "aac", 2)
	wholeFrames(t, file, adts.Parse)
}

// TestFFmpegMountOnTheFly streams to a path that has no [[mount]] table.
func TestFFmpegMountOnTheFly(t *testing.T) {
	ffmpeg := need(t, "ffmpeg")
	s := startServer(t)
	startSource(t, ffmpeg, ffmpegArgs(s, "/unlisted")...)
	file := record(t, s, "/unlisted", 3*time.Second)
	if line := sourceLine(t, s, "/unlisted"); !strings.Contains(line, "created the mount on the fly") {
		t.Errorf("the source did not create its mount: %s", line)
	}
	probe(t, file, "mp3", 2)
}

func TestFFmpegSource(t *testing.T) {
	ffmpeg := need(t, "ffmpeg")
	s := startServer(t, "/source")
	startSource(t, ffmpeg, ffmpegArgs(s, "/source", "-legacy_icecast", "1")...)
	file := record(t, s, "/source", 3*time.Second)
	if line := sourceLine(t, s, "/source"); !strings.Contains(line, "method=SOURCE ") {
		t.Errorf("ffmpeg -legacy_icecast 1 did not connect with SOURCE: %s", line)
	}
	probe(t, file, "mp3", 2)
	wholeFrames(t, file, mp3.Parse)
}

// hasEncoder reports whether ffmpeg has the encoder name.
func hasEncoder(t *testing.T, ffmpeg, name string) bool {
	t.Helper()
	out, err := exec.CommandContext(context.Background(), ffmpeg, "-hide_banner", "-encoders").Output()
	if err != nil {
		t.Fatalf("ffmpeg could not list its encoders: %v", err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		if f := strings.Fields(line); len(f) >= 2 && f[1] == name {
			return true
		}
	}
	return false
}

// TestFFmpegOgg streams Ogg Opus and Ogg FLAC from ffmpeg and checks
// that a listener joining several seconds in receives the stream's
// header pages, then whole pages from a point where it can decode.
func TestFFmpegOgg(t *testing.T) {
	ffmpeg := need(t, "ffmpeg")
	for _, tt := range []struct {
		name, codec, head string
		encode            []string
		rate              int64
	}{
		{"opus", "opus", "OpusHead", []string{"-c:a", "libopus", "-b:a", "256k"}, 48000},
		{"flac", "flac", "\x7fFLAC", []string{"-c:a", "flac"}, 44100},
		{"vorbis", "vorbis", "\x01vorbis", []string{"-c:a", "libvorbis"}, 44100},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if !hasEncoder(t, ffmpeg, tt.encode[1]) {
				t.Skipf("this ffmpeg has no %s encoder", tt.encode[1])
			}
			s := startServer(t)
			path := "/" + tt.name
			encode := append(slices.Clone(tt.encode), "-content_type", "audio/ogg")
			startSource(t, ffmpeg, ffmpegArgsFor(s, path, encode, "ogg")...)
			waitSource(t, s, path)
			time.Sleep(8 * time.Second) // Past the burst, so the next listener joins mid-stream.
			file := record(t, s, path, 3*time.Second)
			if line := sourceLine(t, s, path); !strings.Contains(line, "format=ogg") {
				t.Errorf("the Ogg source was not framed: %s", line)
			}
			probe(t, file, tt.codec, 1)
			oggJoin(t, file, tt.head, tt.rate)
			decodes(t, file)
		})
	}
}

// TestFFmpegFLAC streams native FLAC from ffmpeg and checks that a
// listener joining several seconds in receives the fLaC marker and
// STREAMINFO, marked as the last metadata block, then whole frames.
func TestFFmpegFLAC(t *testing.T) {
	ffmpeg := need(t, "ffmpeg")
	s := startServer(t)
	startSource(t, ffmpeg, ffmpegArgsFor(s, "/flac", []string{"-c:a", "flac", "-content_type", "audio/flac"}, "flac")...)
	waitSource(t, s, "/flac")
	time.Sleep(8 * time.Second) // Past the burst, so the next listener joins mid-stream.
	file := record(t, s, "/flac", 3*time.Second)
	if line := sourceLine(t, s, "/flac"); !strings.Contains(line, "format=flac") {
		t.Errorf("the FLAC source was not framed: %s", line)
	}
	data, err := os.ReadFile(file) //nolint:gosec // The test's own recording.
	if err != nil {
		t.Fatal(err)
	}
	if len(data) < 42 || string(data[:4]) != "fLaC" || data[4] != 0x80 || !flac.IsStreamInfo(data[4:42]) {
		t.Fatalf("the recording does not start with fLaC and a STREAMINFO block marked last: %x", data[:min(8, len(data))])
	}
	if frames, garbage := flacUnits(data); garbage != 0 || frames < 10 {
		t.Errorf("the recording holds %d whole frames and %d bytes that are not part of one", frames, garbage)
	}
	// A live FLAC stream's STREAMINFO gives no total length, so ffprobe
	// reports no duration; the frame count above stands in for it.
	probe(t, file, "flac", 0)
	decodes(t, file)
}

func TestLiquidsoap(t *testing.T) {
	liquidsoap := need(t, "liquidsoap")
	s := startServer(t, "/liquidsoap")
	host, port, err := net.SplitHostPort(s.addr)
	if err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf("output.icecast(%%vorbis, host=%q, port=%s, password=%q, mount=%q, sine(440.))",
		host, port, password, "/liquidsoap")
	startSource(t, liquidsoap, script)
	file := record(t, s, "/liquidsoap", 4*time.Second)
	// Record how this Liquidsoap version connects, without assuming it.
	t.Logf("Liquidsoap connected: %s", sourceLine(t, s, "/liquidsoap"))
	probe(t, file, "vorbis", 2)
}

// TestLiquidsoapShoutcast streams MP3 from Liquidsoap's Shoutcast output
// to a Shoutcast address, one port above the HTTP address Liquidsoap is
// given, and checks that the stream plays and that the title Liquidsoap
// sends to /admin.cgi on the HTTP address reaches the mount.
func TestLiquidsoapShoutcast(t *testing.T) {
	liquidsoap := need(t, "liquidsoap")
	ffmpeg := need(t, "ffmpeg")
	track := filepath.Join(tempDir(t), "track.mp3")
	gen := exec.CommandContext(context.Background(), ffmpeg, "-nostdin", "-loglevel", "error", //nolint:gosec // ffmpeg is found by need; the output is in the test's directory.
		"-f", "lavfi", "-i", "sine=frequency=440:duration=60", "-c:a", "libmp3lame", "-b:a", "128k",
		"-metadata", "title=Shoutcast Song", "-metadata", "artist=Skywave Test", track)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("could not make the test track: %v\n%s", err, out)
	}
	// Shoutcast encoders stream to the port above the one they are given.
	port := 0
	for range 20 {
		port = freePort(t)
		var lc net.ListenConfig
		ln, err := lc.Listen(context.Background(), "tcp4", "127.0.0.1:"+strconv.Itoa(port+1))
		if err == nil {
			_ = ln.Close()
			break
		}
	}
	extra := fmt.Sprintf("\n[[server.listener]]\naddress = \"127.0.0.1:%d\"\nshoutcast_mount = \"/sc\"\n", port+1)
	s := startServerAt(t, "127.0.0.1:"+strconv.Itoa(port), extra)
	script := fmt.Sprintf("output.shoutcast(%%mp3, host=%q, port=%d, password=%q, mksafe(single(%q)))", "127.0.0.1", port, password, track)
	startSource(t, liquidsoap, script)
	file := record(t, s, "/sc", 4*time.Second)
	t.Logf("Liquidsoap connected: %s", sourceLine(t, s, "/sc"))
	if line := sourceLine(t, s, "/sc"); !strings.Contains(line, "protocol=shoutcast") {
		t.Errorf("the source did not connect over the Shoutcast protocol: %s", line)
	}
	probe(t, file, "mp3", 2)
	eventually.True(t, 30*time.Second, "Liquidsoap to update the title", func() bool {
		return strings.Contains(s.logs.String(), "Shoutcast Song")
	})
	// Record what this Liquidsoap version sends, without assuming it.
	for line := range strings.Lines(s.logs.String()) {
		if strings.Contains(line, "mount=/sc") || strings.Contains(line, "SW-SHOUTCAST") || strings.Contains(line, "SW-METADATA") {
			t.Logf("server: %s", strings.TrimSpace(line))
		}
	}
}

// TestLiquidsoapOgg plays two tagged tracks through Liquidsoap as Ogg
// Opus, with its own Opus encoder and with its ffmpeg encoder. Both
// start a new link of the chained stream for each track, with the
// track's tags in its comment header, and Skywave sets the mount's title
// from them.
func TestLiquidsoapOgg(t *testing.T) {
	liquidsoap := need(t, "liquidsoap")
	ffmpeg := need(t, "ffmpeg")
	ffprobe := need(t, "ffprobe")
	dir := tempDir(t)
	tracks := make([]string, 2)
	for i, title := range []string{"First Song", "Second Song"} {
		tracks[i] = filepath.Join(dir, fmt.Sprintf("track%d.mp3", i))
		gen := exec.CommandContext(context.Background(), ffmpeg, "-nostdin", "-loglevel", "error", //nolint:gosec // ffmpeg is found by need; the output is in the test's directory.
			"-f", "lavfi", "-i", fmt.Sprintf("sine=frequency=%d:duration=6", 440+i*110), "-c:a", "libmp3lame", "-b:a", "128k",
			"-metadata", "title="+title, "-metadata", "artist=Skywave Test", tracks[i])
		if out, err := gen.CombinedOutput(); err != nil {
			t.Fatalf("could not make a test track: %v\n%s", err, out)
		}
	}
	for _, tt := range []struct{ name, encoder string }{
		{"opus", "%ogg(%opus)"},
		// libopus encodes only at 48 kHz and below, not at Liquidsoap's 44.1.
		{"ffmpeg", `%ffmpeg(format="ogg", %audio(codec="libopus", samplerate=48000, b="128k"))`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := startServer(t)
			host, port, err := net.SplitHostPort(s.addr)
			if err != nil {
				t.Fatal(err)
			}
			path := "/ls" + tt.name
			script := fmt.Sprintf("output.icecast(%s, host=%q, port=%s, password=%q, mount=%q, mksafe(sequence([once(single(%q)), single(%q)])))",
				tt.encoder, host, port, password, path, tracks[0], tracks[1])
			startSource(t, liquidsoap, script)
			// From the start, across the change of track six seconds in.
			file := record(t, s, path, 12*time.Second)
			// Record what this Liquidsoap version sends, without assuming it.
			for line := range strings.Lines(s.logs.String()) {
				if strings.Contains(line, "mount="+path) {
					t.Logf("server: %s", strings.TrimSpace(line))
				}
			}
			if line := sourceLine(t, s, path); !strings.Contains(line, "format=ogg") {
				t.Fatalf("Liquidsoap's Ogg stream was not framed: %s", line)
			}
			links := oggLinks(t, file)
			t.Logf("the recording holds %d links", links)
			t.Cleanup(func() {
				if t.Failed() {
					for _, line := range oggPages(t, file) {
						t.Logf("recording: %s", line)
					}
				}
			})
			oggChain(t, file)
			chainDecodes(t, file)
			if links < 2 {
				t.Errorf("the stream has %d links, want a new one for the second track", links)
			}
			for _, title := range []string{"First Song", "Second Song"} {
				want := `title="Skywave Test - ` + title + `"`
				if !strings.Contains(s.logs.String(), "The source's stream set the mount's title. mount="+path) || !strings.Contains(s.logs.String(), want) {
					t.Errorf("the stream did not set the title %s", want)
				}
			}
			if got := icyTitle(t, s, path); got != "Skywave Test - Second Song" {
				t.Errorf("a listener asking for ICY metadata got the title %q, want the second track's", got)
			}
			t.Logf("ffprobe reads the ICY title %q", ffprobeTitle(t, ffprobe, s, path))
			late := record(t, s, path, 3*time.Second)
			oggJoin(t, late, "OpusHead", 1)
			oggChain(t, late, 1)
			chainDecodes(t, late)
		})
	}
}
