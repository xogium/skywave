// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package web

import (
	"io"
	"net/http"
	"reflect"
	"testing"
)

// rewindPlaylist is the latest part of a rewind in which Song A plays
// twice, and which starts in the middle of the first.
const rewindPlaylist = `#EXTM3U
#EXT-X-VERSION:9
#EXT-X-TARGETDURATION:6
#EXT-X-MEDIA-SEQUENCE:100
#EXT-X-SKIP:SKIPPED-SEGMENTS=20
#EXT-X-MAP:URI="init.mp4?v=1:2"
#EXT-X-PROGRAM-DATE-TIME:2026-12-10T09:00:00.000Z
#EXTINF:6.000,Artist - Song A
a.m4s
#EXT-X-PROGRAM-DATE-TIME:2026-12-10T09:00:06.000Z
#EXTINF:4.000,Artist - Song B, live: part 1
b.m4s
#EXT-X-PROGRAM-DATE-TIME:2026-12-10T09:00:10.000Z
#EXTINF:6.000,Artist - Song A
c.m4s
#EXT-X-DISCONTINUITY
#EXT-X-MAP:URI="/other/init.mp4"
#EXT-X-PROGRAM-DATE-TIME:2026-12-10T09:01:00.000Z
#EXTINF:5.000,Artist - Song A
https://example.com/d.m4s
`

// TestRewind checks in a browser how rewind.js reads a playlist and finds
// places in it.
func TestRewind(t *testing.T) {
	t.Parallel()
	page, routes := playerPage(t, headOnly)
	routes["/live/hls-rewind.m3u8"] = func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=128000\nmedia/list.m3u8\n")
	}
	routes["/live/media/list.m3u8"] = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "_HLS_skip=YES" {
			http.Error(w, "The playlist was asked for with the query "+r.URL.RawQuery, http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, rewindPlaylist)
	}
	type segment struct {
		Seq              int
		Length           float64
		Song, Init, From string
	}
	type found struct {
		Target   float64
		Segments []segment
		// Songs is where songs were found, Between the length of the
		// audio between two places in both directions, and Held the first
		// segment that the browser's own player found.
		Songs, Between, Held []int
		// Live is where playing live starts with a target duration of 6,
		// 2 and 60 seconds.
		Live []int
	}
	want := found{
		Target: 6,
		Segments: []segment{
			{120, 6, "Artist - Song A", "/live/media/init.mp4?v=1:2", "/live/media/a.m4s"},
			{121, 4, "Artist - Song B, live: part 1", "/live/media/init.mp4?v=1:2", "/live/media/b.m4s"},
			{122, 6, "Artist - Song A", "/live/media/init.mp4?v=1:2", "/live/media/c.m4s"},
			{123, 5, "Artist - Song A", "/other/init.mp4", "https://example.com/d.m4s"},
		},
		Songs:   []int{0, 1, 2, -1},
		Between: []int{16, -10, 0},
		Held:    []int{0, 1},
		Live:    []int{1, 3, 0},
	}
	var got found
	inBrowser(t, page, routes, `const { target, segments } = await rewind.loadPlaylist("/live/hls-rewind.m3u8", true);
		const here = (url) => url.replace(location.origin, ""); const at = (time) => Date.parse("2026-12-10T" + time + "Z");
		return { target, segments: segments.map((s) => ({ ...s, init: here(s.init), from: here(s.url) })),
			songs: [["Artist - Song A", at("08:59:50")], ["Artist - Song B, live: part 1", at("09:00:06")], ["Artist - Song A", at("09:00:11")], ["Artist - Song C", 0]].map(([name, time]) => rewind.findSong(segments, name, time)),
			between: [rewind.between(segments, 0, 3), rewind.between(segments, 3, 1), rewind.between(segments, 2, 2)],
			held: [rewind.firstHeld(segments, at("09:00:12"), 12), rewind.firstHeld(segments, at("09:01:02"), 12)],
			live: [6, 2, 60].map((target) => rewind.liveStart({ segments, target })) };`, &got)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the rewind was read as\n%+v\nwant\n%+v", got, want)
	}
}
