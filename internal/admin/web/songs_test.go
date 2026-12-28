// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package web

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/admin/api"
	"github.com/xogium/skywave/internal/codec/mp3/mp3test"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/hls"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/stream"
)

// play makes the mount /live play each of forms, metadata updates, in
// turn, as a source would.
func (f *fixture) play(t *testing.T, forms ...string) {
	t.Helper()
	for _, form := range forms {
		src := f.onAir(t, "/live", meta.StreamInfo{Name: "Example Radio"}, form)
		src.Close()
	}
}

// listenAll serves the public page of /live with its whole song log.
func (f *fixture) listenAll(t *testing.T) string {
	t.Helper()
	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/live/listen?songs=all", nil)
	r.RemoteAddr = f.remote
	w := httptest.NewRecorder()
	f.h.ServeListen(w, r, "/live", ListenName)
	return w.Body.String()
}

// songNames returns the names of the songs a public page lists.
func songNames(body string) []string {
	var names []string
	for _, m := range regexp.MustCompile(`<p class="song-name" data-key="name">([^<]*)</p>`).FindAllStringSubmatch(body, -1) {
		names = append(names, m[1])
	}
	return names
}

func TestListenPageListsSongs(t *testing.T) {
	f := newFixture(t, true)
	if body := f.listenPage(t, "/live").Body.String(); !strings.Contains(body, "No songs yet.") {
		t.Errorf("the page of a mount that played nothing does not say so:\n%s", body)
	}
	f.play(t, "song=First+%3Cb%3ESong", "artist=Example+Artist&title=Second+Song&album=Example+Album")
	f.onAir(t, "/live", meta.StreamInfo{}, "artist=Example+Artist&title=Third+Song&duration=00:04:20")
	body := f.listenPage(t, "/live").Body.String()
	if got, want := songNames(body), []string{"Third Song", "Second Song", "First &lt;b&gt;Song"}; !slices.Equal(got, want) {
		t.Errorf("the page lists %q, want %q", got, want)
	}
	for _, want := range []string{`<p data-key="by">Example Artist, Example Album</p>`, "Playing now, since <time ", ", length 4 minutes, 20 seconds</p>", "Started at <time "} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "songs=all") {
		t.Error("the page links to more songs, but lists all of them")
	}
}

func TestListenPageShowsMoreSongs(t *testing.T) {
	f := newFixture(t, true)
	const songs = shownSongs + 3
	for i := range songs {
		f.play(t, fmt.Sprintf("song=Song+%d", i))
	}
	body := f.listenPage(t, "/live").Body.String()
	if got := songNames(body); len(got) != shownSongs || got[0] != "Song 12" {
		t.Errorf("the page lists %q, want the newest %d songs", got, shownSongs)
	}
	if want := `<a href="/live/listen?songs=all#songs" data-more>Show all 13 songs</a>`; !strings.Contains(body, want) {
		t.Errorf("the page lacks %q:\n%s", want, body)
	}
	all := f.listenAll(t)
	if got := songNames(all); len(got) != songs || strings.Contains(all, "Show all") {
		t.Errorf("the whole list has %q, want all %d songs and no link to more", got, songs)
	}
}

func TestPublicSongsCanBeOff(t *testing.T) {
	for name, change := range map[string]func(*config.Mount){
		"public_songs off": func(c *config.Mount) { c.PublicSongs = false },
		"song_log off":     func(c *config.Mount) { c.SongLog = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, true)
			f.play(t, "song=Hidden+Song")
			f.reconfigure(t, change)
			w := f.listenPage(t, "/live")
			if body := w.Body.String(); w.Code != http.StatusOK || strings.Contains(body, "Hidden Song") || strings.Contains(body, "Recently played") {
				t.Errorf("the page answered %d and lists songs:\n%s", w.Code, body)
			}
		})
	}
}

// TestMountPageListsSongs checks the web admin's list, which the
// public_songs key does not change.
func TestMountPageListsSongs(t *testing.T) {
	f := newFixture(t, true)
	f.reconfigure(t, func(c *config.Mount) { c.PublicSongs = false })
	c := f.signIn(t, "source", "source-pw", "/live")
	if body := f.serve(t, http.MethodGet, MountPagePath+"?mount=/live", nil, c).Body.String(); !strings.Contains(body, "Songs played") || !strings.Contains(body, "No songs yet.") {
		t.Errorf("the page of a mount that played nothing does not say so:\n%s", body)
	}
	for i := range shownSongs + 1 {
		f.play(t, fmt.Sprintf("artist=Example+Artist&title=Song+%d", i))
	}
	body := f.serve(t, http.MethodGet, MountPagePath+"?mount=/live", nil, c).Body.String()
	for _, want := range []string{"The newest of 11 songs, newest first", `<th scope="row">Song 10</th><td>Example Artist</td>`, `<a href="/admin/mount?mount=/live&amp;songs=all#songs">Show all 11 songs</a>`} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, ">Song 0<") {
		t.Error("the page lists more than the newest songs")
	}
	if body := f.serve(t, http.MethodGet, MountPagePath+"?mount=/live&songs=all", nil, c).Body.String(); !strings.Contains(body, ">Song 0<") || !strings.Contains(body, "11 songs, newest first") {
		t.Errorf("the whole list lacks the oldest song:\n%s", body)
	}
	f.reconfigure(t, func(c *config.Mount) { c.SongLog = 0 })
	if body := f.serve(t, http.MethodGet, MountPagePath+"?mount=/live", nil, c).Body.String(); strings.Contains(body, "Songs played") {
		t.Error("the page lists the songs of a mount without a song log")
	}
}

func TestListSongs(t *testing.T) {
	sec := func(v float64) *float64 { return &v }
	at := time.Date(2026, 12, 12, 13, 5, 9, 0, time.UTC)
	got := listSongs([]api.LoggedSong{
		{Song: "A - B", MetadataExt: map[string]string{"title": "B", "artist": "A"}, Timestamp: at.UnixMilli(), DeclaredDurationSeconds: sec(200)},
		{Song: "C - D", MetadataExt: map[string]string{"artist": "C"}, Timestamp: at.Add(-time.Minute).UnixMilli(), DurationSeconds: sec(59.6), DeclaredDurationSeconds: sec(200), Ended: true},
		{Song: "E", Timestamp: at.Add(-time.Hour).UnixMilli(), Ended: true},
	}, false, "")
	want := []struct {
		name, artist string
		playing      bool
		seconds      int64
	}{{"B", "A", true, 200}, {"C - D", "", false, 60}, {"E", "", false, 0}}
	for i, w := range want {
		if s := got.Songs[i]; s.Name != w.name || s.Artist != w.artist || s.Playing != w.playing || s.Seconds != w.seconds {
			t.Errorf("song %d is %+v, want %+v", i, s, w)
		}
	}
	if s := clockTime(got.Songs[0].Started); s != "13:05 UTC" {
		t.Errorf("the first song started at %q", s)
	}
}

// TestListenPageOffersReplay checks that the page names the rewind's
// media type and offers to replay the songs whose start it holds, and
// that its policy then, and only then, lets its script play audio.
func TestListenPageOffersReplay(t *testing.T) {
	const policy, replayPolicy, button = "media-src 'self';", "media-src 'self' blob:;", "data-replay>"
	f := newFixture(t, true)
	src := f.onAir(t, "/live", meta.StreamInfo{}, "artist=Example+Artist&title=%22Example%22+Song")
	w := f.listenPage(t, "/live")
	if body := w.Body.String(); strings.Contains(body, button) || !strings.Contains(body, `data-rewind=""`) || !strings.Contains(w.Header().Get("Content-Security-Policy"), policy) {
		t.Errorf("the page of a mount without a rewind offers replay, with the policy %q:\n%s", w.Header().Get("Content-Security-Policy"), body)
	}

	f.reconfigure(t, func(c *config.Mount) {
		c.HLSRewind, c.HLSRewindStorage = config.Duration(10*time.Minute), config.StorageMemory
	})
	w = f.listenPage(t, "/live")
	if body := w.Body.String(); strings.Contains(body, button) || !strings.Contains(w.Header().Get("Content-Security-Policy"), replayPolicy) {
		t.Errorf("the page of a mount whose rewind is empty offers replay, or its policy %q forbids it:\n%s", w.Header().Get("Content-Security-Policy"), body)
	}

	// Ten seconds of MP3 frames, at 128 kbit/s, fill at least one
	// segment.
	frame := append([]byte{0xff, 0xfb, 0x90, 0}, make([]byte, 413)...)
	for range 10 * 44100 / 1152 {
		src.WriteMedia(frame, true, stream.Media{Samples: 1152, Rate: 44100})
	}
	body := f.listenPage(t, "/live").Body.String()
	for _, want := range []string{
		`data-rewind="audio/mpeg"`,
		`data-song="Example Artist - &#34;Example&#34; Song"`,
		`aria-label="Play from here: &#34;Example&#34; Song, Example Artist" data-replay>Play from here</button>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q:\n%s", want, body)
		}
	}
}

// TestListenPageOffersHLS checks that the page names the media type of the
// mount's HLS segments once there are any, and that its policy then lets
// its script play them, but not on a mount with a file that HLS listeners
// would not hear.
func TestListenPageOffersHLS(t *testing.T) {
	const none, offered, policy = `data-hls=""`, `data-hls="audio/mpeg"`, "media-src 'self' blob:;"
	f := newFixture(t, true)
	src := f.onAir(t, "/live", meta.StreamInfo{}, "song=Song")
	check := func(when, want string) {
		t.Helper()
		w := f.listenPage(t, "/live")
		if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(w.Body.String(), want) || strings.Contains(csp, policy) != (want == offered) {
			t.Errorf("%s, the page lacks %s, or its policy is wrong: %q", when, want, csp)
		}
	}
	check("before the first segment", none)
	frame := append([]byte{0xff, 0xfb, 0x90, 0}, make([]byte, 413)...)
	for range 10 * 44100 / 1152 {
		src.WriteMedia(frame, true, stream.Media{Samples: 1152, Rate: 44100})
	}
	check("with segments", offered)
	file := filepath.Join(t.TempDir(), "roll.mp3")
	if err := os.WriteFile(file, bytes.Repeat(mp3test.Frame(0), 100), 0o600); err != nil {
		t.Fatal(err)
	}
	f.reconfigure(t, func(c *config.Mount) { c.PrerollFile = file })
	check("with a pre-roll", none)
	f.reconfigure(t, func(c *config.Mount) { c.PrerollFile, c.PostrollFile = "", file })
	check("with a post-roll", none)
	f.reconfigure(t, func(c *config.Mount) { c.PostrollFile = "" })
	check("without them", offered)
	f.reconfigure(t, func(c *config.Mount) { c.HLS = false })
	check("with hls off", none)
}

// TestIconMarksMountsWithARewind checks that the station index and
// the overview of the web admin mark a mount that keeps an HLS rewind,
// before its heading, and that the index does so only when the mount's
// page can replay its songs.
func TestIconMarksMountsWithARewind(t *testing.T) {
	const icon = "<title>Rewind icon: earlier songs can be replayed</title>"
	rewind := func(c *config.Mount) {
		c.HLSRewind, c.HLSRewindStorage = config.Duration(10*time.Minute), config.StorageMemory
	}
	for name, tt := range map[string]struct {
		contentType     string
		change          func(*config.Mount)
		index, overview bool
	}{
		"no rewind":     {contentType: "audio/mpeg", change: func(*config.Mount) {}},
		"rewind":        {contentType: "audio/mpeg", change: rewind, index: true, overview: true},
		"HLS off":       {contentType: "audio/mpeg", change: func(c *config.Mount) { rewind(c); c.HLS = false }},
		"songs hidden":  {contentType: "audio/mpeg", change: func(c *config.Mount) { rewind(c); c.PublicSongs = false }, overview: true},
		"no song log":   {contentType: "audio/mpeg", change: func(c *config.Mount) { rewind(c); c.SongLog = 0 }, overview: true},
		"not packaged":  {contentType: "audio/webm", change: rewind},
		"nothing on it": {change: rewind, overview: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, true)
			f.reconfigure(t, tt.change)
			if tt.contentType != "" {
				src, err := f.reg.Lookup("/live").Attach(tt.contentType, func(error) {})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(src.Close)
				src.WriteMedia([]byte("frame"), true, stream.Media{Samples: 1152, Rate: 44100})
			}
			for page, want := range map[string]struct {
				body, heading string
				marked        bool
			}{
				"index":    {f.serve(t, http.MethodGet, StationsPath, nil, nil).Body.String(), `<h2><a href="/live/listen">`, tt.index},
				"overview": {f.serve(t, http.MethodGet, IndexPath, nil, f.signIn(t, "admin", "admin-pw", "")).Body.String(), `<h3><a href="/admin/mount?mount=/live">`, tt.overview},
			} {
				checkAccessible(t, page, want.body)
				// Only /live can have a rewind, so the page has one
				// icon at most.
				before, _, listed := strings.Cut(want.body, want.heading)
				if tt.contentType != "" && !listed {
					t.Errorf("the %s does not list the mount:\n%s", page, want.body)
				}
				if got := strings.Count(want.body, icon); got > 1 || (got == 1) != want.marked || strings.Contains(before, icon) != want.marked {
					t.Errorf("the %s has %d rewind icons, want one before the mount's heading: %t\n%s", page, got, want.marked, want.body)
				}
			}
		})
	}
}

// TestSongsShowWhatTheRewindHolds checks that the page has a button for
// a song that the rewind holds whole or in part, says so when it holds
// none of it, and does neither when nothing can be replayed.
func TestSongsShowWhatTheRewindHolds(t *testing.T) {
	full, partial, none := hls.KeptFull, hls.KeptPartial, hls.KeptNone
	log := []api.LoggedSong{{Song: "Whole", Rewind: &full}, {Song: "Cut", Rewind: &partial}, {Song: "Gone", Rewind: &none}, {Song: "Unknown"}}
	f := newFixture(t, true)
	page := func(rewindType string) string {
		list := listSongs(log, false, rewindType)
		w := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/live/listen", nil)
		f.h.render(w, r, http.StatusOK, "listen", view{Title: "Example Radio", Public: true, Script: true, Data: listenPage{Station: api.Station{Path: "/live"}, Songs: &list}})
		return w.Body.String()
	}
	body := page("audio/aac")
	for _, want := range []string{
		`aria-label="Play from here: Whole" data-replay>Play from here</button>`,
		`aria-label="Play what is left: Cut" data-replay="rest">Play what is left</button>`,
		`data-replay-gone>Audio no longer available</p>`,
	} {
		if strings.Count(body, want) != 1 {
			t.Errorf("the page has %q %d times, want once:\n%s", want, strings.Count(body, want), body)
		}
	}
	if body := page(""); strings.Contains(body, "data-replay") {
		t.Errorf("the page of a mount with nothing to replay speaks of it:\n%s", body)
	}
}

// TestReplayButtonNames checks that the buttons of songs with the same
// title have names that tell them apart: by the artist, and for a song
// played twice, also when the list leaves one out, by when it started.
func TestReplayButtonNames(t *testing.T) {
	full, partial := hls.KeptFull, hls.KeptPartial
	song := func(at int64, title, artist string, rewind *hls.Kept) api.LoggedSong {
		fields := map[string]string{"title": title}
		if artist != "" {
			fields["artist"] = artist
		}
		return api.LoggedSong{Timestamp: at, Song: artist + " - " + title, MetadataExt: fields, Rewind: rewind}
	}
	log := []api.LoggedSong{song(90, "Home", "Artist A", &full), song(80, "Home", "Artist B", &full), song(70, "Away", "Artist A", &full), song(60, "Home", "Artist A", &partial), song(50, "Untitled", "", &full)}
	for i := range shownSongs {
		log = append(log, song(int64(40-i), fmt.Sprintf("Song %d", i), "Artist C", &full))
	}
	log = append(log, song(1, "Away", "Artist A", &partial))
	list := listSongs(log, false, "audio/mpeg")
	body := renderPage(t, "listen", view{Title: "Example Radio", Public: true, Script: true, Data: listenPage{Station: api.Station{Path: "/live"}, Songs: &list}})
	for _, want := range []string{
		`id="replay-90" aria-label="Play from here: Home, Artist A" aria-labelledby="replay-90 start-90" data-replay>`,
		`id="replay-80" aria-label="Play from here: Home, Artist B" data-replay>`,
		`id="replay-70" aria-label="Play from here: Away, Artist A" aria-labelledby="replay-70 start-70" data-replay>`,
		`id="replay-60" aria-label="Play what is left: Home, Artist A" aria-labelledby="replay-60 start-60" data-replay="rest">`,
		`id="replay-50" aria-label="Play from here: Untitled" data-replay>`,
		`<time id="start-60" datetime=`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q:\n%s", want, body)
		}
	}
	if len(list.Songs) != shownSongs {
		t.Errorf("the list has %d songs, want the newest %d", len(list.Songs), shownSongs)
	}
}
