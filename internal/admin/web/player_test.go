// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/admin/api"
	"github.com/xogium/skywave/internal/codec/mp3/mp3test"
)

// playerStart runs before the page's script, and gives the steps of a
// test what they need: q finds an element, sleep waits, until waits for a
// condition, and state says what the player shows and does.
const playerStart = `<script>
const q = (s) => document.querySelector(s);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const until = async (what, f) => {
  for (let i = 0; i < 200; i++) {
    if (f()) {
      return;
    }
    await sleep(50);
  }
  throw new Error("waited 10 s for " + what + "; the player is " + JSON.stringify(state()));
};
const state = () => ({
  status: q("[data-player-status]").textContent, error: q("[data-player-status]").classList.contains("error"),
  button: q("[data-play]").textContent, label: q("[data-label]").textContent, song: q("[data-song]").textContent,
  paused: q("[data-audio]").paused, time: q("[data-audio]").currentTime, muted: q("[data-audio]").muted,
  mutePressed: q("[data-mute]").getAttribute("aria-pressed"),
});
const replays = () => document.querySelectorAll("[data-replay]");
const heard = (label) => () => { const s = state(); return s.label === label && !s.paused && s.time > 0.2 && s.status.startsWith("Playing"); };
</script>`

// tooSlow is what the player says when the live stream arrives too slowly.
const tooSlow = "Your connection may be too slow for this stream. Still trying."

// playerState is what state reports.
type playerState struct {
	Status, Button, Label, Song, MutePressed string
	Error, Paused, Muted                     bool
	Time                                     float64
}

// browsers holds one element for each browser open, so that tests which
// run at once do not slow each other down.
var browsers = make(chan struct{}, 3)

// inBrowser opens page in Chrome from a server that answers routes too,
// runs the JavaScript steps once it has loaded, and decodes into out what
// they return.
func inBrowser(t *testing.T, page string, routes map[string]http.HandlerFunc, steps string, out any) {
	t.Helper()
	browser := chrome(t)
	browsers <- struct{}{}
	defer func() { <-browsers }()
	type report struct {
		Value json.RawMessage
		Error string
	}
	results := make(chan report, 1)
	end := `<script>window.addEventListener("load", async () => {
  let report;
  try { report = { Value: await (async () => { ` + steps + ` })() }; } catch (err) { report = { Error: String(err) }; }
  await fetch("/result", { method: "POST", body: JSON.stringify(report) });
});</script>`
	page = strings.Replace(page, "<head>", "<head>"+playerStart, 1)
	page = strings.Replace(page, "</body>", end+"</body>", 1)
	const path = "/live/" + ListenName
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h, ok := routes[r.URL.Path]; ok {
			h(w, r)
			return
		}
		switch r.URL.Path {
		case path:
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, page)
		case ScriptPath:
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
			_, _ = w.Write(script)
		case StylePath:
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
			_, _ = w.Write(style)
		case "/result":
			var got report
			if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
				t.Errorf("the page's report could not be read: %v", err)
			}
			results <- got
		default:
			http.NotFound(w, r)
		}
	}))
	defer func() {
		srv.CloseClientConnections() // Streams have no end of their own.
		srv.Close()
	}()
	// The browser's helpers may write to its profile for a moment after
	// it ends, which t.TempDir does not allow.
	profile, err := os.MkdirTemp("", "skywave-player-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(profile) }()
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, browser, "--headless=new", "--disable-gpu", "--no-first-run", "--mute-audio", "--blink-settings=preferredColorScheme=1", //nolint:gosec // The browser is found by chrome.
		"--autoplay-policy=no-user-gesture-required", "--user-data-dir="+profile, srv.URL+path)
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		_ = cmd.Wait()
	}()
	select {
	case got := <-results:
		if got.Error != "" {
			t.Fatalf("a step failed in the browser: %s", got.Error)
		}
		if err := json.Unmarshal(got.Value, out); err != nil {
			t.Fatalf("the page reported %s: %v", got.Value, err)
		}
	case <-time.After(60 * time.Second):
		t.Fatal("the browser did not report within a minute")
	}
}

// silence is n seconds of MP3, near enough.
func silence(n int) []byte { return bytes.Repeat(mp3test.Frame(0), n*1000/26) }

// paced answers with seconds of MP3 at real time after a burst, as a
// mount does, then ends the stream.
func paced(seconds int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		for i := range seconds {
			if _, err := w.Write(silence(1)); err != nil {
				return
			}
			_ = http.NewResponseController(w).Flush()
			if i < 4 {
				continue
			}
			select {
			case <-r.Context().Done():
				return
			case <-time.After(time.Second):
			}
		}
	}
}

// trickle answers with MP3 that arrives at less than half the rate it
// plays at, as over a connection too slow for the stream.
func trickle(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "audio/mpeg")
	for {
		if _, err := w.Write(silence(1)); err != nil {
			return
		}
		_ = http.NewResponseController(w).Flush()
		select {
		case <-r.Context().Done():
			return
		case <-time.After(2500 * time.Millisecond):
		}
	}
}

// headOnly answers as a mount without audio does: with a head alone.
func headOnly(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "audio/mpeg")
	w.WriteHeader(http.StatusOK)
	_ = http.NewResponseController(w).Flush()
	<-r.Context().Done()
}

// songEvents answers with the event of the song name, and stays open.
func songEvents(name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "retry: 100\ndata: {\"metadata\":%q}\n\n", name)
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	}
}

// playerPage returns the page of a mount on air with ten songs, and the
// routes of its rewind, which holds one segment of 6 seconds of each, its
// song log and its events. live answers for the stream.
func playerPage(t *testing.T, live http.HandlerFunc) (string, map[string]http.HandlerFunc) {
	t.Helper()
	songs := placeSongs(10, 1, 10, false)
	for i := range songs.Songs {
		songs.Songs[i].Key = fmt.Sprint(songs.Songs[i].Started.UnixMilli())
	}
	var playlist strings.Builder
	playlist.WriteString("#EXTM3U\n#EXT-X-TARGETDURATION:6\n#EXT-X-MEDIA-SEQUENCE:0\n")
	routes := map[string]http.HandlerFunc{"/live": live, "/live/metadata": songEvents("Artist 10 - Song 10")}
	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&playlist, "#EXT-X-PROGRAM-DATE-TIME:%s\n#EXTINF:6.000,Artist %d - Song %d\n/segment/%d.mp3\n",
			time.Date(2026, 12, 10, 9, i, 0, 0, time.UTC).Format(time.RFC3339), i, i, i)
		routes[fmt.Sprintf("/segment/%d.mp3", i)] = func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "audio/mpeg")
			_, _ = w.Write(silence(6))
		}
	}
	routes["/live/hls-rewind.m3u8"] = func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, playlist.String()) }
	routes["/live/song-log"] = func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"songs":[]}`) }
	return renderPage(t, "listen", view{Title: "Example Radio", Public: true, Script: true, Refresh: true, Replay: true, Data: listenPage{Format: "MP3", Songs: songs,
		Station: api.Station{Path: "/live", Name: "Example Radio", ContentType: "audio/mpeg", OnAir: true, Song: "Artist 10 - Song 10", Title: "Song 10", Artist: "Artist 10", Listeners: 3}}}), routes
}

// TestPlayer drives the player of a station's page in Chrome through what
// a listener does, each step while the one before may still be under way.
func TestPlayer(t *testing.T) {
	t.Parallel()
	const earlier = "Playing from earlier"
	for _, tt := range []struct {
		name  string
		live  http.HandlerFunc
		steps string
		want  func(playerState) bool
	}{
		{"play, then stop", paced(60),
			`q("[data-play]").click(); await until("the stream", heard("Now playing")); const on = state();
			if (on.button !== "Stop" || on.status !== "Playing.") { throw new Error("while playing: " + JSON.stringify(on)); }
			q("[data-play]").click(); await sleep(300); return state();`,
			func(s playerState) bool { return s.Status == "Stopped." && !s.Error && s.Button == "Play" && s.Paused }},
		{"stop while connecting", headOnly,
			`q("[data-play]").click(); await sleep(300); q("[data-play]").click(); await sleep(500); return state();`,
			func(s playerState) bool { return s.Status == "Stopped." && !s.Error && s.Button == "Play" }},
		{"a stream that cannot be played", func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no", http.StatusNotFound) },
			`q("[data-play]").click(); await until("the error", () => state().error); await sleep(300); return state();`,
			func(s playerState) bool {
				return strings.HasPrefix(s.Status, "The stream could not be played.") && s.Button == "Play"
			}},
		{"a stream without sound for 15 seconds", headOnly,
			`q("[data-play]").click(); await sleep(13000); const before = state().status; await sleep(3000);
			if (before.includes("slow")) { throw new Error("too early: " + before); } return state();`,
			func(s playerState) bool { return s.Status == tooSlow && !s.Error && s.Button == "Stop" }},
		{"a connection too slow for the stream", trickle,
			`const seen = []; new MutationObserver(() => seen.push(state().status)).observe(q("[data-player-status]"), { childList: true });
			q("[data-play]").click(); for (let i = 0; i < 800 && !state().status.includes("slow"); i++) { await sleep(50); }
			const count = seen.length; await sleep(6000);
			if (seen.length !== count || !seen.includes("Playing.")) { throw new Error("the status line said " + JSON.stringify(seen)); } return state();`,
			func(s playerState) bool { return s.Status == tooSlow && !s.Error && s.Button == "Stop" }},
		{"stop on a connection too slow", headOnly,
			`q("[data-play]").click(); await sleep(16000); q("[data-play]").click(); await sleep(300); return state();`,
			func(s playerState) bool { return s.Status == "Stopped." && s.Button == "Play" }},
		{"a replay", headOnly,
			`replays()[4].click(); await until("the replay", heard("Playing from earlier")); return state();`,
			func(s playerState) bool {
				return s.Button == "Stop" && !s.Error && !s.Muted && s.Song == "Artist 5 - Song 5"
			}},
		{"a replay while connecting", headOnly,
			`q("[data-play]").click(); await sleep(300); replays()[4].click(); await until("the replay", heard("Playing from earlier")); await sleep(300); return state();`,
			func(s playerState) bool { return s.Button == "Stop" && !s.Error && s.Label == earlier }},
		{"back to live", paced(60),
			`replays()[4].click(); await until("the replay", heard("Playing from earlier")); q("[data-back]").click();
			await until("the stream", heard("Now playing")); return state();`,
			func(s playerState) bool {
				return s.Button == "Stop" && s.Status == "Playing." && s.Song == "Artist 10 - Song 10"
			}},
		{"mute outlasts a replay's start and end", paced(60),
			`q("[data-mute]").click(); replays()[4].click(); await until("the replay", heard("Playing from earlier")); const during = state();
			if (!during.muted || during.mutePressed !== "true") { throw new Error("during the replay: " + JSON.stringify(during)); }
			q("[data-back]").click(); await until("the stream", heard("Now playing")); return state();`,
			func(s playerState) bool { return s.Muted && s.MutePressed == "true" }},
		{"a cut stream is joined again", paced(1),
			`q("[data-play]").click(); await until("the cut", () => state().status.includes("cut")); await until("the end", () => state().error); return state();`,
			func(s playerState) bool {
				return s.Status == "The stream stopped. Press Play to try again." && s.Button == "Play"
			}},
		{"a replay after a cut stream", paced(1),
			`q("[data-play]").click(); await until("the cut", () => state().status.includes("cut"));
			replays()[4].click(); await until("the replay", heard("Playing from earlier")); await sleep(3500); return state();`,
			func(s playerState) bool { return s.Label == earlier && s.Button == "Stop" && !s.Paused }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			page, routes := playerPage(t, tt.live)
			var got playerState
			inBrowser(t, page, routes, tt.steps, &got)
			if !tt.want(got) {
				t.Errorf("the player ended up as %+v", got)
			}
		})
	}
}

// livePlaylist answers with the HLS playlist of a mount that has cut a
// segment of 2 seconds every 2 seconds since 10 seconds before it was
// first asked, each named after the song that songOf gives for its number.
func livePlaylist(songOf func(n int) string) http.HandlerFunc {
	var began atomic.Int64
	return func(w http.ResponseWriter, _ *http.Request) {
		began.CompareAndSwap(0, time.Now().UnixMilli())
		start := time.UnixMilli(began.Load()).Add(-10 * time.Second)
		cut := int(time.Since(start) / (2 * time.Second))
		first := max(0, cut-10)
		_, _ = fmt.Fprintf(w, "#EXTM3U\n#EXT-X-TARGETDURATION:2\n#EXT-X-MEDIA-SEQUENCE:%d\n", first)
		for n := first; n < cut; n++ {
			_, _ = fmt.Fprintf(w, "#EXT-X-PROGRAM-DATE-TIME:%s\n#EXTINF:2.000,%s\n/hls/%d.mp3\n",
				start.Add(time.Duration(n)*2*time.Second).UTC().Format("2006-01-02T15:04:05.000Z"), songOf(n), n)
		}
	}
}

// TestPlayerHLS checks that Play plays the mount's HLS, showing the song
// that is heard, and the classic stream when HLS does not start.
func TestPlayerHLS(t *testing.T) {
	t.Parallel()
	one := func(int) string { return "Artist 10 - Song 10" }
	segment := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		_, _ = w.Write(silence(2))
	}
	type result struct {
		playerState
		// Took is how many seconds went by until the stream played, and
		// Direct whether the audio element plays the classic stream itself.
		Took   float64
		Direct bool
	}
	const press = `const from = performance.now(); q("[data-play]").click(); await until("the stream", says("Playing.")); const took = (performance.now() - from) / 1000; `
	for _, tt := range []struct {
		name string
		// playlist and segment answer for the mount's HLS, and iPhone is
		// whether the page decodes the audio.
		playlist, segment http.HandlerFunc
		iPhone            bool
		steps             string
		// classic is how many times the classic stream is asked for.
		classic int64
		want    func(result) bool
	}{
		{"HLS plays on", livePlaylist(one), segment, false,
			press + `await until("the sound", heard("Now playing")); const at = state().time; await sleep(9000); if (state().time < at + 8) { throw new Error("it stood still: " + JSON.stringify(state())); }`, 0,
			func(r result) bool {
				return r.Status == "Playing." && r.Button == "Stop" && r.Song == "Song 10" && r.Label == "Now playing" && !r.Direct
			}},
		{"HLS on an iPhone", livePlaylist(one), segment, true,
			press + `await sleep(7000);`, 0,
			func(r result) bool {
				return r.Status == "Playing." && r.Button == "Stop" && !r.Direct && len(r.Song) > 0
			}},
		{"the song that is heard", livePlaylist(func(n int) string {
			if n < 5 {
				return "Artist 9 - Song 9"
			}
			return "Artist 10 - Song 10"
		}), segment, false,
			press + `await until("the song before", () => state().song === "Artist 9 - Song 9"); const at = state().time;
			await until("the song on air", () => state().song === "Song 10"); if (state().time < at + 2) { throw new Error("shown too early: " + JSON.stringify(state())); }
			if (q("[data-announce]").textContent !== "Song 10, Artist 10") { throw new Error("announced " + q("[data-announce]").textContent); }`, 0,
			func(r result) bool { return r.Status == "Playing." }},
		{"stop, then play again", livePlaylist(one), segment, false,
			press + `q("[data-play]").click(); await sleep(300); if (state().status !== "Stopped." || !state().paused) { throw new Error("after Stop: " + JSON.stringify(state())); }
			q("[data-play]").click(); await until("the stream again", says("Playing."))`, 0,
			func(r result) bool { return r.Button == "Stop" && !r.Direct }},
		{"no HLS", http.NotFound, segment, false, press, 1,
			func(r result) bool { return r.Direct && r.Button == "Stop" && r.Took < 3 }},
		{"no HLS on an iPhone", http.NotFound, segment, true, press, 1,
			func(r result) bool { return !r.Direct && r.Button == "Stop" && r.Took < 3 }},
		{"segments the browser cannot play", livePlaylist(one), func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "no audio") }, false,
			press + `q("[data-play]").click(); await sleep(300); q("[data-play]").click(); await until("the stream again", says("Playing."))`, 2,
			func(r result) bool { return r.Direct && r.Took < 11 }},
		{"a playlist that does not come", func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }, segment, false,
			`q("[data-play]").click(); await sleep(7000); if (state().status !== "Connecting.") { throw new Error("too early: " + JSON.stringify(state())); }
			await until("the stream", says("Playing.")); const took = 0`, 1,
			func(r result) bool { return r.Direct && r.Button == "Stop" }},
		{"a replay, then back to live", livePlaylist(one), segment, false,
			`replays()[4].click(); await until("the replay", heard("Playing from earlier")); q("[data-back]").click(); await until("the stream", heard("Now playing")); const took = 0`, 0,
			func(r result) bool { return r.Status == "Playing." && r.Song == "Song 10" && !r.Direct }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var asked atomic.Int64
			live := paced(60)
			page, routes := playerPage(t, func(w http.ResponseWriter, r *http.Request) {
				asked.Add(1)
				live(w, r)
			})
			page = strings.Replace(page, `data-hls=""`, `data-hls="audio/mpeg"`, 1)
			routes["/live/hls.m3u8"] = tt.playlist
			routes["/live/metadata"] = func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, `data: {"metadata":"Artist 10 - Song 10","metadata_ext":{"title":"Song 10","artist":"Artist 10"}}`+"\n\n")
				_ = http.NewResponseController(w).Flush()
				<-r.Context().Done()
			}
			routes["/live/song-log"] = func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, `{"songs":[{"song":"Artist 10 - Song 10","timestamp":1,"metadata_ext":{"title":"Song 10","artist":"Artist 10"}}]}`)
			}
			for n := range 60 {
				routes[fmt.Sprintf("/hls/%d.mp3", n)] = tt.segment
			}
			if tt.iPhone {
				page = onIPhone(page)
			}
			var got result
			inBrowser(t, page, routes, `const says = (text) => () => state().status === text; `+tt.steps+
				`; return Object.assign(state(), { took, direct: (q("[data-audio]").getAttribute("src") || "").startsWith("/live?") });`, &got)
			if n := asked.Load(); !tt.want(got) || n != tt.classic {
				t.Errorf("the player ended up as %+v, and asked for the classic stream %d times, want %d", got, n, tt.classic)
			}
		})
	}
}

// TestLongReplay plays a replay for longer than the browser is to keep its
// audio, 8 times as fast: it goes on, and what was played long ago is
// dropped.
func TestLongReplay(t *testing.T) {
	t.Parallel()
	page, routes := playerPage(t, headOnly)
	routes["/live/hls-rewind.m3u8"] = func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-TARGETDURATION:6\n#EXT-X-MEDIA-SEQUENCE:0\n")
		start := time.Date(2026, 12, 10, 9, 1, 0, 0, time.UTC)
		for i := range 20 {
			_, _ = fmt.Fprintf(w, "#EXT-X-PROGRAM-DATE-TIME:%s\n#EXTINF:6.000,Artist 1 - Song 1\n/segment/1.mp3\n",
				start.Add(time.Duration(i)*6*time.Second).Format(time.RFC3339))
		}
	}
	var got struct {
		playerState
		// Ranges is how many stretches of audio the browser keeps, and
		// From where the first starts.
		Ranges int
		From   float64
	}
	inBrowser(t, page, routes, `const audio = q("[data-audio]"); replays()[8].click(); await until("the replay", heard("Playing from earlier")); audio.playbackRate = 8;
		for (const at of [25, 50, 75]) { await until(at + " s of it", () => audio.currentTime > at); }
		return Object.assign(state(), { ranges: audio.buffered.length, from: audio.buffered.start(0) });`, &got)
	if got.Paused || got.Error || got.Button != "Stop" || got.Song != "Artist 1 - Song 1" {
		t.Errorf("the replay did not go on: %+v", got)
	}
	if got.Ranges != 1 || got.From < 25 {
		t.Errorf("after %.0f s, the browser keeps %d stretches of audio, from %.0f s on", got.Time, got.Ranges, got.From)
	}
}

// TestPlayerEventsAfterAnError checks that the page goes on following the
// songs after the server answered it with an error, which makes the
// browser itself give up.
func TestPlayerEventsAfterAnError(t *testing.T) {
	t.Parallel()
	page, routes := playerPage(t, headOnly)
	var asked atomic.Int64
	routes["/live/metadata"] = func(w http.ResponseWriter, r *http.Request) {
		switch asked.Add(1) {
		case 1:
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "retry: 100\ndata: {\"metadata\":\"Before\"}\n\n")
		case 2:
			http.Error(w, "bad gateway", http.StatusBadGateway)
		default:
			songEvents("After")(w, r)
		}
	}
	var got playerState
	inBrowser(t, page, routes, `await until("the song after the error", () => state().song === "After"); return state();`, &got)
	if got.Song != "After" {
		t.Errorf("the page shows the song %q", got.Song)
	}
}

// TestKeyFormKeepsFocus checks that the button of a form for a passkey
// keeps the focus when the server refuses, and works again after.
func TestKeyFormKeepsFocus(t *testing.T) {
	t.Parallel()
	page := renderPage(t, "signin", view{Title: "Sign in", Script: true, Data: signInForm{Next: IndexPath, Passkeys: true}})
	var asked atomic.Int64
	routes := map[string]http.HandlerFunc{PasskeyBeginPath: func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		time.Sleep(200 * time.Millisecond) // Long enough to press the button twice.
		failJSON(w, http.StatusTooManyRequests, "Too many wrong passwords.")
	}}
	var got struct {
		Status        string
		During, After bool
	}
	inBrowser(t, page, routes, `const b = q("[data-passkey] button"), status = q("[data-passkey] [data-key-status]");
		b.focus(); b.click(); b.click(); await sleep(50); const during = document.activeElement === b;
		for (let i = 0; i < 100 && !status.textContent; i++) { await sleep(50); }
		const first = { Status: status.textContent, During: during, After: document.activeElement === b };
		b.click(); await sleep(500); return first;`, &got)
	if got.Status != "Too many wrong passwords." || !got.During || !got.After {
		t.Errorf("after a refusal: %+v; want the message and the focus on the button throughout", got)
	}
	if n := asked.Load(); n != 2 {
		t.Errorf("three presses, one of them while busy, asked the server %d times, want 2", n)
	}
}

// TestQuietButtonContrast checks that the quiet button in the body of a
// page can be read in the light scheme.
func TestQuietButtonContrast(t *testing.T) {
	t.Parallel()
	page := renderPage(t, "code", view{Title: "Second step", Script: true, Data: codeForm{TOTP: true}})
	var ratio float64
	inBrowser(t, page, nil, `if (matchMedia("(prefers-color-scheme: dark)").matches) { throw new Error("the scheme is dark"); }
		`+contrast+`
		return ratio(getComputedStyle(q("main button.quiet")).color, getComputedStyle(document.body).backgroundColor);`, &ratio)
	if ratio < 7 {
		t.Errorf("the contrast of the button's text is %.1f to 1, want at least 7", ratio)
	}
}

// TestMuteLooksPressed checks that the Mute button looks different while
// it is pressed, and can be read either way.
func TestMuteLooksPressed(t *testing.T) {
	t.Parallel()
	page, routes := playerPage(t, headOnly)
	var got struct {
		Off, On   string
		OffRatios []float64
	}
	inBrowser(t, page, routes, `const m = q("[data-mute]"), look = () => getComputedStyle(m).backgroundColor;
		`+contrast+`
		const off = look(), offRatios = [ratio(getComputedStyle(m).color, getComputedStyle(document.body).backgroundColor)]; m.click(); return { Off: off, On: look(), OffRatios: offRatios };`, &got)
	if got.Off == got.On || got.OffRatios[0] < 4.5 {
		t.Errorf("the Mute button looks like %+v; want two backgrounds, and a contrast of at least 4.5", got)
	}
}

// contrast defines ratio, which returns the contrast of two colors as
// WCAG computes it.
const contrast = `const light = (c) => { const [r, g, b] = c.match(/[\d.]+/g).map((v) => { v /= 255; return v <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4; }); return 0.2126 * r + 0.7152 * g + 0.0722 * b; };
	const ratio = (one, other) => { const a = light(one), b = light(other); return (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05); };`

// TestShowAllSongsFails checks that the link to all songs stays, with a
// text that says why, when the server does not give them, and that the
// player's page is not left.
func TestShowAllSongsFails(t *testing.T) {
	t.Parallel()
	page := renderPage(t, "listen", view{Title: "Example Radio", Public: true, Script: true, Data: listenPage{Format: "MP3", Songs: placeSongs(20, 11, 20, false),
		Station: api.Station{Path: "/live", Name: "Example Radio", ContentType: "audio/mpeg", OnAir: true}}})
	var got []struct {
		Focus, Address bool
		Notes          []string
	}
	inBrowser(t, page, nil, `const out = [], real = window.fetch, link = q("[data-more]");
		for (const answer of [() => Promise.resolve(new Response("busy", { status: 503 })), () => Promise.reject(new TypeError("no network"))]) {
			window.fetch = answer;
			link.focus(); link.click();
			await sleep(200);
			out.push({ Focus: document.activeElement === link && link.isConnected, Address: !location.search, Notes: Array.from(link.parentElement.querySelectorAll("[role=status]"), (n) => n.textContent) });
		}
		window.fetch = real; return out;`, &got)
	for i, g := range got {
		if !g.Focus || !g.Address || len(g.Notes) != 1 || g.Notes[0] != "The songs could not be loaded. Try again in a moment." {
			t.Errorf("after failure %d: %+v; want the link with the focus, the address as it was, and one note", i+1, g)
		}
	}
}

// TestShowAllSongsFocus checks that the link to all songs moves the
// focus to the first song added, also in a browser that does not focus a
// link that is clicked, but leaves it where the visitor has moved it
// while the songs loaded.
func TestShowAllSongsFocus(t *testing.T) {
	t.Parallel()
	listen := func(songs *songList) string {
		return renderPage(t, "listen", view{Title: "Example Radio", Public: true, Script: true, Data: listenPage{Format: "MP3", Songs: songs,
			Station: api.Station{Path: "/live", Name: "Example Radio", ContentType: "audio/mpeg", OnAir: true}}})
	}
	quoted, err := json.Marshal(listen(placeSongs(11, 1, 11, false)))
	if err != nil {
		t.Fatal(err)
	}
	for _, moves := range []bool{false, true} {
		t.Run(fmt.Sprintf("moves %v", moves), func(t *testing.T) {
			t.Parallel()
			var got struct {
				Songs         int
				Focus         string
				Stayed, Links bool
			}
			inBrowser(t, listen(placeSongs(11, 2, 11, false)), nil, `const next = `+strings.ReplaceAll(string(quoted), "</script", `<\/script`)+`, real = window.fetch;
				let answer;
				window.fetch = () => new Promise((resolve) => { answer = () => resolve(new Response(next, { headers: { "Content-Type": "text/html" } })); });
				const link = q("[data-more]"), other = q("header a, nav a, a");
				link.click();
				if (`+fmt.Sprint(moves)+`) { other.focus(); }
				answer();
				for (let i = 0; i < 100 && document.querySelectorAll("[data-songs] li").length < 11; i++) { await sleep(20); }
				await sleep(100);
				window.fetch = real;
				return { Songs: document.querySelectorAll("[data-songs] li").length, Focus: document.activeElement.textContent, Stayed: document.activeElement === other, Links: q("[data-more]") !== null };`, &got)
			if got.Songs != 11 || got.Links || got.Stayed != moves || !moves && !strings.Contains(got.Focus, "Song 1\n") {
				t.Errorf("after the songs loaded: %+v", got)
			}
		})
	}
}

// TestSongsTheLogDropped checks that a song which the page keeps, but
// which the server's song log no longer has, stops offering a replay once
// its replay found that the rewind has dropped it, and that the others,
// which the rewind may still hold, do not.
func TestSongsTheLogDropped(t *testing.T) {
	t.Parallel()
	listen := func(songs *songList) string {
		return renderPage(t, "listen", view{Title: "Example Radio", Public: true, Script: true, Data: listenPage{Format: "MP3", Songs: songs,
			Station: api.Station{Path: "/live", Name: "Example Radio", ContentType: "audio/mpeg", OnAir: true}}})
	}
	after := placeSongs(11, 11, 1, false)
	quoted, err := json.Marshal(listen(after))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Before, After, Gone, Songs int
		Focus                      string
	}
	_, routes := playerPage(t, headOnly)
	routes["/live/hls-rewind.m3u8"] = func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-TARGETDURATION:6\n#EXT-X-MEDIA-SEQUENCE:0\n#EXT-X-PROGRAM-DATE-TIME:2026-12-10T09:11:00Z\n#EXTINF:6.000,Artist 11 - Song 11\n/segment/1.mp3\n")
	}
	inBrowser(t, listen(placeSongs(10, 1, 10, false)), routes, `const real = window.fetch, before = replays().length, next = `+strings.ReplaceAll(string(quoted), "</script", `<\/script`)+`;
		window.fetch = (address, options) => new URL(address, location.href).pathname === location.pathname ?
			Promise.resolve(new Response(next, { headers: { "Content-Type": "text/html" } })) : real(address, options);
		replays()[3].focus();
		replays()[3].click();
		for (let i = 0; i < 100 && replays().length === before; i++) { await sleep(50); }
		await sleep(200);
		window.fetch = real;
		return { Before: before, After: replays().length, Gone: document.querySelectorAll("[data-replay-gone]").length, Songs: document.querySelectorAll("[data-songs] li").length, Focus: document.activeElement.textContent };`, &got)
	if got.Before != 9 || got.After != 8 || got.Gone != 1 || got.Songs != 11 || got.Focus != "Audio no longer available" {
		t.Errorf("after the log dropped the songs: %+v; want 11 songs, one of which says that its audio is gone, with the focus", got)
	}
}

// onIPhone makes page take its browser for that of an iPhone, and gives
// its steps levels, the volume of each Web Audio context it opened, in
// percent: what comes out of its first gain node for a steady 1, which is
// added to the audio.
func onIPhone(page string) string {
	return strings.Replace(page, "<head>", `<head><script>
Object.defineProperty(navigator, "userAgent", { get: () => "Mozilla/5.0 (iPhone; CPU iPhone OS 18_7 like Mac OS X)" });
const meters = new Map();
const createGain = AudioContext.prototype.createGain;
AudioContext.prototype.createGain = function () {
  const node = createGain.call(this);
  if (!meters.has(this)) {
    const steady = this.createConstantSource();
    const meter = this.createAnalyser();
    steady.connect(node).connect(meter);
    steady.start();
    meters.set(this, meter);
  }
  return node;
};
const levels = () => Array.from(meters.values(), (meter) => {
  const samples = new Float32Array(meter.fftSize);
  meter.getFloatTimeDomainData(samples);
  return Math.round(samples[samples.length - 1] * 100);
});
const level = (want) => until("the volume " + want, () => levels()[0] === want);
const slide = (to) => { const v = q("[data-volume]"); v.value = to; v.dispatchEvent(new Event("input", { bubbles: true })); };
</script>`, 1)
}

// TestPlayerOnIPhone checks the player where the browser leaves the
// volume of an audio element alone, so that the page decodes the audio:
// Chrome stands in for that browser, and does the decoding.
func TestPlayerOnIPhone(t *testing.T) {
	t.Parallel()
	type result struct {
		playerState
		Levels []int
		Native bool
	}
	const report = `; return Object.assign(state(), { levels: levels(), native: q("[data-audio]").hasAttribute("src") });`
	const says = `const says = (text) => () => state().status === text; `
	var asked atomic.Int64
	for _, tt := range []struct {
		name  string
		live  http.HandlerFunc
		steps string
		want  func(result) bool
	}{
		{"the volume before and while playing", paced(60),
			`slide(40); q("[data-play]").click(); await until("the stream", says("Playing.")); await level(40); slide(20); await level(20)`,
			func(r result) bool { return slices.Equal(r.Levels, []int{20}) && !r.Native && r.Button == "Stop" }},
		{"mute", paced(60),
			`slide(40); q("[data-play]").click(); await until("the stream", says("Playing.")); await level(40); q("[data-mute]").click(); await level(0);
			q("[data-mute]").click(); await level(40)`,
			func(r result) bool { return slices.Equal(r.Levels, []int{40}) }},
		{"stop and play again", paced(60),
			`q("[data-play]").click(); await until("the stream", says("Playing.")); q("[data-play]").click(); await until("the stop", says("Stopped."));
			await sleep(500); q("[data-play]").click(); await until("the stream again", says("Playing."))`,
			func(r result) bool { return r.Button == "Stop" && !r.Native && len(r.Levels) == 1 }},
		{"stop while connecting", headOnly,
			`q("[data-play]").click(); await sleep(300); q("[data-play]").click(); await sleep(500)`,
			func(r result) bool { return r.Status == "Stopped." && r.Button == "Play" }},
		{"no stream", func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no", http.StatusNotFound) },
			`q("[data-play]").click(); await until("the error", () => state().error)`,
			func(r result) bool {
				return strings.HasPrefix(r.Status, "The stream could not be played.") && r.Button == "Play"
			}},
		{"a cut stream is joined again", paced(1),
			`q("[data-play]").click(); await until("the cut", () => state().status.includes("cut")); await until("the end", () => state().error)`,
			func(r result) bool {
				return r.Status == "The stream stopped. Press Play to try again." && r.Button == "Play" && !r.Native
			}},
		{"a stream of another type is left to the browser", func(w http.ResponseWriter, r *http.Request) {
			if asked.Add(1) == 1 {
				w.Header().Set("Content-Type", "audio/ogg")
				return
			}
			paced(60)(w, r)
		}, `q("[data-play]").click(); await until("the stream", says("Playing."))`,
			func(r result) bool { return r.Native && !r.Paused && r.Button == "Stop" }},
		{"a replay", headOnly,
			`slide(30); replays()[4].click(); await until("the replay", () => state().status.startsWith("Playing from the start of")); const first = state().song;
			for (let i = 0; i < 200 && state().song === first; i++) { await sleep(50); } if (first !== "Artist 5 - Song 5") { throw new Error("it began with " + first); }`,
			func(r result) bool {
				return r.Song == "Artist 6 - Song 6" && slices.Equal(r.Levels, []int{30}) && !r.Native && r.Label == "Playing from earlier"
			}},
		{"back to live from a replay", paced(60),
			`replays()[4].click(); await until("the replay", () => state().status.startsWith("Playing from the start of")); q("[data-back]").click(); await until("the stream", says("Playing."))`,
			func(r result) bool {
				return r.Song == "Artist 10 - Song 10" && r.Label == "Now playing" && len(r.Levels) == 1 && !r.Native
			}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			page, routes := playerPage(t, tt.live)
			var got result
			inBrowser(t, onIPhone(page), routes, says+tt.steps+report, &got)
			if !tt.want(got) {
				t.Errorf("the player ended up %+v", got)
			}
		})
	}
}

// TestSplitter checks that the page's script finds the same frames in a
// stream however it is cut into pieces, past a tag and stray bytes.
func TestSplitter(t *testing.T) {
	t.Parallel()
	type result struct {
		Name   string
		Frames int
		Same   bool
	}
	page, routes := playerPage(t, headOnly)
	routes["/audio.mp3"] = func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(silence(1)) }
	var got []result
	inBrowser(t, page, routes, `
		const mp3 = new Uint8Array(await (await fetch("/audio.mp3")).arrayBuffer());
		// Four ADTS frames: AAC LC, 44.1 kHz, stereo, 100 to 103 bytes.
		const aac = [100, 101, 102, 103].flatMap((n) => [0xff, 0xf1, 0x50, 0x80, n >> 3, ((n & 7) << 5) | 0x1f, 0xfc, ...new Array(n - 7).fill(n)]);
		const tag = [0x49, 0x44, 0x33, 4, 0, 0, 0, 0, 0, 40, ...new Array(40).fill(0xff)];
		const out = [];
		for (const [type, audio] of [["audio/mpeg", mp3], ["audio/aac", aac]]) {
			const data = new Uint8Array([...tag, 1, 2, 3, ...audio]);
			const split = (size) => {
				const next = mp4.splitter(type);
				const frames = [];
				for (let at = 0; at < data.length; at += size) { frames.push(...next(data.subarray(at, at + size))); }
				return frames.map((f) => [f.rate, f.channels, f.samples, Array.from(f.data).join()].join(" "));
			};
			const whole = split(data.length);
			for (const size of [1, 7, 95, 1000]) {
				out.push({ name: type + " in pieces of " + size, frames: whole.length, same: JSON.stringify(split(size)) === JSON.stringify(whole) });
			}
		}
		return out;`, &got)
	if len(got) != 8 {
		t.Fatalf("the page checked %d cases instead of 8: %+v", len(got), got)
	}
	for i, r := range got {
		want := len(silence(1)) / len(mp3test.Frame(0))
		if i >= 4 {
			want = 4
		}
		if !r.Same || r.Frames != want {
			t.Errorf("%s: %d frames instead of %d, the same as in one piece: %v", r.Name, r.Frames, want, r.Same)
		}
	}
}

// TestPlayerLoadsOwnArtFromItsPage checks that the player loads cover art
// stored here, which the metadata events name by server.public_url, from
// the address of its page, and any other from where it is.
func TestPlayerLoadsOwnArtFromItsPage(t *testing.T) {
	t.Parallel()
	const base = "https://radio.example.com"
	for name, art := range map[string][2]string{
		"stored here":    {base + "/art/live/1.jpg", "/art/live/1.jpg"},
		"elsewhere":      {"https://radio.example.com.example.net/art/live/1.jpg", "https://radio.example.com.example.net/art/live/1.jpg"},
		"on the address": {base + "/other.jpg", base + "/other.jpg"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			page := renderPage(t, "listen", view{Title: "Example Radio", Public: true, Script: true, Data: listenPage{Format: "MP3", ArtBase: base,
				Station: api.Station{Path: "/live", Name: "Example Radio", ContentType: "audio/mpeg", OnAir: true}}})
			var got string
			inBrowser(t, page, map[string]http.HandlerFunc{"/live/metadata": func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprintf(w, "data: {\"metadata\":\"Song\",\"metadata_ext\":{\"artwork_url\":%q}}\n\n", art[0])
				_ = http.NewResponseController(w).Flush()
				<-r.Context().Done()
			}}, `const img = q("[data-art]"); for (let i = 0; i < 100 && !img.getAttribute("src"); i++) { await sleep(50); } return img.getAttribute("src");`, &got)
			if got != art[1] {
				t.Errorf("for %s the page loads %q, want %q", art[0], got, art[1])
			}
		})
	}
}

// TestBrokenArtStaysHidden checks that cover art which cannot be loaded
// is hidden on the station index and in the web admin, that an update
// with the same art leaves it hidden, and that one with other art shows
// it.
func TestBrokenArtStaysHidden(t *testing.T) {
	t.Parallel()
	m := fullMount()
	m.Mount.MetadataExt = map[string]string{"song": "Artist - Song", "title": "Song", "artwork_url": "/gone.png"}
	for name, page := range map[string]string{
		"stations": renderPage(t, "stations", view{Title: "Stations on air", Public: true, Script: true, Refresh: true, Data: []api.Station{{Path: "/live", Name: "Example", OnAir: true, ArtworkURL: "/gone.png"}}}),
		"mount":    renderPage(t, "mount", view{Title: "Mount /live", Who: &api.Identity{User: "admin"}, Refresh: true, Data: m}),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var got struct{ First, Same, Other bool }
			inBrowser(t, page, map[string]http.HandlerFunc{"/logo.svg": func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "image/svg+xml")
				_, _ = w.Write(logo)
			}}, `const img = q('img[src="/gone.png"]'), region = img.closest("[data-refresh]"), copy = document.implementation.createHTMLDocument();
				img.loading = "eager";
				const update = (src) => { copy.body.innerHTML = region.outerHTML; const i = copy.querySelector('img[src="/gone.png"]'); i.removeAttribute("hidden"); i.removeAttribute("data-broken"); i.setAttribute("src", src); page.update(region, copy); };
				for (let i = 0; i < 100 && !img.hidden; i++) { await sleep(50); }
				const first = img.hidden;
				update("/gone.png"); await sleep(300); const same = img.hidden;
				update("/logo.svg"); await sleep(300); return { First: first, Same: same, Other: img.hidden };`, &got)
			if !got.First || !got.Same || got.Other {
				t.Errorf("the art is hidden after the load, an update with the same address and one with another: %+v; want true, true and false", got)
			}
		})
	}
}
