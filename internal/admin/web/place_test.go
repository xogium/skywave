// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package web

import (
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
	"github.com/xogium/skywave/internal/hls"
)

// placeStart runs before the page's script: it turns the updates on,
// makes the clocks that pace them fast, and stands in for the mount's
// metadata events.
const placeStart = `<script>
localStorage.setItem("skywave.refresh", "on");
const interval = window.setInterval.bind(window);
window.setInterval = (f, ms) => interval(f, Math.min(ms, 50));
const timeout = window.setTimeout.bind(window);
window.setTimeout = (f, ms) => timeout(f, Math.min(ms, 50));
window.EventSource = class { constructor() { window.events = this; } };
</script>`

// placeEnd runs after the page's script. It notes every text of the
// page, focuses what the test asks for, lets the script update the page,
// and reports what a reader of the page would have lost.
const placeEnd = `<script>
window.addEventListener("load", async () => {
  const texts = () => {
    const walk = document.createTreeWalker(document.getElementById("main"), NodeFilter.SHOW_TEXT);
    const out = [];
    while (walk.nextNode()) {
      if (walk.currentNode.data.trim()) {
        out.push(walk.currentNode);
      }
    }
    return out;
  };
  // item names the list item, row or figure a node belongs to.
  const item = (node) => {
    const el = node.parentElement.closest("li, tr, dl > div");
    const name = el && el.querySelector(".song-name, h2, h3, th, dt");
    return name ? name.textContent : "";
  };
  const before = texts().map((node) => ({ node, text: node.data.trim(), item: item(node) }));
  const focus = FOCUS && document.querySelector(FOCUS);
  if (focus) {
    focus.focus();
  }
  await fetch("/change");
  if (CLICK) {
    document.querySelector(CLICK).click();
  }
  if (window.events) {
    window.events.onmessage({ data: "{}" });
    window.events.onmessage({ data: JSON.stringify(EVENT) });
  }
  for (let i = 0; i < 100 && !document.getElementById("main").textContent.includes(DONE); i++) {
    await new Promise((resolve) => timeout(resolve, 50));
  }
  await new Promise((resolve) => timeout(resolve, 200));
  const result = { Updated: document.getElementById("main").textContent.includes(DONE), Lost: [], Swapped: [], FocusKept: !FOCUS || (focus !== null && document.activeElement === focus) };
  for (const { node, text, item: was } of before) {
    if (!node.isConnected) {
      result.Lost.push(text);
    } else if (was && item(node) !== was) {
      result.Swapped.push(text);
    }
  }
  result.Focused = document.activeElement.textContent.trim().split("\n")[0];
  result.Items = Array.from(document.querySelectorAll(".song-name, .station h2, .card h3, tbody th, dt")).map((el) => el.textContent);
  await fetch("/result", { method: "POST", body: JSON.stringify(result) });
});
</script>`

// placeResult is what placeEnd reports.
type placeResult struct {
	// Updated reports whether the page showed the change.
	Updated bool
	// Lost holds the texts whose place on the page is gone, and Swapped
	// those that now belong to another item than before.
	Lost, Swapped []string
	// FocusKept reports whether the focused element still has the focus.
	FocusKept bool
	// Focused is the first line of what has the focus.
	Focused string
	// Items names the page's list items, rows and figures after it.
	Items []string
}

// chrome returns the path of a Chrome or Chromium, or skips the test.
func chrome(t *testing.T) string {
	t.Helper()
	for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"} {
		if path, err := exec.LookPath(name); err == nil {
			return path
		}
	}
	t.Skip("no Chrome or Chromium is installed")
	return ""
}

// updatePlace opens the page name in browser with the data before,
// focuses what the selector focus finds and, after the change, clicks
// what click finds, if they are set, and has the script
// update the page to the data after, which shows done. event is the
// metadata event that the mount sends with the change.
func updatePlace(t *testing.T, browser, name string, v view, before, after any, event, focus, click, done string) placeResult {
	t.Helper()
	v.Data = before
	old := renderPage(t, name, v)
	v.Data = after
	changed := renderPage(t, name, v)
	end := strings.NewReplacer("FOCUS", fmt.Sprintf("%q", focus), "CLICK", fmt.Sprintf("%q", click), "EVENT", event, "DONE", fmt.Sprintf("%q", done)).Replace(placeEnd)
	var change atomic.Bool
	results := make(chan placeResult, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/", "/live/" + ListenName:
			body := old
			if change.Load() {
				body = changed
			}
			body = strings.Replace(body, "<head>", "<head>"+placeStart, 1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, strings.Replace(body, "</body>", end+"</body>", 1))
		case ScriptPath:
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
			_, _ = w.Write(script)
		case StylePath:
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
			_, _ = w.Write(style)
		case "/change":
			change.Store(true)
		case "/result":
			var got placeResult
			if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
				t.Errorf("the page's report could not be read: %v", err)
			}
			results <- got
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	// The browser's helpers may write to its profile for a moment after
	// it ends, which t.TempDir does not allow.
	profile, err := os.MkdirTemp("", "skywave-place-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(profile) }()
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, browser, "--headless=new", "--disable-gpu", "--no-first-run", "--user-data-dir="+profile, srv.URL) //nolint:gosec // The browser is found by chrome.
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
		return got
	case <-time.After(60 * time.Second):
		t.Fatal("the browser did not report within a minute")
		return placeResult{}
	}
}

// placeSongs returns a list of the songs numbered from first down to
// last, of total, the first of which plays.
func placeSongs(first, last, total int, replayFirst bool) *songList {
	l := &songList{Total: total, RewindType: "audio/mpeg"}
	for i := first; i >= last; i-- {
		s := playedSong{Key: fmt.Sprintf("key-%d", i), Name: fmt.Sprintf("Song %d", i), Artist: fmt.Sprintf("Artist %d", i), Song: fmt.Sprintf("Artist %d - Song %d", i, i),
			Started: time.Date(2026, 12, 10, 9, i, 0, 0, time.UTC), Playing: i == first, Seconds: 60}
		if i != first || replayFirst {
			s.Rewind = hls.KeptFull
		}
		if s.Playing {
			s.Seconds = 0
		}
		l.Songs = append(l.Songs, s)
	}
	return l
}

// TestUpdatesKeepThePlace checks in a browser that the script's updates
// of each page leave every element that stays on the page in place, so
// that the focus and a screen reader's position survive them.
func TestUpdatesKeepThePlace(t *testing.T) {
	if testing.Short() {
		t.Skip("starts a browser")
	}
	browser := chrome(t)
	admin := &api.Identity{User: "admin"}

	listen := func(title string, songs *songList) listenPage {
		return listenPage{Format: "MP3", Songs: songs, Station: api.Station{Path: "/live", Name: "Example Radio", ContentType: "audio/mpeg", OnAir: true,
			Song: title, Title: title, Artist: "Artist", Listeners: 3}}
	}
	station := func(path, song, description string) api.Station {
		return api.Station{Path: path, Name: "Name of " + path, OnAir: true, Song: song, Description: description, Genre: "Jazz"}
	}
	replays := func(st api.Station) api.Station {
		st.Replays = true
		return st
	}
	card := func(path, title string) api.Mount {
		return api.Mount{Path: path, Title: title, ContentType: "audio/mpeg", Source: &api.Source{ConnectedSeconds: 60}}
	}
	fewer, more := fullMount(), fullMount()
	fewer.Songs, more.Songs = placeSongs(10, 1, 10, false), placeSongs(11, 2, 11, false)
	fewer.Mount.Source.Timing = nil
	fewer.Mount.MetadataExt = map[string]string{"song": "Artist - Song", "title": "Song"}
	more.Mount.MetadataExt = map[string]string{"song": "Artist - Song", "title": "Song", "artist": "Artist", "album": "Album"}
	more.Mount.FallbackFile = "back.mp3"
	more.Listeners = slices.Concat([]api.Listener{{ID: 3, Remote: "198.51.100.9:1"}}, more.Listeners[1:])

	for _, tt := range []struct {
		name, page    string
		view          view
		before, after any
		event         string
		focus, click  string
		done          string
		// focused is the first line of what must have the focus, or
		// empty for what had it before.
		focused string
		// lost holds the texts that the change itself takes away.
		lost []string
		// items holds some of the items the page must list after it.
		items []string
	}{
		{
			name: "a new song on a station's page", page: "listen", view: view{Title: "Example Radio", Public: true, Script: true, Refresh: true, Replay: true},
			before: listen("Song 10", placeSongs(10, 1, 10, false)), after: listen("Song 11", placeSongs(11, 2, 11, false)),
			event: `{"metadata":"Artist - Song 11","metadata_ext":{"title":"Song 11","artist":"Artist"}}`,
			focus: `[data-key="key-7"] button`, done: "Show all 11 songs", items: []string{"Song 11", "Song 10", "Song 7", "Song 1"},
		},
		{
			name: "a new song while the oldest has the focus", page: "listen", view: view{Title: "Example Radio", Public: true, Script: true, Refresh: true, Replay: true},
			before: listen("Song 10", placeSongs(10, 1, 10, false)), after: listen("Song 11", placeSongs(11, 2, 11, false)),
			event: `{"metadata":"Artist - Song 11","metadata_ext":{"title":"Song 11","artist":"Artist"}}`,
			focus: `[data-key="key-1"] button`, done: "Show all 11 songs", items: []string{"Song 11", "Song 1"},
		},
		{
			name: "the oldest song expires", page: "listen", view: view{Title: "Example Radio", Public: true, Script: true, Refresh: true, Replay: true},
			before: listen("Song 5", placeSongs(5, 1, 5, true)), after: listen("Song 6", placeSongs(6, 3, 4, false)),
			event: `{"metadata":"Artist - Song 6","metadata_ext":{"title":"Song 6","artist":"Artist"}}`,
			focus: `[data-key="key-5"] button`, done: "Song 6", items: []string{"Song 6", "Song 5", "Song 3"},
		},
		{
			name: "the rest of the songs", page: "listen", view: view{Title: "Example Radio", Public: true, Script: true, Refresh: true, Replay: true},
			before: listen("Song 11", placeSongs(11, 2, 11, true)), after: listen("Song 11", placeSongs(11, 1, 11, true)),
			event: `{"metadata":"Artist - Song 11","metadata_ext":{"title":"Song 11","artist":"Artist"}}`,
			focus: "[data-more]", click: "[data-more]", done: "Artist 1\n", focused: "Song 1", lost: []string{"Show all 11 songs"}, items: []string{"Song 11", "Song 1"},
		},
		{
			name: "stations come and go", page: "stations", view: view{Title: "Stations on air", Public: true, Script: true, Refresh: true},
			before: []api.Station{station("/a", "", "About a"), station("/c", "Song c", ""), station("/d", "Song d", "About d")},
			after:  []api.Station{replays(station("/a", "Song a", "About a")), station("/b", "Song b", ""), station("/d", "Another d", "About d")},
			event:  "{}", done: "Song b", lost: []string{"Name of /c", "Now playing:", "Song c", "Jazz. 0 listeners."},
			items: []string{"Name of /a", "Name of /b", "Name of /d"},
		},
		{
			name: "mounts come and go", page: "overview", view: view{Title: "Overview", Who: admin, Refresh: true},
			before: overview{Server: &api.ServerStatus{}, Mounts: []api.Mount{card("/b", ""), card("/c", "Song c")}},
			after:  overview{Server: &api.ServerStatus{}, Mounts: []api.Mount{card("/a", "Song a"), card("/b", "Song b"), card("/c", "Song c")}},
			event:  "{}", done: "Song b", items: []string{"/a", "/b", "/c"},
		},
		{
			name: "a mount's page", page: "mount", view: view{Title: "Mount /live", Who: admin, Refresh: true},
			before: fewer, after: more, event: "{}", done: "back.mp3",
			// The listener 7 left.
			lost:  []string{"7", "198.51.100.3:5000", "mpv 0.38", "1 minute, 5 seconds", "1.3 MB", "Disconnect"},
			items: []string{"3", "9", "Song 11", "Song 10", "Song 1", "Artist", "Album", "Fallback file", "Clock drift"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := updatePlace(t, browser, tt.page, tt.view, tt.before, tt.after, tt.event, tt.focus, tt.click, tt.done)
			if !got.Updated {
				t.Errorf("the page was not updated; it lists %q", got.Items)
			}
			if tt.focused == "" && !got.FocusKept || tt.focused != "" && got.Focused != tt.focused {
				t.Errorf("the update moved the focus to %q", got.Focused)
			}
			if len(got.Swapped) > 0 {
				t.Errorf("texts that now belong to another item: %q", got.Swapped)
			}
			slices.Sort(got.Lost)
			slices.Sort(tt.lost)
			if !slices.Equal(got.Lost, tt.lost) {
				t.Errorf("texts whose place was lost: %q, want %q", got.Lost, tt.lost)
			}
			for _, want := range tt.items {
				if !slices.Contains(got.Items, want) {
					t.Errorf("the page lists %q, want %q among them", got.Items, want)
				}
			}
		})
	}
}
