// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/xogium/skywave/internal/observe/observetest"
)

// eventSink is an event webhook that records the JSON events it
// receives.
type eventSink struct {
	*httptest.Server
	mu     sync.Mutex
	events []map[string]string
}

func newEventSink(t *testing.T) *eventSink {
	t.Helper()
	k := &eventSink{}
	k.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var e map[string]string
		body, err := io.ReadAll(r.Body)
		if err == nil {
			err = json.Unmarshal(body, &e)
		}
		if err != nil {
			t.Errorf("the event webhook received a body that is not a JSON event: %v: %q", err, body)
		}
		k.mu.Lock()
		k.events = append(k.events, e)
		k.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(k.Close)
	return k
}

func (k *eventSink) received() []map[string]string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]map[string]string(nil), k.events...)
}

func TestReloadEvents(t *testing.T) {
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sink := newEventSink(t)
	a := fmt.Sprintf("%q", freeAddr(t))
	s, path := reloadable(t, &logs, a, "")
	_, done := start(ctx, t, s)

	// The webhook added by a reload receives that reload's event.
	writeTOML(t, path, a, fmt.Sprintf("[[event_webhook]]\nurl = %q\nevents = [\"reload_applied\", \"reload_rejected\"]", sink.URL+"/events"))
	if _, err := s.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("[server]\nlisten = []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Reload(ctx); err == nil {
		t.Fatal("a reload of an invalid file was accepted")
	}

	// Run sends the events still queued before it returns.
	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v", err)
	}
	got := sink.received()
	if len(got) != 2 {
		t.Fatalf("the webhook received %d events, want 2: %v", len(got), got)
	}
	if got[0]["event"] != "reload_applied" || got[0]["message"] != "The configuration was reloaded." {
		t.Errorf("the first event is %v", got[0])
	}
	if got[1]["event"] != "reload_rejected" || !strings.Contains(got[1]["problems"], "listen") {
		t.Errorf("the second event is %v", got[1])
	}
}
