// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package observe

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

// lockedBuffer is a bytes.Buffer safe for concurrent use, for log output.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// request is one request an event webhook received.
type request struct {
	header http.Header
	body   string
}

// hookServer records requests and answers each with the next status in
// statuses, then with 204.
type hookServer struct {
	*httptest.Server
	mu       sync.Mutex
	got      []request
	statuses []int
}

func newHookServer(t *testing.T, statuses ...int) *hookServer {
	t.Helper()
	h := &hookServer{statuses: statuses}
	h.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("the request body could not be read: %v", err)
		}
		h.mu.Lock()
		h.got = append(h.got, request{header: r.Header.Clone(), body: string(body)})
		status := http.StatusNoContent
		if len(h.statuses) > 0 {
			status, h.statuses = h.statuses[0], h.statuses[1:]
		}
		h.mu.Unlock()
		w.WriteHeader(status)
	}))
	t.Cleanup(h.Close)
	return h
}

func (h *hookServer) requests() []request {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]request(nil), h.got...)
}

// startNotifier starts n until the test ends.
func startNotifier(t *testing.T, n *Notifier) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	n.Start(ctx)
	t.Cleanup(func() {
		cancel()
		n.Wait()
	})
}

func flush(t *testing.T, n *Notifier) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	n.Flush(ctx)
	if ctx.Err() != nil {
		t.Fatal("the notifier did not finish sending within 5 seconds")
	}
}

// decode returns the JSON object of strings in body.
func decode(t *testing.T, body string) map[string]string {
	t.Helper()
	var m map[string]string
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("the body is not a JSON object of strings: %v: %q", err, body)
	}
	return m
}

func newTestNotifier(log io.Writer) *Notifier {
	n := NewNotifier(slog.New(slog.NewTextHandler(log, nil)), nil)
	n.retry = time.Millisecond
	return n
}

func TestNotifierDelivers(t *testing.T) {
	all := newHookServer(t)
	some := newHookServer(t)
	n := newTestNotifier(io.Discard)
	n.Set([]WebhookTarget{
		{URL: all.URL + "/all", Headers: map[string]string{"Authorization": "Bearer example"}},
		{URL: some.URL + "/some", Events: []string{EventSourceEnded}},
	})
	startNotifier(t, n)
	when := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	for i := range 5 {
		n.Emit(Event{Name: EventSourceConnected, Time: when, Mount: "/" + strconv.Itoa(i), Message: "A source connected."})
	}
	n.Emit(Event{Name: EventSourceEnded, Time: when, Mount: "/live", Fields: []Field{{"reason", "timeout"}}})
	flush(t, n)

	got := all.requests()
	if len(got) != 6 {
		t.Fatalf("the webhook for every event received %d requests, want 6", len(got))
	}
	for i, r := range got[:5] {
		var m map[string]string
		if err := json.Unmarshal([]byte(r.body), &m); err != nil {
			t.Fatalf("request %d is not JSON: %v: %q", i, err, r.body)
		}
		if m["mount"] != "/"+strconv.Itoa(i) {
			t.Errorf("request %d is for mount %q; events were not sent in order", i, m["mount"])
		}
		if m["event"] != EventSourceConnected || m["time"] != "2026-03-01T12:00:00Z" || m["message"] != "A source connected." {
			t.Errorf("request %d has the wrong values: %v", i, m)
		}
		if ct := r.header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("request %d has Content-Type %q", i, ct)
		}
		if a := r.header.Get("Authorization"); a != "Bearer example" {
			t.Errorf("request %d has Authorization %q", i, a)
		}
	}

	got = some.requests()
	if len(got) != 1 {
		t.Fatalf("the webhook for source_ended received %d requests, want 1", len(got))
	}
	if m := decode(t, got[0].body); m["mount"] != "/live" || m["reason"] != "timeout" {
		t.Errorf("the body is %q", got[0].body)
	}
	if ct := got[0].header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("the Content-Type is %q", ct)
	}
}

func TestNotifierRetries(t *testing.T) {
	h := newHookServer(t, http.StatusInternalServerError, http.StatusBadGateway)
	var log lockedBuffer
	n := newTestNotifier(&log)
	n.Set([]WebhookTarget{{URL: h.URL}})
	startNotifier(t, n)
	n.Emit(Event{Name: EventReloadApplied})
	flush(t, n)
	if got := len(h.requests()); got != 3 {
		t.Errorf("the webhook received %d requests, want 3", got)
	}
	if strings.Contains(log.String(), "SW-EVENT-WEBHOOK-FAILED") {
		t.Errorf("a delivery that succeeded on its last attempt was logged as failed: %s", log.String())
	}
}

// TestNotifierOutlastsAnOutage checks that an event is tried for its
// whole lifetime, that the warning about a failing webhook is logged once
// for an outage, and that the events that waited behind it arrive too.
func TestNotifierOutlastsAnOutage(t *testing.T) {
	h := newHookServer(t, 503, 503, 429, 408, 500, 502, 503, 504)
	var log lockedBuffer
	n := newTestNotifier(&log)
	n.Set([]WebhookTarget{{URL: h.URL}})
	startNotifier(t, n)
	n.Emit(Event{Name: EventReloadApplied})
	n.Emit(Event{Name: EventSourceConnected})
	flush(t, n)
	if got := len(h.requests()); got != 10 {
		t.Errorf("the webhook received %d requests, want 9 for the first event and 1 for the second", got)
	}
	out := log.String()
	if strings.Count(out, "SW-EVENT-WEBHOOK-RETRYING") != 1 || !strings.Contains(out, "accepts events again") || strings.Contains(out, "SW-EVENT-WEBHOOK-FAILED") {
		t.Errorf("the outage was not logged as one that ended: %s", out)
	}
	checkEventCounts(t, n, 2, 0, 0)
}

// TestNotifierGivesUp checks that an event is given up once its lifetime
// has passed, and that one that waited longer for its turn is still sent
// once.
func TestNotifierGivesUp(t *testing.T) {
	h := newHookServer(t, 500)
	var log lockedBuffer
	n := newTestNotifier(&log)
	n.lifetime = 0
	n.Set([]WebhookTarget{{URL: h.URL + "/secret-token?key=secret-token"}})
	n.Emit(Event{Name: EventReloadApplied})
	n.Emit(Event{Name: EventReloadRejected})
	startNotifier(t, n)
	flush(t, n)
	if got := len(h.requests()); got != 2 {
		t.Errorf("the webhook received %d requests, want one for each event", got)
	}
	out := log.String()
	if strings.Count(out, "SW-EVENT-WEBHOOK-FAILED") != 1 || !strings.Contains(out, "status 500") {
		t.Errorf("the failure was not logged once with its status: %s", out)
	}
	if strings.Contains(out, "secret-token") {
		t.Errorf("the log shows the webhook URL: %s", out)
	}
	checkEventCounts(t, n, 1, 1, 0)
}

// TestNotifierGivesUpRefusedEvents checks that an event a webhook refuses
// for good is not tried again.
func TestNotifierGivesUpRefusedEvents(t *testing.T) {
	statuses := []int{301, 400, 401, 404, 410}
	h := newHookServer(t, statuses...)
	var log lockedBuffer
	n := newTestNotifier(&log)
	n.Set([]WebhookTarget{{URL: h.URL}})
	startNotifier(t, n)
	for range statuses {
		n.Emit(Event{Name: EventReloadApplied})
	}
	flush(t, n)
	if got := len(h.requests()); got != len(statuses) {
		t.Errorf("the webhook received %d requests, want one for each of the %d events", got, len(statuses))
	}
	if got := strings.Count(log.String(), "SW-EVENT-WEBHOOK-FAILED"); got != len(statuses) {
		t.Errorf("%d events were logged as given up, want %d: %s", got, len(statuses), log.String())
	}
	checkEventCounts(t, n, 0, len(statuses), 0)
}

// TestNotifierFlushHurries checks that Flush does not leave an event
// waiting for a retry that is far away.
func TestNotifierFlushHurries(t *testing.T) {
	n := newTestNotifier(io.Discard)
	done := make(chan bool)
	go func() { done <- n.pause(t.Context(), time.Hour) }()
	n.Flush(t.Context())
	select {
	case ok := <-done:
		if !ok {
			t.Error("the wait ended as if the notifier had stopped")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Flush did not shorten the wait before a retry")
	}
}

func TestNotifierUnreachableHidesURL(t *testing.T) {
	var log lockedBuffer
	n := newTestNotifier(&log)
	n.lifetime = 20 * time.Millisecond
	// Port 1 on the loopback address refuses connections.
	n.Set([]WebhookTarget{{URL: "http://127.0.0.1:1/secret-token"}})
	startNotifier(t, n)
	n.Emit(Event{Name: EventReloadApplied})
	flush(t, n)
	out := log.String()
	if !strings.Contains(out, "SW-EVENT-WEBHOOK-FAILED") {
		t.Errorf("the failure was not logged: %s", out)
	}
	if strings.Contains(out, "secret-token") {
		t.Errorf("the log shows the webhook URL: %s", out)
	}
	checkEventCounts(t, n, 0, 1, 0)
}

// checkEventCounts checks the metrics of the events n was given.
func checkEventCounts(t *testing.T, n *Notifier, sent, failed, dropped int) {
	t.Helper()
	var b bytes.Buffer
	n.Write(NewMetricWriter(&b))
	for result, want := range map[string]int{"sent": sent, "failed": failed, "dropped": dropped} {
		if line := fmt.Sprintf("skywave_event_webhook_events_total{result=%q} %d\n", result, want); !strings.Contains(b.String(), line) {
			t.Errorf("the metrics lack %q:\n%s", line, b.String())
		}
	}
}

func TestNotifierDropsOldest(t *testing.T) {
	h := newHookServer(t)
	var log lockedBuffer
	n := newTestNotifier(&log)
	n.Set([]WebhookTarget{{URL: h.URL}})
	for i := range EventQueue + 5 {
		n.Emit(Event{Name: EventSourceConnected, Mount: strconv.Itoa(i)})
	}
	startNotifier(t, n)
	flush(t, n)
	got := h.requests()
	if len(got) != EventQueue {
		t.Fatalf("the webhook received %d requests, want %d", len(got), EventQueue)
	}
	first, last := decode(t, got[0].body)["mount"], decode(t, got[len(got)-1].body)["mount"]
	if first != "5" || last != strconv.Itoa(EventQueue+4) {
		t.Errorf("the webhook received mounts %s to %s, want the newest events, 5 to %d", first, last, EventQueue+4)
	}
	if out := log.String(); !strings.Contains(out, "SW-EVENT-DROPPED") || !strings.Contains(out, "dropped=5") {
		t.Errorf("the dropped events were not logged: %s", out)
	}
	checkEventCounts(t, n, EventQueue, 0, 5)
}

func TestNotifierSetKeepsQueues(t *testing.T) {
	n := newTestNotifier(io.Discard)
	a := WebhookTarget{URL: "http://192.0.2.1/a"}
	b := WebhookTarget{URL: "http://192.0.2.1/b"}
	n.Set([]WebhookTarget{a})
	n.Emit(Event{Name: EventReloadApplied})
	kept := n.targets[0]
	n.Set([]WebhookTarget{b, a})
	if n.targets[1] != kept {
		t.Fatal("an unchanged webhook lost its queue when another was added")
	}
	if kept.index.Load() != 2 || n.targets[0].index.Load() != 1 {
		t.Errorf("the webhooks are numbered %d and %d, want 1 and 2", n.targets[0].index.Load(), kept.index.Load())
	}
	if len(kept.queue) != 1 || len(n.targets[0].queue) != 0 {
		t.Errorf("the queues hold %d and %d events, want 0 and 1", len(n.targets[0].queue), len(kept.queue))
	}
	a.Headers = map[string]string{"X-Example": "1"}
	n.Set([]WebhookTarget{a})
	if n.targets[0] == kept || len(n.targets[0].queue) != 0 {
		t.Error("a changed webhook kept the old queue")
	}
}

// TestNotifierSetWhileDelivering checks that a reload can renumber a
// webhook while its goroutine logs deliveries; run it with -race.
func TestNotifierSetWhileDelivering(t *testing.T) {
	h := newHookServer(t)
	n := NewNotifier(slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelDebug})), nil)
	n.retry = time.Millisecond
	a := WebhookTarget{URL: h.URL + "/a"}
	b := WebhookTarget{URL: h.URL + "/b"}
	n.Set([]WebhookTarget{a})
	startNotifier(t, n)
	for i := range 50 {
		n.Emit(Event{Name: EventReloadApplied})
		if i%2 == 0 {
			n.Set([]WebhookTarget{b, a})
		} else {
			n.Set([]WebhookTarget{a})
		}
	}
	flush(t, n)
	if len(h.requests()) == 0 {
		t.Error("the webhook received no event")
	}
}

func TestNotifierSetStopsRemoved(t *testing.T) {
	n := newTestNotifier(io.Discard)
	n.Set([]WebhookTarget{{URL: "http://192.0.2.1/a"}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n.Start(ctx)
	n.Set(nil)
	done := make(chan struct{})
	go func() {
		n.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the goroutine of a removed webhook did not stop")
	}
}

func TestEventJSON(t *testing.T) {
	e := Event{
		Name: EventSourceEnded, Time: time.Date(2026, 3, 1, 12, 0, 0, 5, time.UTC), Mount: "/live",
		Message: "Quote \" backslash \\ newline \n bad \xff <&>.", Fields: []Field{{"reason", "timeout"}, {"fallback", "fallback"}},
	}
	b, err := eventJSON(e)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]string
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("the event is not JSON: %v: %s", err, b)
	}
	if m["message"] != "Quote \" backslash \\ newline \n bad � <&>." {
		t.Errorf("the message is %q", m["message"])
	}
	if m["time"] != "2026-03-01T12:00:00.000000005Z" || m["reason"] != "timeout" || m["fallback"] != "fallback" {
		t.Errorf("the values are %v", m)
	}
	if !bytes.Contains(b, []byte("<&>")) {
		t.Errorf("<, > and & were escaped: %s", b)
	}
	if !bytes.HasPrefix(b, []byte(`{"event":"source_ended","time":`)) {
		t.Errorf("the keys are not in order: %s", b)
	}
}

// FuzzEventJSON checks that eventJSON always writes valid JSON holding
// the values it was given.
func FuzzEventJSON(f *testing.F) {
	f.Add("/live")
	f.Add("a \"quoted\" message")
	f.Add("\x00\xff")
	f.Add("<script>&</script>")
	f.Fuzz(func(t *testing.T, value string) {
		e := Event{Name: EventSourceEnded, Mount: value, Message: value, Fields: []Field{{"reason", value}, {value, value}}}
		b, err := eventJSON(e)
		if err != nil {
			t.Fatalf("eventJSON failed for %q: %v", value, err)
		}
		var m map[string]string
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatalf("eventJSON wrote invalid JSON for %q: %v: %s", value, err, b)
		}
		if utf8.ValidString(value) && m["mount"] != value {
			t.Fatalf("eventJSON wrote mount %q for %q", m["mount"], value)
		}
	})
}
