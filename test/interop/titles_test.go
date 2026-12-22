// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build interop

package interop

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/eventually"
)

// setTitle sets path's title through /admin/metadata with the source
// credentials, and fails unless Skywave accepts it.
func setTitle(t *testing.T, s *server, path, title string, extra ...string) {
	t.Helper()
	if err := updateTitle(s, path, title, extra...); err != nil {
		t.Fatal(err)
	}
}

// updateTitle is setTitle for goroutines other than the test's own: it
// returns what failed.
func updateTitle(s *server, path, title string, extra ...string) error {
	q := url.Values{"mount": {path}, "mode": {"updinfo"}, "song": {title}}
	for i := 0; i+1 < len(extra); i += 2 {
		q.Set(extra[i], extra[i+1])
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+s.addr+"/admin/metadata?"+q.Encode(), nil)
	if err != nil {
		return fmt.Errorf("the metadata update could not be made: %w", err)
	}
	req.SetBasicAuth("source", password)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("the metadata update failed: %w", err)
	}
	body, err := io.ReadAll(resp.Body)
	if cerr := resp.Body.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("the metadata update's answer could not be read: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the metadata update got status %d: %s", resp.StatusCode, body)
	}
	return nil
}

// icyTitleOnJoin returns the title in the first metadata block of a
// listener joining path, joining again until it is want or 15 seconds
// have passed: a listener joins burst_size bytes back, which at the test
// streams' bitrate is about 4 seconds of audio sent before the newest.
func icyTitleOnJoin(t *testing.T, s *server, path, want string) string {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		got := icyTitle(t, s, path)
		if got == want || time.Now().After(deadline) {
			return got
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// icyTitle asks path for ICY metadata and returns the title in the
// first metadata block Skywave sends.
func icyTitle(t *testing.T, s *server, path string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+s.addr+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Icy-MetaData", "1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("listener request for %s failed: %v", path, err)
	}
	defer resp.Body.Close() //nolint:errcheck // Only the first block is read.
	metaint, err := strconv.Atoi(resp.Header.Get("icy-metaint"))
	if err != nil || metaint <= 0 {
		t.Fatalf("%s answered with icy-metaint %q", path, resp.Header.Get("icy-metaint"))
	}
	br := bufio.NewReader(resp.Body)
	if _, err := br.Discard(metaint); err != nil {
		t.Fatalf("could not read the first %d bytes of %s: %v", metaint, path, err)
	}
	n, err := br.ReadByte()
	if err != nil {
		t.Fatalf("could not read the first metadata block of %s: %v", path, err)
	}
	block := make([]byte, int(n)*16)
	if _, err := io.ReadFull(br, block); err != nil {
		t.Fatalf("could not read the first metadata block of %s: %v", path, err)
	}
	_, title, ok := strings.Cut(string(bytes.TrimRight(block, "\x00")), "StreamTitle='")
	if !ok {
		return ""
	}
	title, _, _ = strings.Cut(title, "';")
	return title
}

// ffprobeTitle returns the StreamTitle ffprobe reads from path.
func ffprobeTitle(t *testing.T, ffprobe string, s *server, path string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, ffprobe, "-v", "error", "-show_entries", "format_tags=StreamTitle", //nolint:gosec // ffprobe is found by need; the URL is the test server's.
		"-of", "default=nw=1:nk=1", "http://"+s.addr+path).Output()
	if err != nil {
		t.Fatalf("ffprobe could not read %s: %v", path, err)
	}
	return strings.TrimRight(string(out), "\r\n")
}

// mpvTitle returns the icy-title mpv reads from path.
func mpvTitle(t *testing.T, mpv string, s *server, path string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	// mpv 0.41 ignores the first ICY block of a connection and reports
	// the title from the second, which at 128 kbit/s and the default
	// icy_metaint takes a few seconds of real-time playback, so mpv
	// plays for six.
	//
	// The status line shows mpv's metadata property each time it is
	// redrawn, so the title is read from what mpv received rather than
	// from the tag list it prints, which some versions print only at the
	// start of playback.
	out, _ := exec.CommandContext(ctx, mpv, "--no-config", "--no-video", "--ao=null", "--length=6", //nolint:gosec // mpv is found by optional; the URL is the test server's.
		"--term-status-msg="+mpvStatusPrefix+"${metadata/by-key/icy-title:}",
		"http://"+s.addr+path).CombinedOutput() // mpv's exit status varies with how playback stops; the output is what counts.
	title := ""
	for line := range strings.Lines(strings.ReplaceAll(string(out), "\r", "\n")) {
		line = strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(line, mpvStatusPrefix); ok && v != "" {
			title = v
		} else if v, ok := strings.CutPrefix(line, "icy-title: "); ok && title == "" {
			title = v
		}
	}
	if title == "" {
		t.Fatalf("mpv received no icy-title for %s:\n%s\nmpv's request headers:\n%s", path, out, mpvRequest(t, mpv))
	}
	return title
}

// mpvRequest returns the header lines of the request mpv sends for a
// stream, captured by a server that only records it, so that a failure
// shows whether mpv asked for ICY metadata.
func mpvRequest(t *testing.T, mpv string) string {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		return "could not listen: " + err.Error()
	}
	defer func() { _ = ln.Close() }() // Only the captured request matters.
	got := make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			got <- "no request: " + err.Error()
			return
		}
		defer func() { _ = c.Close() }() // mpv is told the stream ended.
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		var head strings.Builder
		br := bufio.NewReader(c)
		for {
			line, err := br.ReadString('\n')
			head.WriteString(line)
			if err != nil || strings.TrimSpace(line) == "" {
				break
			}
		}
		got <- head.String()
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = exec.CommandContext(ctx, mpv, "--no-config", "--no-video", "--ao=null", "--length=1", //nolint:gosec // mpv is found by optional; the URL is the capture server's.
		"http://"+ln.Addr().String()+"/capture").Run() // mpv fails to play the empty reply; the request is what counts.
	select {
	case h := <-got:
		return h
	case <-time.After(time.Second):
		return "mpv sent no request."
	}
}

// mpvStatusPrefix starts the status line mpvTitle asks mpv for.
const mpvStatusPrefix = "skywave-title: "

// songTitle sets the song of the mount at base.
func songTitle(t *testing.T, base, song string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, base+"/metadata", strings.NewReader(url.Values{"song": {song}}.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth("source", password)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() //nolint:errcheck // Only the status counts.
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("setting the song answered %s", resp.Status)
	}
}

// TestICYTitles sets titles that need care through /admin/metadata and
// checks what real players read from the stream's ICY metadata.
func TestICYTitles(t *testing.T) {
	ffmpeg := need(t, "ffmpeg")
	ffprobe := need(t, "ffprobe")
	mpv := optional(t, "mpv")
	s := startServer(t)
	startSource(t, ffmpeg, ffmpegArgs(s, "/titles")...)
	// Waits until audio arrives: ffmpeg can lag half a second at startup
	// on a busy machine, so a shorter wait can end before the first frame.
	record(t, s, "/titles", 2*time.Second)
	tests := []struct {
		set, want string
		extra     []string
	}{
		{"Guns N' Roses - Don't Cry", "Guns N' Roses - Don't Cry", nil},
		{"A; B - C;D", "A; B - C;D", nil},
		{`He said "hi"`, `He said "hi"`, nil},
		{"Björk – Jóga 日本", "Björk – Jóga 日本", nil},
		// Players end the title at the first "';", so Skywave sends that
		// apostrophe as U+2019.
		{"It';s here", "It\u2019;s here", nil},
		// StreamUrl and json follow StreamTitle in the same block.
		{"Example Artist - Don't Stop", "Example Artist - Don't Stop", []string{
			"url", "https://radio.example.com/art/titles/cover.jpg",
			"json", `{"artist": "Example Artist", "title": "Don't Stop", "album": "Example \"Album\"", "year": 1997}`,
		}},
	}
	prev := ""
	for _, tt := range tests {
		setTitle(t, s, "/titles", tt.set, tt.extra...)
		// A listener joining now starts burst_size bytes back, in audio
		// sent before the title changed, so its first block carries the
		// previous title; once that audio has left the burst, joining
		// listeners start with the new title.
		if got := icyTitle(t, s, "/titles"); got != prev {
			t.Errorf("right after the title %q was set, the first ICY metadata block carries %q, want the previous title %q", tt.set, got, prev)
		}
		if got := icyTitleOnJoin(t, s, "/titles", tt.want); got != tt.want {
			t.Errorf("the first ICY metadata block carries %q for the title %q, want %q", got, tt.set, tt.want)
		}
		prev = tt.want
		if got := ffprobeTitle(t, ffprobe, s, "/titles"); got != tt.want {
			t.Errorf("ffprobe reads %q for the title %q, want %q", got, tt.set, tt.want)
		}
		if mpv != "" {
			if got := mpvTitle(t, mpv, s, "/titles"); got != tt.want {
				t.Errorf("mpv reads %q for the title %q, want %q", got, tt.set, tt.want)
			}
		}
	}
}

// TestLiquidsoapMetadata plays a tagged MP3 file through Liquidsoap,
// which sends the track's metadata to /admin/metadata itself.
func TestLiquidsoapMetadata(t *testing.T) {
	liquidsoap := need(t, "liquidsoap")
	ffmpeg := need(t, "ffmpeg")
	ffprobe := need(t, "ffprobe")
	track := filepath.Join(tempDir(t), "track.mp3")
	gen := exec.CommandContext(context.Background(), ffmpeg, "-nostdin", "-loglevel", "error", //nolint:gosec // ffmpeg is found by need; the output is in the test's directory.
		"-f", "lavfi", "-i", "sine=frequency=440:duration=60", "-c:a", "libmp3lame", "-b:a", "128k",
		"-metadata", "title=Don't Stop", "-metadata", "artist=Skywave Test", track)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("could not make the test track: %v\n%s", err, out)
	}
	s := startServer(t)
	host, port, err := net.SplitHostPort(s.addr)
	if err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf("output.icecast(%%mp3, host=%q, port=%s, password=%q, mount=%q, mksafe(single(%q)))",
		host, port, password, "/lsmeta", track)
	startSource(t, liquidsoap, script)
	eventually.True(t, 30*time.Second, "Liquidsoap to update the title", func() bool {
		return strings.Contains(s.logs.String(), "The mount's metadata was updated. mount=/lsmeta")
	})
	// Record what this Liquidsoap version sends, without assuming it.
	for line := range strings.Lines(s.logs.String()) {
		if strings.Contains(line, "mount=/lsmeta") {
			t.Logf("server: %s", strings.TrimSpace(line))
		}
	}
	if got := ffprobeTitle(t, ffprobe, s, "/lsmeta"); !strings.Contains(got, "Don't Stop") {
		t.Errorf("ffprobe reads the title %q, want it to contain the track's title", got)
	}
}

// TestSongLog streams three songs, each a tone of its own, to a mount,
// and has a listener join in the middle of the first. The position in
// the listener's response head and the mount's song log must lead to
// each song's tone in the audio that ffmpeg decodes from the recording.
func TestSongLog(t *testing.T) {
	ffmpeg := need(t, "ffmpeg")
	const songSeconds = 3
	tones := []int{400, 700, 1100}
	for _, tt := range []struct {
		name, contentType, format string
		encode                    []string
		tagged                    bool // Whether the stream itself carries the titles.
	}{
		{"mp3", "audio/mpeg", "mp3", []string{"-c:a", "libmp3lame", "-b:a", "128k", "-write_xing", "0", "-id3v2_version", "0"}, false},
		{"aac", "audio/aac", "adts", []string{"-c:a", "aac", "-b:a", "96k"}, false},
		{"opus", "audio/ogg", "ogg", []string{"-c:a", "libopus", "-b:a", "96k", "-ar", "48000", "-page_duration", "100000"}, true},
		{"oggflac", "audio/ogg", "ogg", []string{"-c:a", "flac", "-page_duration", "100000"}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := startServerWith(t, "\n[[mount]]\npath = \"/live\"\nburst_size = 6000\nunpaced_allowance = \"1m\"\n")
			base := "http://" + s.addr + "/live"
			songs := make([][]byte, len(tones))
			for i, hz := range tones {
				args := append([]string{"-nostdin", "-v", "error", "-f", "lavfi", "-i", fmt.Sprintf("sine=frequency=%d:duration=%d", hz, songSeconds)}, tt.encode...)
				out, err := exec.CommandContext(t.Context(), ffmpeg, append(args, "-metadata", fmt.Sprintf("title=Tone %d", hz), "-f", tt.format, "-")...).Output() //nolint:gosec // ffmpeg is found by need; the arguments are the test's own.
				if err != nil {
					t.Fatalf("ffmpeg could not make a song: %v", err)
				}
				songs[i] = out
			}

			// net/http's client stops sending a body once the answer has
			// arrived, which Skywave sends at once.
			source, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", s.addr)
			if err != nil {
				t.Fatal(err)
			}
			defer source.Close() //nolint:errcheck // Closed below when the test gets that far.
			credentials := base64.StdEncoding.EncodeToString([]byte("source:" + password))
			if _, err := fmt.Fprintf(source, "PUT /live HTTP/1.0\r\nAuthorization: Basic %s\r\nContent-Type: %s\r\n\r\n", credentials, tt.contentType); err != nil {
				t.Fatal(err)
			}
			type recording struct {
				head http.Header
				data []byte
				err  error
			}
			recorded := make(chan recording, 1)
			var during []byte // The song log while the last song plays.
			for i, song := range songs {
				if !tt.tagged && i > 0 {
					songTitle(t, base, fmt.Sprintf("Tone %d", tones[i]))
				}
				// Frames that Skywave reads at once are one chunk, and a
				// burst starts at a chunk, so the song is sent in small
				// pieces, most of them once the source has been let in.
				for n, piece := range slices.Collect(slices.Chunk(song[:len(song)/2], 1000)) {
					if _, err := source.Write(piece); err != nil {
						t.Fatal(err)
					}
					if i == 0 && n == 5 {
						waitSource(t, s, "/live")
					}
					time.Sleep(2 * time.Millisecond)
				}
				if i == 0 {
					if !tt.tagged {
						songTitle(t, base, fmt.Sprintf("Tone %d", tones[0]))
					}
					time.Sleep(300 * time.Millisecond) // Until Skywave has read it all.
					resp, err := http.Get(base)        //nolint:gosec,noctx,bodyclose // The test's own server; the stream ends with the source's, and the goroutine below closes it.
					if err != nil {
						t.Fatal(err)
					}
					go func() {
						data, err := io.ReadAll(resp.Body)
						_ = resp.Body.Close() // Read to its end.
						recorded <- recording{resp.Header, data, err}
					}()
				}
				if _, err := source.Write(song[len(song)/2:]); err != nil {
					t.Fatal(err)
				}
				// So that the next title follows this song's audio.
				time.Sleep(300 * time.Millisecond)
			}
			_, during = httpGet(t, base+"/song-log")
			if err := source.Close(); err != nil {
				t.Fatal(err)
			}
			rec := <-recorded
			if rec.err != nil {
				t.Fatalf("the listener failed: %v", rec.err)
			}
			_, after := httpGet(t, base+"/song-log")

			type logged struct {
				Timeline string
				Songs    []struct {
					Song     string
					Position float64  `json:"position_seconds"`
					Duration *float64 `json:"duration_seconds"`
				}
			}
			var log, live logged
			if err := errors.Join(json.Unmarshal(after, &log), json.Unmarshal(during, &live)); err != nil {
				t.Fatal(err)
			}
			start, err := strconv.ParseFloat(rec.head.Get("Skywave-Position"), 64)
			if err != nil || start <= 0 || log.Timeline != rec.head.Get("Skywave-Timeline") {
				t.Fatalf("the response head has Skywave-Position %q and Skywave-Timeline %q; the log is %s", rec.head.Get("Skywave-Position"), rec.head.Get("Skywave-Timeline"), after)
			}
			if len(log.Songs) != len(tones) || len(live.Songs) != len(tones) || live.Songs[0].Duration != nil {
				t.Fatalf("the log is %s\nand was %s", after, during)
			}

			file := filepath.Join(tempDir(t), "recording")
			if err := os.WriteFile(file, rec.data, 0o600); err != nil {
				t.Fatal(err)
			}
			demuxer := tt.format
			if demuxer == "adts" {
				demuxer = "aac" // ffmpeg's name for reading it.
			}
			const rate = 48000
			pcm, err := exec.CommandContext(t.Context(), ffmpeg, "-nostdin", "-v", "quiet", "-f", demuxer, "-i", file, //nolint:gosec // ffmpeg is found by need; the file is the test's own.
				"-f", "s16le", "-ac", "1", "-ar", strconv.Itoa(rate), "-").Output()
			if err != nil {
				t.Fatalf("ffmpeg could not decode the recording: %v", err)
			}
			for i, hz := range tones {
				song := log.Songs[len(tones)-1-i]
				if song.Song != fmt.Sprintf("Tone %d", hz) || song.Duration == nil {
					t.Fatalf("the log is %s, want the song of %d Hz ended, as number %d", after, hz, i)
				}
				if i > 0 && (*song.Duration < songSeconds-0.15 || *song.Duration > songSeconds+0.15) {
					t.Errorf("the log says that the song of %d Hz lasted %.3f seconds, want about %d", hz, *song.Duration, songSeconds)
				}
				// The decoder's delay is left out at each end.
				const margin = 0.12
				from, to := max(song.Position-start, 0)+margin, song.Position-start+*song.Duration-margin
				a, b := int(from*rate)*2, min(int(to*rate)*2, len(pcm))
				if b-a < rate {
					t.Fatalf("the recording holds %d bytes of audio, want the song of %d Hz from %.3f to %.3f seconds", len(pcm), hz, from, to)
				}
				if got := toneOf(pcm[a:b], rate); got < float64(hz)-5 || got > float64(hz)+5 {
					t.Errorf("from %.3f to %.3f seconds, the recording holds a tone of %.0f Hz, want %d", from, to, got, hz)
				}
			}
		})
	}
}
