// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package web

import (
	"bytes"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/admin/api"
)

// fullMount is a mount with every part the mount page can show.
func fullMount() mountPage {
	drift, jitter := 12.5, 3.25
	since := time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC)
	return mountPage{
		Mount: api.Mount{
			Path: "/live", Listed: true, Fallback: "/backup", ContentType: "audio/mpeg", Title: "Artist - Song <b>",
			Listeners: 2, MaxListeners: 50, MediaSeconds: 7322.4,
			MetadataExt: map[string]string{"song": "Artist - Song <b>", "artist": "Artist", "record_label": "Label", "artwork_url": "https://example.com/art.jpg"},
			Source: &api.Source{Remote: "192.0.2.5:40000", UserAgent: "Liquidsoap/2.2", ContentType: "audio/mpeg", Connected: since, ConnectedSeconds: 9000,
				Timing:   &api.Timing{AudioSeconds: 9000, Speed: 1.0001, BurstSeconds: 0.4, PeakBurstSeconds: 2, DriftPPM: &drift, JitterMS: &jitter, SilenceSeconds: 95.4},
				Dejitter: &api.Dejitter{TargetSeconds: 2, DepthSeconds: 1.9, Underruns: 1},
				SRT:      &api.SRT{RTTMS: 21.5, LatencyMS: 120, PacketsReceived: 1000, PacketsLost: 4, PacketsRetransmitted: 3, PacketsDropped: 1}},
		},
		Listeners: []api.Listener{
			{ID: 7, Remote: "198.51.100.3:5000", UserAgent: "mpv 0.38", Connected: since, ConnectedSeconds: 65, BytesSent: 1_260_000},
			{ID: 9, Remote: "[2001:db8::9]:5000", Connected: since, ConnectedSeconds: 3, BytesSent: 900},
		},
	}
}

// renderPage renders the page name with v as render would.
func renderPage(t *testing.T, name string, v view) string {
	t.Helper()
	var buf bytes.Buffer
	if err := pages[name].Execute(&buf, v); err != nil {
		t.Fatalf("rendering %s: %v", name, err)
	}
	return buf.String()
}

func TestMountPageShowsEverything(t *testing.T) {
	who := api.Identity{User: "admin"}
	body := renderPage(t, "mount", view{Title: "Mount /live", Who: &who, Version: "v1.0.0", Data: fullMount()})
	for _, want := range []string{
		"Live", "Artist - Song &lt;b&gt;", `alt="Cover art"`, "<dt>Record label</dt><dd>Label</dd>", "2 of 50",
		`href="/admin/mount?mount=/backup"`, "2 hours, 2 minutes", "Liquidsoap/2.2", "12.5 parts per million", "3.2 milliseconds", "1 minute, 35 seconds without a break, up to now",
		"1.9 of 2.0 seconds", "1 time", "21.5 milliseconds", "<dt>Packets lost</dt><dd>4</dd>", "<dt>Packets sent again</dt><dd>3</dd>", "1, too late or received already",
		"<caption>2 listeners connected</caption>", `<th scope="row">7</th>`, "1.3 MB", "900 bytes", "Not given", "1 minute, 5 seconds",
		`<time datetime="2026-12-10T09:30:00Z">10 December 2026, 09:30 UTC</time>`, "Skywave v1.0.0",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the mount page lacks %q", want)
		}
	}
	if strings.Contains(body, "<b>") {
		t.Error("the mount page did not escape the title")
	}
}

// TestMountPageFallbackFile checks what the mount page says of a mount
// that has a fallback file, whether it plays the file or its fallback.
func TestMountPageFallbackFile(t *testing.T) {
	who := api.Identity{User: "admin"}
	m := api.Mount{Path: "/live", Listed: true, Fallback: "/backup", FallbackFile: "back <soon>.mp3", ContentType: "audio/mpeg", PlayingFallback: true, PlayingFallbackFile: true}
	body := renderPage(t, "mount", view{Title: "Mount /live", Who: &who, Data: mountPage{Mount: m}})
	for _, want := range []string{"Playing its fallback file back &lt;soon&gt;.mp3</p>", "<dt>Fallback file</dt><dd>back &lt;soon&gt;.mp3</dd>"} {
		if !strings.Contains(body, want) {
			t.Errorf("while the file plays, the mount page lacks %q", want)
		}
	}
	m.PlayingFallbackFile = false
	body = renderPage(t, "mount", view{Title: "Mount /live", Who: &who, Data: mountPage{Mount: m}})
	if strings.Contains(body, "Playing its fallback file") {
		t.Error("the mount page says the file plays while the fallback does")
	}
}

var (
	reLang    = regexp.MustCompile(`<html lang="en">`)
	reH1      = regexp.MustCompile(`<h1[ >]`)
	reInput   = regexp.MustCompile(`<(?:input|select) [^>]*>`)
	reID      = regexp.MustCompile(` id="([^"]+)"`)
	reImg     = regexp.MustCompile(`<img [^>]*>`)
	reIDs     = regexp.MustCompile(` id="([^"]+)"`)
	reRefs    = regexp.MustCompile(` aria-(?:describedby|labelledby)="([^"]+)"`)
	reHeading = regexp.MustCompile(`<h([1-6])[ >]`)
)

// checkAccessible checks what can be checked of a page's accessibility
// from its markup: a language, one first-level heading, headings that
// never skip a level going down, a label for every visible input, alt
// text on every image, unique IDs, and ARIA references that resolve.
func checkAccessible(t *testing.T, name, body string) {
	t.Helper()
	if !reLang.MatchString(body) {
		t.Errorf("%s: the page does not declare its language", name)
	}
	if n := len(reH1.FindAllString(body, -1)); n != 1 {
		t.Errorf("%s: the page has %d first-level headings, want 1", name, n)
	}
	last := 0
	for _, m := range reHeading.FindAllStringSubmatch(body, -1) {
		level := int(m[1][0] - '0')
		if level > last+1 {
			t.Errorf("%s: a level %d heading follows level %d", name, level, last)
		}
		last = level
	}
	for _, in := range reInput.FindAllString(body, -1) {
		if strings.Contains(in, `type="hidden"`) {
			continue
		}
		id := reID.FindStringSubmatch(in)
		if id == nil || !strings.Contains(body, `<label for="`+id[1]+`">`) {
			t.Errorf("%s: the input %s has no label", name, in)
		}
	}
	for _, img := range reImg.FindAllString(body, -1) {
		if !strings.Contains(img, ` alt="`) {
			t.Errorf("%s: the image %s has no alt text", name, img)
		}
	}
	ids := make(map[string]bool)
	for _, m := range reIDs.FindAllStringSubmatch(body, -1) {
		if ids[m[1]] {
			t.Errorf("%s: the id %q is used twice", name, m[1])
		}
		ids[m[1]] = true
	}
	for _, m := range reRefs.FindAllStringSubmatch(body, -1) {
		for _, ref := range strings.Fields(m[1]) {
			if !ids[ref] {
				t.Errorf("%s: an ARIA attribute refers to the missing id %q", name, ref)
			}
		}
	}
}

func TestPagesAreAccessible(t *testing.T) {
	admin := api.Identity{User: "admin"}
	source := api.Identity{User: "source", Mount: "/live"}
	status := api.ServerStatus{Version: "v1", Listeners: 2, MaxListeners: 10, Mounts: 1, Started: time.Unix(0, 0)}
	full := fullMount()
	for name, v := range map[string]struct {
		page string
		view view
	}{
		"overview":            {"overview", view{Title: "Overview", Who: &admin, Here: IndexPath, Data: overview{Server: &status, Mounts: []api.Mount{full.Mount}}}},
		"overview, no mounts": {"overview", view{Title: "Overview", Who: &admin, Here: IndexPath, Data: overview{Server: &status}}},
		"overview, source":    {"overview", view{Title: "Overview", Who: &source, Here: IndexPath, Data: overview{Mounts: []api.Mount{full.Mount}}}},
		"mount":               {"mount", view{Title: "Mount /live", Who: &admin, Refresh: true, Data: mountPage{Mount: full.Mount, Listeners: full.Listeners, Admin: true, Destinations: []string{"/backup"}, ArtMaxBytes: 1 << 20}}},
		"mount, notice":       {"mount", view{Title: "Mount /live", Who: &source, Flash: &flash{Error: true, Text: "No.", Items: []string{"a", "b"}}, Data: full}},
		"confirm":             {"confirm", view{Title: "Disconnect listener 7?", Who: &admin, Data: confirmation{Detail: "x", Action: KickPath + "?mount=/live", Fields: map[string]string{"id": "7"}, Button: "Disconnect listener 7", Back: "/admin/"}}},
		"mount, empty":        {"mount", view{Title: "Mount /other", Who: &admin, Data: mountPage{Mount: api.Mount{Path: "/other"}}}},
		"sign-in":             {"signin", view{Title: "Sign in", Data: signInForm{Next: IndexPath}}},
		"sign-in failed":      {"signin", view{Title: "Sign-in failed", Data: signInForm{Next: IndexPath, Error: "Wrong.", User: "x"}}},
		"problem":             {"problem", view{Title: "No such mount", Who: &admin, Data: "There is no mount at /x."}},
	} {
		checkAccessible(t, name, renderPage(t, v.page, v.view))
	}
}

func TestFormatting(t *testing.T) {
	for seconds, want := range map[int64]string{
		0: "0 seconds", -5: "0 seconds", 1: "1 second", 59: "59 seconds", 60: "1 minute", 61: "1 minute, 1 second",
		3600: "1 hour", 3661: "1 hour, 1 minute", 90061: "1 day, 1 hour", 86400 + 59: "1 day", 2*86400 + 7200: "2 days, 2 hours",
	} {
		if got := duration(seconds); got != want {
			t.Errorf("duration(%d) = %q, want %q", seconds, got, want)
		}
	}
	for n, want := range map[int64]string{0: "0 bytes", 1: "1 byte", 999: "999 bytes", 1000: "1.0 kB", 1_500_000: "1.5 MB", 2_000_000_000: "2.0 GB", 5e15: "5000.0 TB"} {
		if got := byteSize(n); got != want {
			t.Errorf("byteSize(%d) = %q, want %q", n, got, want)
		}
	}
	if got := listenerCount(3, 0); got != "3, no limit" {
		t.Errorf("listenerCount(3, 0) = %q", got)
	}
	if got := escapeQuery("/a b/c&d"); got != "/a+b/c%26d" {
		t.Errorf("escapeQuery = %q", got)
	}
	got := fields(map[string]string{"song": "s", "artwork_url": "u", "record_label": "L", "artist": "A"})
	if len(got) != 2 || got[0] != (field{"Artist", "A"}) || got[1] != (field{"Record label", "L"}) {
		t.Errorf("fields = %+v", got)
	}
}
