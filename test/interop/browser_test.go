// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build interop

package interop

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// browser is one that TestReplayBrowser drives.
type browser struct {
	name string
	// paths are the programs to look for.
	paths []string
	// args returns the arguments that open url without a window, with a
	// profile of its own in the directory profile, and let the page play
	// without a click.
	args func(t *testing.T, profile, url string) []string
}

var replayBrowsers = []browser{
	{"chrome", []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"},
		func(_ *testing.T, profile, url string) []string {
			return []string{"--headless=new", "--disable-gpu", "--no-first-run", "--mute-audio", "--autoplay-policy=no-user-gesture-required", "--user-data-dir=" + profile, url}
		}},
	// Firefox installed as a macOS application is not looked for: one
	// that has downloaded an update installs it when it is started, also
	// with another profile, which is not for a test to do. Firefox needs a
	// sound device, which may be a silent one of PulseAudio's: without
	// one, its Web Audio never starts.
	{"firefox", []string{"firefox"},
		func(t *testing.T, profile, url string) []string {
			prefs := `user_pref("media.autoplay.default", 0);
user_pref("media.autoplay.blocking_policy", 0);
user_pref("datareporting.policy.dataSubmissionEnabled", false);
user_pref("toolkit.telemetry.reportingpolicy.firstRun", false);
user_pref("browser.shell.checkDefaultBrowser", false);
user_pref("app.update.auto", false);
`
			if err := os.WriteFile(filepath.Join(profile, "user.js"), []byte(prefs), 0o600); err != nil {
				t.Fatal(err)
			}
			return []string{"--headless", "--no-remote", "--profile", profile, url}
		}},
}

// find returns the path of b, or skips or fails the test when it is not
// installed, as need does.
func (b browser) find(t *testing.T) string {
	t.Helper()
	for _, p := range b.paths {
		if path, err := exec.LookPath(p); err == nil {
			return path
		}
	}
	if slices.Contains(strings.Split(os.Getenv("SKYWAVE_INTEROP_REQUIRE"), ","), b.name) {
		t.Fatalf("%s is required by SKYWAVE_INTEROP_REQUIRE but is not installed", b.name)
	}
	t.Skipf("%s is not installed", b.name)
	return ""
}

// listenReport is what players/listen.js reports.
type listenReport struct {
	Browser string
	// Live is what was heard of the live stream, where Asked is the
	// address that the audio element plays, and Heard what was heard of
	// each song played again.
	Live  heardSong
	Heard []heardSong
	// Statuses is all that the page said.
	Statuses []string
	Error    string
}

// heardSong is what listenReport tells of a song.
type heardSong struct {
	// Asked is the song that was to play, Shown the title that the page
	// showed, and Status what it said.
	Asked, Shown, Status string
	// Tone is the frequency heard, or 0 for silence.
	Tone float64
}

// songNumber finds the number at the end of a song's name.
var songNumber = regexp.MustCompile(`\d+$`)

// TestReplayBrowser plays the live stream and earlier songs from a
// mount's public page in Chrome and Firefox, which play HLS through Media
// Source, in every format they receive. Each song has a tone of its own, so that the
// test hears whether the song that plays is the one asked for and the one
// the page shows, also once the replay goes on into audio that the rewind
// did not hold when it started. TestReplayWebKit does the same for Safari.
func TestReplayBrowser(t *testing.T) {
	ffmpeg := need(t, "ffmpeg")
	const songSeconds = 8
	// toneOfSong is the frequency of a song, in Hz. Whole numbers keep
	// the tone free of clicks where it changes.
	toneOfSong := func(n int) float64 { return float64(300 + 100*((n-1)%10)) }
	tone := fmt.Sprintf("aevalsrc=0.5*sin(2*PI*t*(300+100*mod(floor(t/%d)\\,10))):s=48000:d=%d", songSeconds, sourceToneSeconds)

	// Native FLAC and Ogg FLAC reach a browser as the same FLAC in MP4.
	codecs := slices.DeleteFunc(slices.Clone(hlsCodecs), func(c hlsCodec) bool { return c.path == "/hls.oggflac" })
	extra := "hls_rewind = \"10m\"\nhls_rewind_storage = \"memory\"\n"
	for _, c := range codecs {
		extra += fmt.Sprintf("\n[[mount]]\npath = %q\n", c.path)
	}
	s := startServerWith(t, extra)
	for _, c := range codecs {
		args := []string{"-nostdin", "-hide_banner", "-loglevel", "warning", "-re", "-f", "lavfi", "-i", tone}
		args = append(args, c.encode...)
		startSource(t, ffmpeg, append(args, "-f", c.format, "icecast://source:"+password+"@"+s.addr+c.path)...)
		waitSource(t, s, c.path)
		nameSongs(t, s, c.path, songSeconds*time.Second)
	}
	// By then each page lists four songs that have ended, and one more.
	time.Sleep(4*songSeconds*time.Second + 2*time.Second)

	// Two pages at a time: a machine that has more to do than it can
	// slows down the sources too, and their tones then come after the
	// titles.
	open := make(chan struct{}, 2)
	for _, b := range replayBrowsers {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()
			program := b.find(t)
			for _, c := range codecs {
				t.Run(strings.TrimPrefix(c.path, "/hls."), func(t *testing.T) {
					t.Parallel()
					open <- struct{}{}
					defer func() { <-open }()
					checkReplays(t, listen(t, s, b, program, c.path), toneOfSong)
				})
			}
		})
	}
}

// checkReplays checks the report of a page that was to play the live
// stream over HLS, showing the song that is heard, then replay two songs
// and go on into a third, where toneOfSong gives the frequency of each.
func checkReplays(t *testing.T, got listenReport, toneOfSong func(int) float64) {
	t.Helper()
	if got.Error != "" || len(got.Heard) != 3 {
		t.Fatalf("the page could not replay the songs: %s\n%+v", got.Error, got)
	}
	if n, err := strconv.Atoi(songNumber.FindString(got.Live.Shown)); err != nil || got.Live.Status != "Playing." || !strings.HasPrefix(got.Live.Asked, "blob:") {
		t.Errorf("the page did not play the live stream over HLS: %+v", got.Live)
	} else if want := toneOfSong(n); math.Abs(got.Live.Tone-want) > 5 {
		t.Errorf("the live stream has a tone of %.0f Hz while the page shows %q, want %.0f Hz", got.Live.Tone, got.Live.Shown, want)
	}
	for i, h := range got.Heard {
		n, err := strconv.Atoi(songNumber.FindString(h.Asked))
		if err != nil {
			t.Fatalf("the page replayed %q, which has no number", h.Asked)
		}
		if want := toneOfSong(n); math.Abs(h.Tone-want) > 5 {
			t.Errorf("the replay of %q has a tone of %.0f Hz, want %.0f Hz", h.Asked, h.Tone, want)
		}
		if songNumber.FindString(h.Shown) != strconv.Itoa(n) {
			t.Errorf("the page shows %q while %q plays", h.Shown, h.Asked)
		}
		if !strings.HasPrefix(h.Status, "Playing from ") {
			t.Errorf("the page says %q while %q plays", h.Status, h.Asked)
		}
		// The third song is not started, but reached.
		const start = "Playing from the start of "
		if i < 2 && !slices.ContainsFunc(got.Statuses, func(said string) bool {
			return strings.HasPrefix(said, start) && strings.HasSuffix(said, " "+strconv.Itoa(n)+".")
		}) {
			t.Errorf("the page never said %q for %q", start, h.Asked)
		}
	}
	if t.Failed() {
		t.Logf("the page's report: %+v", got)
	}
}

// nameSongs gives the mount at path a new title every length until the
// test ends: Artist - Song 1, then 2, and so on.
func nameSongs(t *testing.T, s *server, path string, length time.Duration) {
	t.Helper()
	name := func(n int) error { return updateTitle(s, path, fmt.Sprintf("Artist - Song %d", n)) }
	if err := name(1); err != nil {
		t.Fatal(err)
	}
	tick := time.NewTicker(length)
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		defer tick.Stop()
		for n := 2; ; n++ {
			select {
			case <-stop:
				return
			case <-tick.C:
			}
			if err := name(n); err != nil {
				t.Errorf("song %d of %s could not be set: %v", n, path, err)
				return
			}
		}
	}()
	t.Cleanup(func() {
		close(stop)
		<-stopped
	})
}

// listen opens the public page of the mount at path in the browser b,
// whose program is given, runs players/listen.js in it, and returns what
// that reports. The page comes through a proxy that adds the script from
// the page's own address, so that it works under the page's
// Content-Security-Policy.
func listen(t *testing.T, s *server, b browser, program, path string) listenReport {
	t.Helper()
	target, err := url.Parse("http://" + s.addr)
	if err != nil {
		t.Fatal(err)
	}
	reports := make(chan listenReport, 1)
	forward := httputil.NewSingleHostReverseProxy(target)
	forward.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, _ error) {
		w.WriteHeader(http.StatusBadGateway) // The browser left, or the server ended.
	}
	forward.ModifyResponse = func(res *http.Response) error {
		if !strings.HasPrefix(res.Header.Get("Content-Type"), "text/html") {
			return nil
		}
		page, err := io.ReadAll(res.Body)
		if err != nil {
			return err
		}
		_ = res.Body.Close() // It was read whole.
		page = bytes.Replace(page, []byte("</body>"), []byte(`<script src="/test/listen.js"></script></body>`), 1)
		res.Body = io.NopCloser(bytes.NewReader(page))
		res.ContentLength = int64(len(page))
		res.Header.Set("Content-Length", strconv.Itoa(len(page)))
		return nil
	}
	mux := http.NewServeMux()
	mux.Handle("/", forward)
	mux.HandleFunc("GET /test/listen.js", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, filepath.Join("players", "listen.js"))
	})
	mux.HandleFunc("POST /test/report", func(_ http.ResponseWriter, r *http.Request) {
		var got listenReport
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			got.Error = fmt.Sprintf("its report could not be read: %v", err)
		}
		select {
		case reports <- got:
		default:
		}
	})
	proxy := httptest.NewServer(mux)
	defer func() {
		proxy.CloseClientConnections() // Event streams have no end of their own.
		proxy.Close()
	}()

	// The browser's helpers may write to its profile for a moment after
	// it ends, which t.TempDir does not allow.
	profile, err := os.MkdirTemp("", "skywave-listen-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(profile) }()
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, program, b.args(t, profile, proxy.URL+path+"/listen")...) //nolint:gosec // program is a browser found by find.
	var out lockedBuffer
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatalf("could not start %s: %v", program, err)
	}
	defer func() {
		cancel()
		_ = cmd.Wait() // It was stopped.
	}()
	select {
	case got := <-reports:
		return got
	case <-time.After(2 * time.Minute):
		t.Fatalf("%s did not report within 2 minutes; its output:\n%s", b.name, out.String())
		return listenReport{}
	}
}
