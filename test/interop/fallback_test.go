// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build interop

package interop

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/codec/adts"
	"github.com/xogium/skywave/internal/codec/mp3"
	"github.com/xogium/skywave/internal/eventually"
)

// makeFallbackFile encodes seconds of a tone as a file named name with
// encode, the arguments of a source, and returns its path.
func makeFallbackFile(t *testing.T, ffmpeg, name string, seconds int, encode []string, format string) string {
	t.Helper()
	file := filepath.Join(tempDir(t), name)
	args := []string{"-nostdin", "-v", "error", "-f", "lavfi", "-i", fmt.Sprintf("sine=frequency=880:duration=%d", seconds)}
	for i := 0; i < len(encode); i += 2 {
		if encode[i] != "-content_type" {
			args = append(args, encode[i], encode[i+1])
		}
	}
	args = append(args, "-metadata", "title=Back soon", "-f", format, file)
	if out, err := exec.CommandContext(context.Background(), ffmpeg, args...).CombinedOutput(); err != nil { //nolint:gosec // ffmpeg is found by need; the arguments are the test's own.
		t.Fatalf("ffmpeg could not make the file: %v\n%s", err, out)
	}
	return file
}

// mpvPlays plays the mount at path with mpv for seconds and fails unless
// the audio it decoded, a mono stream at rate, is about that long. mpv's
// own clock does not tell: it starts again wherever native FLAC frame
// numbers do.
func mpvPlays(t *testing.T, mpv string, s *server, path string, rate, seconds int) {
	t.Helper()
	// It takes a moment to start, and receives a burst of up to a few
	// seconds at once.
	if played := float64(len(mpvDecodes(t, mpv, s, path, rate, seconds))) / float64(2*rate); played < float64(seconds)-2 || played > float64(seconds)+8 {
		t.Errorf("mpv decoded %.1f seconds of audio from %s in %d seconds", played, path, seconds)
	}
}

// mpvDecodes plays the mount at path with mpv for seconds, checks that it
// plays until then without decoding errors, and returns the audio it
// decoded as mono 16-bit samples at rate. With 0 seconds, the stream must
// end instead, within half a minute.
func mpvDecodes(t *testing.T, mpv string, s *server, path string, rate, seconds int) []byte {
	t.Helper()
	ends := seconds == 0
	if ends {
		seconds = 30
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(seconds)*time.Second)
	defer cancel()
	file := filepath.Join(tempDir(t), "pcm")
	cmd := exec.CommandContext(ctx, mpv, "--no-config", "--no-video", "--ao=pcm", "--ao-pcm-file="+file, "--ao-pcm-waveheader=no", //nolint:gosec // mpv is found by optional; the URL is the test server's.
		"--audio-format=s16", "--audio-samplerate="+strconv.Itoa(rate), "--audio-channels=mono", "--msg-level=all=warn", "--term-status-msg=", "http://"+s.addr+path)
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 10 * time.Second
	out, _ := cmd.CombinedOutput() // The test stops it, so its exit status says nothing.
	if ended := ctx.Err() == nil; ended != ends {
		t.Errorf("mpv stopped playing %s on its own: %v, want %v:\n%s", path, ended, ends, out)
	}
	if strings.Contains(string(out), "Error decoding") {
		t.Errorf("mpv reported errors decoding %s:\n%s", path, out)
	}
	pcm, err := os.ReadFile(file) //nolint:gosec // The path is in the test's own temporary directory.
	if err != nil {
		t.Fatalf("mpv played nothing from %s: %v\n%s", path, err, out)
	}
	return pcm
}

// TestTakeover has a second ffmpeg source take over a mount whose
// on_source_conflict is replace while a listener plays it. The second
// stream can continue the first, so the listener stays connected and
// receives it after the first, at a frame boundary: for Ogg, after the
// first link's last page, as a new link; for FLAC, without a second
// STREAMINFO.
func TestTakeover(t *testing.T) {
	ffmpeg := need(t, "ffmpeg")
	for _, tt := range []struct {
		name, format string
		encode       []string
	}{
		{"mp3", "mp3", []string{"-c:a", "libmp3lame", "-b:a", "128k", "-content_type", "audio/mpeg"}},
		{"opus", "ogg", []string{"-c:a", "libopus", "-b:a", "128k", "-ar", "48000", "-content_type", "audio/ogg"}},
		{"flac", "flac", []string{"-c:a", "flac", "-content_type", "audio/flac"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := startServerWith(t, "\n[[mount]]\npath = \"/takeover\"\non_source_conflict = \"replace\"\n")
			startSource(t, ffmpeg, ffmpegArgsFor(s, "/takeover", tt.encode, tt.format)...)
			waitSource(t, s, "/takeover")
			// The second source connects four seconds into the recording.
			startSource(t, "sh", append([]string{"-c", `sleep 4 && exec "$0" "$@"`, ffmpeg},
				ffmpegArgsFor(s, "/takeover", tt.encode, tt.format)...)...)
			file := record(t, s, "/takeover", 12*time.Second)
			logs := s.logs.String()
			if !strings.Contains(logs, "took over the mount from the source that was connected") {
				t.Fatalf("the second source did not take the mount over")
			}
			if !strings.Contains(logs, "so they stayed connected. mount=/takeover") {
				t.Errorf("Skywave did not log that the listeners stayed connected")
			}
			if strings.Contains(logs, "A listener was disconnected because the stream it was playing ended. mount=/takeover") {
				t.Errorf("the listener was disconnected at the takeover")
			}
			switch tt.name {
			case "mp3":
				probe(t, file, "mp3", 10)
				decodes(t, file)
			case "opus":
				if links := oggLinks(t, file); links != 2 {
					t.Errorf("the recording holds %d links, want 2: the first source's and the second's", links)
				}
				t.Cleanup(func() {
					if t.Failed() {
						for _, line := range oggPages(t, file) {
							t.Logf("recording: %s", line)
						}
					}
				})
				oggChain(t, file)
				chainDecodes(t, file)
			case "flac":
				data, err := os.ReadFile(file) //nolint:gosec // The test's own recording.
				if err != nil {
					t.Fatal(err)
				}
				// 12 seconds at 44.1 kHz in ffmpeg's 4608-sample frames is
				// about 115 frames.
				if frames, garbage := flacUnits(data); garbage != 0 || frames < 100 {
					t.Errorf("the recording holds %d whole frames and %d bytes that are not part of one, want over 100 and none", frames, garbage)
				}
				chainDecodes(t, file)
			}
		})
	}
}

// TestFallback has a listener of /live, whose fallback is /auto, a mount
// created on the fly by its own ffmpeg source, stay connected while the
// source of /live stops, /live plays /auto after its reconnect grace
// time, and a new source connects to /live again. For Ogg, the recording
// is a chain of three links: the first source's, /auto's and the new
// source's; for FLAC, one stream without a second STREAMINFO.
func TestFallback(t *testing.T) {
	ffmpeg := need(t, "ffmpeg")
	for _, tt := range []struct {
		name, format string
		encode       []string
	}{
		{"mp3", "mp3", []string{"-c:a", "libmp3lame", "-b:a", "128k", "-content_type", "audio/mpeg"}},
		{"opus", "ogg", []string{"-c:a", "libopus", "-b:a", "128k", "-ar", "48000", "-content_type", "audio/ogg"}},
		{"flac", "flac", []string{"-c:a", "flac", "-content_type", "audio/flac"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := startServerWith(t, "\n[[mount]]\npath = \"/live\"\nfallback = \"/auto\"\nreconnect_grace = \"1s\"\n"+quickTimeout)
			startSource(t, ffmpeg, ffmpegArgsFor(s, "/auto", tt.encode, tt.format)...)
			waitSource(t, s, "/auto")
			// The first source of /live stops after four seconds; the next
			// connects eight seconds after it started.
			startSource(t, ffmpeg, ffmpegArgsFor(s, "/live", tt.encode, tt.format, "-t", "4")...)
			startSource(t, "sh", append([]string{"-c", `sleep 8 && exec "$0" "$@"`, ffmpeg},
				ffmpegArgsFor(s, "/live", tt.encode, tt.format)...)...)
			file := record(t, s, "/live", 13*time.Second)
			logs := s.logs.String()
			for _, want := range []string{
				"The mount has no source, so its listeners now receive its fallback's stream. mount=/live fallback=/auto",
				"A source connected to the mount while its listeners were receiving its fallback's stream. mount=/live",
				"so they stayed connected. mount=/live",
			} {
				if !strings.Contains(logs, want) {
					t.Errorf("logs lack %q", want)
				}
			}
			if strings.Contains(logs, "A listener was disconnected because the stream it was playing ended. mount=/live") {
				t.Errorf("the listener was disconnected")
			}
			switch tt.name {
			case "mp3":
				probe(t, file, "mp3", 11)
				decodes(t, file)
			case "opus":
				if links := oggLinks(t, file); links != 3 {
					t.Errorf("the recording holds %d links, want 3: the first source's, the fallback's and the second source's", links)
				}
				t.Cleanup(func() {
					if t.Failed() {
						for _, line := range oggPages(t, file) {
							t.Logf("recording: %s", line)
						}
					}
				})
				oggChain(t, file, 2)
				chainDecodes(t, file)
			case "flac":
				data, err := os.ReadFile(file) //nolint:gosec // The test's own recording.
				if err != nil {
					t.Fatal(err)
				}
				if frames, garbage := flacUnits(data); garbage != 0 || frames < 100 {
					t.Errorf("the recording holds %d whole frames and %d bytes that are not part of one, want over 100 and none", frames, garbage)
				}
				chainDecodes(t, file)
			}
		})
	}
}

// TestFallbackFile streams each format to a mount with a fallback_file
// of two seconds made by ffmpeg, stops the source, and lets another
// connect after the file has started over several times. The listener
// must stay connected throughout and receive whole frames or links that
// ffmpeg decodes, and mpv must play across the file's seams.
func TestFallbackFile(t *testing.T) {
	ffmpeg := need(t, "ffmpeg")
	mpv := optional(t, "mpv")
	for _, tt := range []struct {
		name, format string
		encode       []string
	}{
		{"mp3", "mp3", []string{"-c:a", "libmp3lame", "-b:a", "128k", "-content_type", "audio/mpeg"}},
		{"aac", "adts", []string{"-c:a", "aac", "-b:a", "96k", "-content_type", "audio/aac"}},
		{"opus", "ogg", []string{"-c:a", "libopus", "-b:a", "128k", "-ar", "48000", "-content_type", "audio/ogg"}},
		{"oggflac", "ogg", []string{"-c:a", "flac", "-content_type", "audio/ogg"}},
		{"flac", "flac", []string{"-c:a", "flac", "-content_type", "audio/flac"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			file := makeFallbackFile(t, ffmpeg, "back-soon", 2, tt.encode, tt.format)
			s := startServerWith(t, fmt.Sprintf("\n[[mount]]\npath = \"/live\"\nfallback_file = %q\nreconnect_grace = \"1s\"\n"+quickTimeout+
				"\n[[mount]]\npath = \"/file\"\nfallback_file = %q\n", file, file))
			startSource(t, ffmpeg, ffmpegArgsFor(s, "/live", tt.encode, tt.format, "-t", "4")...)
			// The mount plays the file until the source's first audio is
			// published, a moment after it connects. A listener that joined
			// before then would be set up for the file's stream, which a
			// FLAC source, with larger frames, cannot continue.
			eventually.True(t, 10*time.Second, "the first source's audio to replace the file's", func() bool {
				logs := s.logs.String()
				return strings.Contains(logs, "so they stayed connected. mount=/live") ||
					strings.Contains(logs, "new listeners receive the new one. mount=/live")
			})
			before := len(s.logs.String())
			startSource(t, "sh", append([]string{"-c", `sleep 11 && exec "$0" "$@"`, ffmpeg},
				ffmpegArgsFor(s, "/live", tt.encode, tt.format)...)...)
			if mpv != "" {
				t.Run("mpv", func(t *testing.T) {
					t.Parallel()
					rate := 44100
					if tt.name == "opus" {
						rate = 48000
					}
					mpvPlays(t, mpv, s, "/file", rate, 9)
				})
			}
			recording := record(t, s, "/live", 15*time.Second)
			logs := s.logs.String()
			if !strings.Contains(logs, "its listeners now receive its fallback_file, played in a loop. mount=/live fallback_file=back-soon") {
				t.Error("logs do not say that the file played")
			}
			for _, bad := range []string{"SW-FALLBACK", "because the stream it was playing ended. mount=/live"} {
				if strings.Contains(logs, bad) {
					t.Errorf("logs hold %q", bad)
				}
			}
			if !strings.Contains(logs[before:], "so they stayed connected. mount=/live") {
				t.Error("logs do not say that the listener stayed connected when the second source came")
			}
			switch tt.name {
			case "mp3":
				probe(t, recording, "mp3", 13)
				wholeFrames(t, recording, mp3.Parse)
				decodes(t, recording)
			case "aac":
				wholeFrames(t, recording, adts.Parse)
				decodes(t, recording)
			case "opus", "oggflac":
				if links := oggLinks(t, recording); links < 5 {
					t.Errorf("the recording holds %d links, want at least 5: the two sources' and one per pass of the file", links)
				}
				oggChain(t, recording, 1, 2)
				chainDecodes(t, recording)
			case "flac":
				data, err := os.ReadFile(recording) //nolint:gosec // The test's own recording.
				if err != nil {
					t.Fatal(err)
				}
				if frames, garbage := flacUnits(data); garbage != 0 || frames < 100 {
					t.Errorf("the recording holds %d whole frames and %d bytes that are not part of one, want over 100 and none", frames, garbage)
				}
				chainDecodes(t, recording)
			}
		})
	}
}
