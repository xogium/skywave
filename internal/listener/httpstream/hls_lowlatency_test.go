// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package httpstream

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/eventually"
	"github.com/xogium/skywave/internal/hls/hlstest"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/stream"
)

// newLowLatencyHarness serves a mount of one-second segments in parts of
// at most 250 ms: ten AAC frames each, five parts to a segment of 43.
func newLowLatencyHarness(t *testing.T) *hlsHarness {
	t.Helper()
	return newHLSHarness(t, 100, func(mc *config.Mount) {
		mc.HLSPart = config.Duration(250 * time.Millisecond)
	})
}

// writeFrames writes n AAC frames to src.
func writeFrames(src *mount.Source, n int) {
	for i := range n {
		src.WriteMedia(adts(byte(i)), true, stream.Media{Samples: 1024, Rate: 44100})
	}
}

// pending is a request that may still be waiting for its answer.
type pending chan response

// start requests rawURL, relative to the harness's server, in the
// background.
func (h *hlsHarness) start(t *testing.T, rawURL string) pending {
	t.Helper()
	u, err := url.Parse(h.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	u, err = u.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, u.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	p := make(pending, 1)
	go func() {
		resp, err := h.srv.Client().Do(req)
		if err != nil {
			p <- response{status: -1, body: []byte(err.Error())}
			return
		}
		body, err := io.ReadAll(resp.Body)
		if cerr := resp.Body.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			body = []byte(err.Error())
		}
		p <- response{status: resp.StatusCode, header: resp.Header, body: body}
	}()
	return p
}

// waiting fails t if p was answered within a short while.
func (p pending) waiting(t *testing.T, what string) {
	t.Helper()
	select {
	case r := <-p:
		t.Fatalf("%s was answered %d before it could be: %s", what, r.status, r.body)
	case <-time.After(100 * time.Millisecond):
	}
}

// answer returns p's answer, failing t if it takes over five seconds.
func (p pending) answer(t *testing.T, what string) response {
	t.Helper()
	select {
	case r := <-p:
		return r
	case <-time.After(5 * time.Second):
		t.Fatalf("%s is still waiting", what)
		return response{}
	}
}

func TestLowLatencyParts(t *testing.T) {
	h := newLowLatencyHarness(t)
	src := writeSegments(t, h.mount, 3)
	writeFrames(src, 24)
	variant := h.open(t)
	r := h.get(t, http.MethodGet, variant)
	if r.status != http.StatusOK || r.header.Get("Cache-Control") != "max-age=1" {
		t.Fatalf("media playlist: %d %v", r.status, r.header)
	}
	m := hlstest.CheckMedia(t, r.body)
	if !m.CanBlock || m.PartTarget != 0.25 || m.PartHoldBack != 0.75 {
		t.Errorf("playlist %+v", m)
	}
	// The segment being cut holds 26 frames: two parts and six frames.
	snap := h.mount.HLS()
	if len(snap.Current) != 2 || m.Hint != fmt.Sprintf("../hls/live/%d.2.aac", snap.Next) {
		t.Fatalf("%d current parts and the hint %q:\n%s", len(snap.Current), m.Hint, r.body)
	}
	for _, p := range m.Parts {
		got := h.get(t, http.MethodGet, "/live/"+p.URI)
		want := snap.Part(p.Seq, p.Index)
		if got.status != http.StatusOK || want == nil || !bytes.Equal(got.body, slices.Concat(want.Head, want.Body)) || got.header.Get("Content-Type") != "audio/aac" {
			t.Errorf("part %s: %d %v", p.URI, got.status, got.header)
		}
		hlstest.Timestamp(t, got.body)
	}
	// A part after the hinted one, of another format, or not a number,
	// does not exist and is not waited for.
	for _, name := range []string{
		fmt.Sprintf("%d.3.aac", snap.Next),
		fmt.Sprintf("%d.0.mp3", snap.Next),
		fmt.Sprintf("%d.x.aac", snap.Next),
		fmt.Sprintf("%d.-1.aac", snap.Next),
		fmt.Sprintf("%d.0.aac", snap.Next+1),
	} {
		if got := h.get(t, http.MethodGet, "/hls/live/"+name); got.status != http.StatusNotFound {
			t.Errorf("%s answered %d, want 404", name, got.status)
		}
	}
}

func TestLowLatencyHintedPart(t *testing.T) {
	h := newLowLatencyHarness(t)
	src := writeSegments(t, h.mount, 2)
	variant := h.open(t)
	m := hlstest.CheckMedia(t, h.get(t, http.MethodGet, variant).body)
	p := h.start(t, "/live/"+m.Hint)
	p.waiting(t, "the hinted part")
	writeFrames(src, 10)
	r := p.answer(t, "the hinted part")
	snap := h.mount.HLS()
	if r.status != http.StatusOK || len(snap.Current) != 1 || !bytes.Equal(r.body, slices.Concat(snap.Current[0].Head, snap.Current[0].Body)) {
		t.Fatalf("the hinted part answered %d with %d bytes", r.status, len(r.body))
	}
	// A hinted part that the end of the stream withdraws is not found.
	m = hlstest.CheckMedia(t, h.get(t, http.MethodGet, variant).body)
	p = h.start(t, "/live/"+m.Hint)
	p.waiting(t, "the hinted part")
	src.Close()
	if r := p.answer(t, "the withdrawn part"); r.status != http.StatusNotFound {
		t.Errorf("a part withdrawn when the stream ended answered %d, want 404", r.status)
	}
}

func TestLowLatencyBlockingReload(t *testing.T) {
	h := newLowLatencyHarness(t)
	src := writeSegments(t, h.mount, 2)
	writeFrames(src, 10)
	variant := h.open(t)
	snap := h.mount.HLS()
	next := snap.Next
	// What the playlist holds already is answered at once.
	r := h.get(t, http.MethodGet, fmt.Sprintf("%s&_HLS_msn=%d&_HLS_part=0", variant, next))
	if r.status != http.StatusOK || r.header.Get("Cache-Control") != "max-age=6" {
		t.Errorf("a reload for a part the playlist holds: %d %v", r.status, r.header)
	}
	hlstest.CheckMedia(t, r.body)
	// The next part is waited for.
	p := h.start(t, fmt.Sprintf("%s&_HLS_msn=%d&_HLS_part=1", variant, next))
	p.waiting(t, "a reload for the next part")
	writeFrames(src, 10)
	r = p.answer(t, "a reload for the next part")
	m := hlstest.CheckMedia(t, r.body)
	if r.status != http.StatusOK || len(m.Parts) == 0 || m.Parts[len(m.Parts)-1].URI != fmt.Sprintf("../hls/live/%d.1.aac", next) {
		t.Errorf("a reload for the next part answered %d:\n%s", r.status, r.body)
	}
	// _HLS_msn alone waits for the whole segment.
	p = h.start(t, fmt.Sprintf("%s&_HLS_msn=%d", variant, next))
	p.waiting(t, "a reload for the next segment")
	writeFrames(src, 24)
	r = p.answer(t, "a reload for the next segment")
	m = hlstest.CheckMedia(t, r.body)
	if r.status != http.StatusOK || m.Segments[len(m.Segments)-1].Seq != next {
		t.Errorf("a reload for segment %d answered %d:\n%s", next, r.status, r.body)
	}
}

func TestLowLatencyBadDirectives(t *testing.T) {
	h := newLowLatencyHarness(t)
	src := writeSegments(t, h.mount, 2)
	writeFrames(src, 10)
	variant := h.open(t)
	next := h.mount.HLS().Next
	for _, q := range []string{
		"_HLS_part=1",
		"_HLS_msn=x",
		"_HLS_msn=-1",
		"_HLS_msn=1&_HLS_part=x",
		fmt.Sprintf("_HLS_msn=%d", next+3),
		// One part is cut, so the advance part limit of three seconds of
		// 250 ms parts allows index 12, not 13.
		fmt.Sprintf("_HLS_msn=%d&_HLS_part=13", next),
	} {
		r := h.get(t, http.MethodGet, variant+"&"+q)
		if r.status != http.StatusBadRequest || r.header.Get("Cache-Control") != "no-store" {
			t.Errorf("%s answered %d %v, want 400", q, r.status, r.header)
		}
	}
}

func TestLowLatencyReloadTimesOut(t *testing.T) {
	h := newLowLatencyHarness(t)
	writeSegments(t, h.mount, 2)
	variant := h.open(t)
	start := time.Now()
	r := h.get(t, http.MethodGet, fmt.Sprintf("%s&_HLS_msn=%d", variant, h.mount.HLS().Next+1))
	// Three target durations of one second.
	if took := time.Since(start); r.status != http.StatusServiceUnavailable || took < 3*time.Second {
		t.Errorf("a reload no audio answers was answered %d after %v, want 503 after 3 s", r.status, took)
	}
}

// TestLowLatencyResumeNotCached checks that a blocking reload that resumes
// an ended session, which is answered at once, is not kept by caches as
// if it held the segment asked for.
func TestLowLatencyResumeNotCached(t *testing.T) {
	h := newLowLatencyHarness(t)
	writeSegments(t, h.mount, 4)
	variant := h.open(t)
	next := h.mount.HLS().Next
	for msn, want := range map[uint64]string{next + 1: "max-age=1", next - 1: "max-age=6"} {
		h.handler.sweep(time.Now().Add(time.Minute))
		eventually.True(t, 5*time.Second, "the session ended", func() bool { return h.handler.Sessions() == 0 })
		r := h.get(t, http.MethodGet, fmt.Sprintf("%s&_HLS_msn=%d", variant, msn))
		if got := r.header.Get("Cache-Control"); r.status != http.StatusOK || got != want {
			t.Errorf("resuming with segment %d, when the next is %d, answered %d with Cache-Control %q, want %q", msn, next, r.status, got, want)
		}
	}
}

// TestLowLatencyWaitOutlastsWriteTimeout checks that requests that wait
// for longer than the server's own write timeout are answered, over
// HTTP/2 too, where that timeout resets a stream that writes nothing.
func TestLowLatencyWaitOutlastsWriteTimeout(t *testing.T) {
	h := newLowLatencyHarness(t)
	src := writeSegments(t, h.mount, 3)
	variant := h.open(t)
	for _, h2 := range []bool{false, true} {
		srv := httptest.NewUnstartedServer(h.srv.Config.Handler)
		srv.Config.WriteTimeout = 200 * time.Millisecond
		srv.EnableHTTP2 = h2
		srv.StartTLS()
		other := &hlsHarness{handler: h.handler, mount: h.mount, srv: srv, logs: h.logs}
		snap := h.mount.HLS()
		waits := map[string]pending{
			"the reload": other.start(t, fmt.Sprintf("%s&_HLS_msn=%d", variant, snap.Next)),
			"the part":   other.start(t, fmt.Sprintf("/hls/live/%d.%d.aac", snap.Next, len(snap.Current))),
		}
		time.Sleep(500 * time.Millisecond)
		writeFrames(src, 50)
		for what, p := range waits {
			if r := p.answer(t, what); r.status != http.StatusOK {
				t.Errorf("HTTP/2 %v: %s answered %d: %s", h2, what, r.status, r.body)
			}
		}
		srv.Close()
	}
}

func TestLowLatencyOff(t *testing.T) {
	h := newHLSHarness(t, 100, func(mc *config.Mount) { mc.HLSPart = 0 })
	writeSegments(t, h.mount, 3)
	variant := h.open(t)
	r := h.get(t, http.MethodGet, variant+"&_HLS_msn=99999999999&_HLS_part=5")
	if r.status != http.StatusOK || strings.Contains(string(r.body), "PART") || r.header.Get("Cache-Control") != "max-age=1" {
		t.Errorf("a mount without parts answered a reload with directives %d %v:\n%s", r.status, r.header, r.body)
	}
}

// TestLowLatencyPlayerGoesAway checks that the server stops waiting for a
// playlist or a part when the player closes its connection, rather than
// after three target durations, here 6 seconds.
func TestLowLatencyPlayerGoesAway(t *testing.T) {
	h := newLowLatencyHarness(t)
	writeSegments(t, h.mount, 2)
	variant := h.open(t)
	snap := h.mount.HLS()
	for what, rawURL := range map[string]string{
		"a reload": fmt.Sprintf("%s&_HLS_msn=%d", variant, snap.Next),
		"a part":   fmt.Sprintf("/hls/live/%d.%d.aac", snap.Next, len(snap.Current)),
	} {
		ctx, cancel := context.WithCancel(t.Context())
		r := httptest.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		r.RemoteAddr = "127.0.0.1:5000"
		done := make(chan struct{})
		go func() {
			defer close(done)
			h.srv.Config.Handler.ServeHTTP(httptest.NewRecorder(), r)
		}()
		select {
		case <-done:
			t.Errorf("%s did not wait", what)
		case <-time.After(100 * time.Millisecond):
		}
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Errorf("the server still waits for %s after the player went away", what)
		}
	}
}

// FuzzDirectives checks that the parsers of part names and delivery
// directives, which come from requests, do not panic, and that what
// they accept reads back the same.
func FuzzDirectives(f *testing.F) {
	f.Add("1765000000.3.aac", "_HLS_msn=1765000000&_HLS_part=3")
	f.Add("1.mp4", "_HLS_msn=1")
	f.Add("1..aac", "_HLS_part=2")
	f.Add("1.65536.aac", "_HLS_msn=18446744073709551616")
	f.Add("1.2.3.aac", "_HLS_msn=1&_HLS_msn=2&_HLS_part=-1")
	f.Fuzz(func(t *testing.T, name, query string) {
		if seq, index, ext, ok := parseSegmentName(name); ok {
			back := fmt.Sprintf("%d.%s", seq, ext)
			if index >= 0 {
				back = fmt.Sprintf("%d.%d.%s", seq, index, ext)
			}
			if index > 65535 || (back != name && !strings.ContainsAny(name, "+0")) {
				t.Fatalf("%q parsed as %d, %d, %q", name, seq, index, ext)
			}
		}
		q, err := url.ParseQuery(query)
		if err != nil {
			return
		}
		msn, part, ok, msg := parseDirectives(q)
		if ok && (msg != "" || part < -1 || part > 65535) || (!ok && (msn != 0 || part != 0)) {
			t.Fatalf("%q parsed as %d, %d, %v, %q", query, msn, part, ok, msg)
		}
	})
}
