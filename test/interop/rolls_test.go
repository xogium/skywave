// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build interop

package interop

import (
	"context"
	encbinary "encoding/binary"
	"fmt"
	"io"
	"math"
	"net/http"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/hls/hlstest"
)

// rollFormat is a format that files around a stream are tested in. The
// file and the stream are encoded apart, at different bitrates, as a
// station's are.
type rollFormat struct {
	name, format, demuxer string
	live, file            []string // Encoder arguments.
	rate                  int
}

var rollFormats = []rollFormat{
	{
		"mp3", "mp3", "mp3",
		[]string{"-c:a", "libmp3lame", "-b:a", "128k", "-content_type", "audio/mpeg"},
		[]string{"-c:a", "libmp3lame", "-b:a", "192k"}, 44100,
	},
	{
		"mp3 low bitrate", "mp3", "mp3",
		[]string{"-c:a", "libmp3lame", "-b:a", "48k", "-content_type", "audio/mpeg"},
		[]string{"-c:a", "libmp3lame", "-b:a", "64k"}, 44100,
	},
	{
		"aac", "adts", "aac",
		[]string{"-c:a", "aac", "-b:a", "96k", "-content_type", "audio/aac"},
		[]string{"-c:a", "aac", "-b:a", "128k"}, 44100,
	},
	{
		"opus", "ogg", "ogg",
		[]string{"-c:a", "libopus", "-b:a", "96k", "-ar", "48000", "-page_duration", "100000", "-content_type", "audio/ogg"},
		[]string{"-c:a", "libopus", "-b:a", "128k", "-ar", "48000"}, 48000,
	},
	{
		"oggflac", "ogg", "ogg",
		[]string{"-c:a", "flac", "-page_duration", "100000", "-content_type", "audio/ogg"},
		[]string{"-c:a", "flac", "-compression_level", "8"}, 44100,
	},
	{
		"flac", "flac", "flac",
		[]string{"-c:a", "flac", "-content_type", "audio/flac"},
		[]string{"-c:a", "flac", "-compression_level", "8"}, 44100,
	},
}

// The tones of the stream and of the file, which makeFallbackFile makes.
const (
	liveTone = 440
	fileTone = 880
)

// pcmOf decodes a recording with ffmpeg to mono samples at rate.
func pcmOf(t *testing.T, ffmpeg, demuxer, file string, rate int) []float64 {
	t.Helper()
	out, err := exec.CommandContext(context.Background(), ffmpeg, "-nostdin", "-v", "quiet", "-f", demuxer, "-i", file, //nolint:gosec // ffmpeg is found by need; the file is the test's own.
		"-f", "s16le", "-ac", "1", "-ar", fmt.Sprint(rate), "-").Output()
	if err != nil {
		t.Fatalf("ffmpeg could not decode the recording: %v", err)
	}
	return samples(out)
}

// samples returns 16-bit little-endian samples as numbers.
func samples(pcm []byte) []float64 {
	s := make([]float64, len(pcm)/2)
	for i := range s {
		s[i] = float64(int16(encbinary.LittleEndian.Uint16(pcm[2*i:]))) //nolint:gosec // The bits of a signed sample.
	}
	return s
}

// part is a stretch of decoded audio: a tone in Hz, or 0 for anything
// that is not one of the test's tones alone.
type part struct {
	tone    int
	seconds float64
}

// toneParts tells which tone each 10 ms of s hold, and joins them.
func toneParts(s []float64, rate int) []part {
	n := rate / 100
	var parts []part
	for ; len(s) >= n; s = s[n:] {
		var total float64
		for _, v := range s[:n] {
			total += v * v
		}
		tone := 0
		for _, hz := range []int{liveTone, fileTone} {
			// The least squares fit of a sine of that frequency, with
			// what it leaves over.
			var cc, cs, ss, cv, sv float64
			for i, v := range s[:n] {
				sin, cos := math.Sincos(2 * math.Pi * float64(hz*i) / float64(rate))
				cc, cs, ss, cv, sv = cc+cos*cos, cs+cos*sin, ss+sin*sin, cv+cos*v, sv+sin*v
			}
			det := cc*ss - cs*cs
			a, b := (cv*ss-sv*cs)/det, (sv*cc-cv*cs)/det
			// The tones that ffmpeg makes have an amplitude of 4096.
			if amp := math.Hypot(a, b); a*cv+b*sv > 0.98*total && amp > 3600 && amp < 4600 {
				tone = hz
			}
		}
		if len(parts) > 0 && parts[len(parts)-1].tone == tone {
			parts[len(parts)-1].seconds += 0.01
		} else {
			parts = append(parts, part{tone, 0.01})
		}
	}
	return parts
}

// checkTones checks that s holds the tones of want one after the other,
// each whole and without a break, and that what is heard where one ends
// and the next starts is short and no louder than they are. A tone's
// seconds are checked unless they are 0.
func checkTones(t *testing.T, s []float64, rate int, want []part) {
	t.Helper()
	parts := toneParts(s, rate)
	t.Logf("the recording decodes to %.2v", parts)
	const longest = 0.25 // Of an MP3 stream's silence at a low bitrate.
	var tones []part
	for i, p := range parts {
		switch {
		case p.tone != 0:
			tones = append(tones, p)
		case i > 0 && i < len(parts)-1 && p.seconds > longest:
			t.Errorf("%.2f seconds between two tones hold neither", p.seconds)
		}
	}
	if !slices.EqualFunc(tones, want, func(got, want part) bool {
		return got.tone == want.tone && (want.seconds == 0 || math.Abs(got.seconds-want.seconds) < longest)
	}) {
		t.Errorf("the recording holds the tones %.2v, want %.2v", tones, want)
	}
	var peak float64
	for _, v := range s {
		peak = max(peak, math.Abs(v))
	}
	if peak > 1.5*4096 {
		t.Errorf("the recording's loudest sample is %.0f, where the tones reach 4096: something clicks", peak)
	}
}

// cleanRecording checks that ffmpeg decodes file without errors.
func (f rollFormat) cleanRecording(t *testing.T, file string) {
	t.Helper()
	if f.format == "ogg" || f.format == "flac" {
		chainDecodes(t, file)
	} else {
		decodes(t, file)
	}
}

// TestPreroll has a listener join a mount with a preroll_file. The audio
// that ffmpeg and mpv decode must be the whole file, then the stream,
// with nothing else in between.
func TestPreroll(t *testing.T) {
	ffmpeg := need(t, "ffmpeg")
	mpv := optional(t, "mpv")
	for _, f := range rollFormats {
		t.Run(f.name, func(t *testing.T) {
			t.Parallel()
			file := makeFallbackFile(t, ffmpeg, "welcome", 3, f.file, f.format)
			s := startServerWith(t, fmt.Sprintf("\n[[mount]]\npath = \"/live\"\npreroll_file = %q\npreroll_repeat_after = \"0s\"\nburst_size = 8000\n", file))
			startSource(t, ffmpeg, ffmpegArgsFor(s, "/live", f.live, f.format)...)
			waitSource(t, s, "/live")
			time.Sleep(2 * time.Second) // So that a burst is there.
			want := []part{{fileTone, 3}, {liveTone, 0}}
			if mpv != "" {
				t.Run("mpv", func(t *testing.T) {
					t.Parallel()
					checkTones(t, samples(mpvDecodes(t, mpv, s, "/live", f.rate, 9)), f.rate, want)
				})
			}
			recording := record(t, s, "/live", 9*time.Second)
			f.cleanRecording(t, recording)
			checkTones(t, pcmOf(t, ffmpeg, f.demuxer, recording, f.rate), f.rate, want)
			if logs := s.logs.String(); strings.Contains(logs, "SW-ROLL") {
				t.Error("the server warned about the file")
			}
		})
	}
}

// TestPostroll has listeners play a mount with a postroll_file and a
// preroll_file, the same one, until their time is up, or until the source
// ends. They must hear all of the stream that they were sent, and then
// the whole file, with nothing else in between.
func TestPostroll(t *testing.T) {
	ffmpeg := need(t, "ffmpeg")
	mpv := optional(t, "mpv")
	for _, f := range rollFormats {
		file := makeFallbackFile(t, ffmpeg, "welcome", 3, f.file, f.format)
		for _, tt := range []struct {
			name, keys string
			source     []string
			want       []part
		}{
			{"limit", fmt.Sprintf("preroll_file = %q\npreroll_repeat_after = \"0s\"\nmax_listener_duration = \"7s\"\n", file), nil, []part{{fileTone, 3}, {liveTone, 0}, {fileTone, 3}}},
			{"end", "reconnect_grace = \"1s\"\n", []string{"-t", "8"}, []part{{liveTone, 0}, {fileTone, 3}}},
		} {
			for _, player := range []string{"ffmpeg", "mpv"} {
				t.Run(f.name+" "+tt.name+" "+player, func(t *testing.T) {
					t.Parallel()
					if player == "mpv" && mpv == "" {
						t.Skip("mpv is not installed")
					}
					s := startServerWith(t, fmt.Sprintf("\n[[mount]]\npath = \"/live\"\npostroll_file = %q\nburst_size = 8000\n%s", file, tt.keys))
					startSource(t, ffmpeg, ffmpegArgsFor(s, "/live", f.live, f.format, tt.source...)...)
					waitSource(t, s, "/live")
					time.Sleep(2 * time.Second) // So that a burst is there.
					if player == "mpv" {
						checkTones(t, samples(mpvDecodes(t, mpv, s, "/live", f.rate, 0)), f.rate, tt.want)
						return
					}
					recording := record(t, s, "/live", 30*time.Second)
					f.cleanRecording(t, recording)
					checkTones(t, pcmOf(t, ffmpeg, f.demuxer, recording, f.rate), f.rate, tt.want)
				})
			}
		}
	}
}

// startMidroll asks the server to play a mid-roll on path, as the
// mount's source user. It may run on a goroutine of its own.
func startMidroll(t *testing.T, s *server, path string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+s.addr+"/api/v1/midroll?mount="+path, nil)
	if err != nil {
		t.Error(err)
		return
	}
	req.SetBasicAuth("source", password)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Error(err)
		return
	}
	defer resp.Body.Close() //nolint:errcheck // Read in full.
	if body, err := io.ReadAll(resp.Body); err != nil || resp.StatusCode != http.StatusOK {
		t.Errorf("the server answered %d, %v: %s", resp.StatusCode, err, body)
	}
}

// TestMidroll has listeners play a mount while a mid-roll is asked for
// twice. They must hear the stream, the whole file and the stream again,
// each time, with nothing else in between.
func TestMidroll(t *testing.T) {
	ffmpeg := need(t, "ffmpeg")
	mpv := optional(t, "mpv")
	for _, f := range rollFormats {
		for _, player := range []string{"ffmpeg", "mpv"} {
			t.Run(f.name+" "+player, func(t *testing.T) {
				t.Parallel()
				if player == "mpv" && mpv == "" {
					t.Skip("mpv is not installed")
				}
				file := makeFallbackFile(t, ffmpeg, "ad", 3, f.file, f.format)
				s := startServerWith(t, fmt.Sprintf("\n[[mount]]\npath = \"/live\"\nmidroll_files = [%q]\nburst_size = 8000\n", file))
				startSource(t, ffmpeg, ffmpegArgsFor(s, "/live", f.live, f.format)...)
				waitSource(t, s, "/live")
				var wg sync.WaitGroup
				wg.Go(func() {
					time.Sleep(4 * time.Second)
					startMidroll(t, s, "/live")
					time.Sleep(6 * time.Second)
					startMidroll(t, s, "/live")
				})
				defer wg.Wait()
				want := []part{{liveTone, 0}, {fileTone, 3}, {liveTone, 0}, {fileTone, 3}, {liveTone, 0}}
				if player == "mpv" {
					checkTones(t, samples(mpvDecodes(t, mpv, s, "/live", f.rate, 18)), f.rate, want)
					return
				}
				recording := record(t, s, "/live", 18*time.Second)
				f.cleanRecording(t, recording)
				checkTones(t, pcmOf(t, ffmpeg, f.demuxer, recording, f.rate), f.rate, want)
			})
		}
	}
}

// TestHLSMidroll plays a mount over HLS while a mid-roll plays. The media
// playlist must mark both changes with EXT-X-DISCONTINUITY, and the player
// must play through them without stalls or errors.
func TestHLSMidroll(t *testing.T) {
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
			file := makeFallbackFile(t, ffmpeg, "ad", 5, c.encode, c.format)
			s := startServerWith(t, fmt.Sprintf("\n[[mount]]\npath = \"/live\"\nmidroll_files = [%q]\nhls_segment = \"2s\"\nhls_window = 30\n", file))
			startSource(t, ffmpeg, ffmpegArgsFor(s, "/live", c.encode, c.format)...)
			waitSource(t, s, "/live")
			media := waitSegments(t, s, "/live", 3)
			var wg sync.WaitGroup
			wg.Go(func() {
				time.Sleep(4 * time.Second)
				startMidroll(t, s, "/live")
			})
			defer wg.Wait()
			checkPlayed(t, play(t, "http://"+s.addr+"/live/hls.m3u8"))
			_, body := httpGet(t, media)
			disc := 0
			for _, seg := range hlstest.CheckMedia(t, body).Segments {
				if seg.Discontinuity {
					disc++
				}
			}
			if disc != 2 {
				t.Errorf("the media playlist marks %d discontinuities, want 2, where the file starts and where it ends:\n%s", disc, body)
			}
		})
	}
}

// TestRollsAVPlayer plays a mount with all three kinds of files with
// AVPlayer, as a plain stream rather than over HLS, until the listener's
// time is up. The player must show the title of each, and play to the end
// without stalls or errors.
func TestRollsAVPlayer(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("AVPlayer is part of macOS")
	}
	ffmpeg := need(t, "ffmpeg")
	play := avPlayer(t)
	for _, f := range rollFormats {
		if f.format == "flac" {
			continue // AVPlayer does not play it as a plain stream.
		}
		t.Run(f.name, func(t *testing.T) {
			t.Parallel()
			file := makeFallbackFile(t, ffmpeg, "roll", 3, f.file, f.format)
			s := startServerWith(t, fmt.Sprintf("\n[[mount]]\npath = \"/live\"\npreroll_file = %q\npreroll_title = \"Hello\"\npreroll_repeat_after = \"0s\"\n"+
				"midroll_files = [%q]\nmidroll_title = \"Announcement\"\npostroll_file = %q\npostroll_title = \"Goodbye\"\nmax_listener_duration = \"14s\"\nburst_size = 16000\n", file, file, file))
			startSource(t, ffmpeg, ffmpegArgsFor(s, "/live", f.live, f.format)...)
			waitSource(t, s, "/live")
			time.Sleep(3 * time.Second) // So that a burst is there.
			var wg sync.WaitGroup
			wg.Go(func() {
				time.Sleep(7 * time.Second)
				startMidroll(t, s, "/live")
			})
			defer wg.Wait()
			out := play(t, "http://"+s.addr+"/live")
			rest := out
			for _, title := range []string{"Hello", "Announcement", "Goodbye"} {
				_, after, ok := strings.Cut(rest, "metadata icy/StreamTitle "+title)
				if !ok {
					t.Errorf("AVPlayer did not come to the file with the title %s", title)
					break
				}
				rest = after
			}
			positions := avPosition.FindAllStringSubmatch(out, -1)
			last := 0.0
			if len(positions) > 0 {
				last, _ = strconv.ParseFloat(positions[len(positions)-1][1], 64)
			}
			// The time the listener had, and the file after it.
			if last < 16.5 || strings.Contains(out, "stalled") || strings.Contains(out, "status failed") || strings.Contains(out, "\nerror ") {
				t.Errorf("AVPlayer played %.1f seconds, want at least 16.5 without stalls or errors:\n%s", last, out)
			}
		})
	}
}
