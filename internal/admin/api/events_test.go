// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"hash/fnv"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/stream"
)

func TestWantsEvents(t *testing.T) {
	for accept, want := range map[string]bool{
		"text/event-stream":                         true,
		"application/json, text/event-stream;q=0.9": true,
		"TEXT/EVENT-STREAM":                         true,
		"application/json":                          false,
		"":                                          false,
		"text/event-streams":                        false,
	} {
		r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/live/metadata", nil)
		if accept != "" {
			r.Header.Set("Accept", accept)
		}
		if got := wantsEvents(r); got != want {
			t.Errorf("Accept %q: wantsEvents = %v, want %v", accept, got, want)
		}
	}
}

// sseClient reads a metadata event stream line by line.
type sseClient struct {
	t     *testing.T
	resp  *http.Response
	lines chan string
}

// openEvents opens the event stream of /live on srv, with lastID as
// Last-Event-ID unless it is empty.
func openEvents(t *testing.T, srv *httptest.Server, lastID string) *sseClient {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/live/metadata", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "text/event-stream")
	if lastID != "" {
		req.Header.Set("Last-Event-ID", lastID)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() }) // Test cleanup.
	c := &sseClient{t: t, resp: resp, lines: make(chan string, 64)}
	go func() {
		defer close(c.lines)
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			c.lines <- sc.Text()
		}
	}()
	return c
}

// next returns the next line, failing after two seconds.
func (c *sseClient) next() string {
	c.t.Helper()
	select {
	case line, ok := <-c.lines:
		if !ok {
			c.t.Fatal("the event stream ended")
		}
		return line
	case <-time.After(2 * time.Second):
		c.t.Fatal("timed out waiting for the event stream")
	}
	return ""
}

// event reads one event, skipping comments, and returns its data and id.
func (c *sseClient) event() (data, id string) {
	c.t.Helper()
	for {
		line := c.next()
		switch {
		case strings.HasPrefix(line, ":"):
			if c.next() != "" {
				c.t.Fatal("a comment was not followed by a blank line")
			}
		case strings.HasPrefix(line, "data: "):
			data = strings.TrimPrefix(line, "data: ")
			idLine := c.next()
			if !strings.HasPrefix(idLine, "id: ") || c.next() != "" {
				c.t.Fatalf("event %q is followed by %q, want an id and a blank line", data, idLine)
			}
			return data, strings.TrimPrefix(idLine, "id: ")
		default:
			c.t.Fatalf("unexpected line %q", line)
		}
	}
}

func TestMetadataEvents(t *testing.T) {
	f := newFixture(t, "admin-pw")
	src, err := f.reg.Lookup("/live").Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	frame := stream.Media{Samples: 1152, Rate: 44100}
	var fields meta.Fields
	if err := fields.Set("artist", "Example Artist"); err != nil {
		t.Fatal(err)
	}
	src.SetMetadata(meta.NewEntry("Example Artist - <One> & \"Two\"", &fields))
	src.WriteMedia([]byte("frame"), true, frame)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.svc.ServeMountMetadata(w, r, "/live", "metadata")
	}))
	// Registered before the clients' cleanups, so it runs after them,
	// once their streams have ended.
	t.Cleanup(srv.Close)

	c := openEvents(t, srv, "")
	for k, want := range map[string]string{
		"Content-Type":                "text/event-stream; charset=utf-8",
		"Cache-Control":               "no-cache, no-store",
		"Access-Control-Allow-Origin": "*",
	} {
		if got := c.resp.Header.Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	data, id := c.event()
	if want := `{"metadata":"Example Artist - <One> & \"Two\"","metadata_ext":{"artist":"Example Artist","song":"Example Artist - <One> & \"Two\""}}`; data != want {
		t.Errorf("first event = %s, want %s", data, want)
	}
	h := fnv.New64a()
	if _, err := h.Write([]byte(data)); err != nil {
		t.Fatal(err)
	}
	if id != strconv.FormatUint(h.Sum64(), 10) {
		t.Errorf("id %s is not the FNV-1a hash of the data", id)
	}

	// Setting the same metadata again sends nothing; a change sends it.
	src.SetMetadata(meta.NewBlock("Second"))
	src.WriteMedia([]byte("frame"), true, frame)
	data2, id2 := c.event()
	if data2 != `{"metadata":"Second","metadata_ext":{"song":"Second"}}` || id2 == id {
		t.Errorf("event after a change = %s, id %s", data2, id2)
	}

	// A client that already has the current metadata gets only changes.
	again := openEvents(t, srv, id2)
	src.SetMetadata(meta.NewBlock("Third"))
	src.WriteMedia([]byte("frame"), true, frame)
	if data, _ := again.event(); data != `{"metadata":"Third","metadata_ext":{"song":"Third"}}` {
		t.Errorf("first event with a current Last-Event-ID = %s, want the next change", data)
	}
	// One with an old id gets the current metadata first.
	old := openEvents(t, srv, id)
	if data, _ := old.event(); !strings.Contains(data, `"Third"`) {
		t.Errorf("first event with an old Last-Event-ID = %s, want the current metadata", data)
	}
	if data, _ := c.event(); !strings.Contains(data, `"Third"`) {
		t.Errorf("third event = %s, want the third change", data)
	}
}

func TestMetadataEventsKeepalive(t *testing.T) {
	saved := eventKeepalive
	eventKeepalive = 20 * time.Millisecond
	t.Cleanup(func() { eventKeepalive = saved })
	f := newFixture(t, "admin-pw")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.svc.ServeMountMetadata(w, r, "/live", "metadata")
	}))
	// Registered before the clients' cleanups, so it runs after them,
	// once their streams have ended.
	t.Cleanup(srv.Close)
	c := openEvents(t, srv, "")
	if data, _ := c.event(); data != `{"metadata":"","metadata_ext":{}}` {
		t.Errorf("event of a mount without a stream = %s", data)
	}
	if line := c.next(); line != ": keepalive" {
		t.Errorf("line after a quiet interval = %q, want a keepalive comment", line)
	}

	// The cap on streams is server.max_listeners.
	l, err := f.svc.Prepare(config.Admin{User: "admin", PasswordHash: f.svc.settings.Load().adminText}, 1, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	f.svc.Apply(l)
	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/live/metadata", nil)
	r.Header.Set("Accept", "text/event-stream")
	w := httptest.NewRecorder()
	f.svc.ServeMountMetadata(w, r, "/live", "metadata")
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("a stream past the cap got %d, want 503", w.Code)
	}

	// So is server.max_listeners_per_address, for each address group:
	// the open stream came from 127.0.0.1.
	l, err = f.svc.Prepare(config.Admin{User: "admin", PasswordHash: f.svc.settings.Load().adminText}, 100, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	f.svc.Apply(l)
	f.svc.SetMaxEventsPerAddress(1)
	r = httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/live/metadata", nil)
	r.Header.Set("Accept", "text/event-stream")
	r.RemoteAddr = "127.0.0.1:1"
	w = httptest.NewRecorder()
	f.svc.ServeMountMetadata(w, r, "/live", "metadata")
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "server.max_listeners_per_address") {
		t.Errorf("a second stream from one address got %d %q, want 503 naming the per-address limit", w.Code, w.Body.String())
	}
	if n := f.svc.eventsPerAddress.Count(netip.MustParseAddr("127.0.0.1")); n != 1 {
		t.Errorf("the address holds %d streams after a refusal, want 1", n)
	}
}

// TestMetadataEventsHTTP2Wait checks that a metadata event stream served
// over HTTP/2 outlives its write deadline while it waits for news: over
// HTTP/2 a deadline that passes resets the stream even while nothing is
// being written.
func TestMetadataEventsHTTP2Wait(t *testing.T) {
	savedKeepalive, savedTimeout := eventKeepalive, eventWriteTimeout
	eventKeepalive, eventWriteTimeout = 600*time.Millisecond, 200*time.Millisecond
	t.Cleanup(func() { eventKeepalive, eventWriteTimeout = savedKeepalive, savedTimeout })
	f := newFixture(t, "admin-pw")
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.svc.ServeMountMetadata(w, r, "/live", "metadata")
	}))
	var protocols http.Protocols
	protocols.SetUnencryptedHTTP2(true)
	srv.Config.Protocols = &protocols
	srv.Config.WriteTimeout = 400 * time.Millisecond
	srv.Start()
	// Registered before the client's cleanups, so it runs after them,
	// once its stream has ended.
	t.Cleanup(srv.Close)
	transport, ok := srv.Client().Transport.(*http.Transport)
	if !ok {
		t.Fatalf("the test server's client has a %T", srv.Client().Transport)
	}
	transport.Protocols = &protocols
	c := openEvents(t, srv, "")
	if c.resp.ProtoMajor != 2 {
		t.Fatalf("the stream was answered over %s, want HTTP/2", c.resp.Proto)
	}
	if data, _ := c.event(); data != `{"metadata":"","metadata_ext":{}}` {
		t.Errorf("event of a mount without a stream = %s", data)
	}
	// Each keepalive comes after more than the write deadline and the
	// server's write timeout, and ends with a blank line.
	for range 2 {
		if line := c.next(); line != ": keepalive" {
			t.Fatalf("line after a quiet interval = %q, want a keepalive comment", line)
		}
		if line := c.next(); line != "" {
			t.Fatalf("line after a keepalive comment = %q, want an empty line", line)
		}
	}
}

// TestEventFraming checks that metadata cannot break out of its
// Server-Sent Event: the data is one line of JSON, whatever line breaks
// the song or a field held, so no extra data, id or event line can be
// forged.
func TestEventFraming(t *testing.T) {
	var fields meta.Fields
	if err := fields.Set("album", "x\n\nevent: forged\rdata: y"); err != nil {
		t.Fatal(err)
	}
	data, id, err := event(meta.NewEntry("Song\r\n\r\nid: 1\ndata: forged", &fields))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.ContainsAny(data, "\r\n") {
		t.Errorf("the event data holds a line break: %q", data)
	}
	if _, err := strconv.ParseUint(id, 10, 64); err != nil {
		t.Errorf("the event id %q is not a number", id)
	}
	var decoded MountMetadata
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Errorf("the event data is not one JSON object: %v", err)
	}
}
