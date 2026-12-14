// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/observe/observetest"
)

// TestLogFlood checks that a client without a password cannot write
// more than a few lines a minute to the log, whatever it asks for.
func TestLogFlood(t *testing.T) {
	var logs observetest.Logs
	addr := freeAddr(t)
	_, path := reloadable(t, &observetest.Logs{}, fmt.Sprintf("%q", addr), "\n[[mount]]\npath = \"/live\"\n")
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(observe.NewThrottleHandler(observe.NewLogger(&logs, observe.Options{}).Handler())) // As skywave serve.
	s, err := New(cfg, log, Options{ConfigPath: path})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	_, done := start(ctx, t, s)
	for _, tt := range []struct{ method, path, id string }{
		{http.MethodGet, "/admin.cgi", "SW-METADATA-REFUSED"},
		{http.MethodGet, "/admin/metadata", "SW-METADATA-REFUSED"},
		{http.MethodPost, "/nowhere/metadata", "SW-METADATA-REFUSED"},
		{http.MethodPost, "/live/metadata", "SW-METADATA-AUTH-FAILED"},
		{http.MethodGet, "/api/v1/status", "SW-ADMIN-DISABLED"},
		{http.MethodPut, "/live", "SW-SOURCE-AUTH-FAILED"},
	} {
		for range 4 * observe.ThrottleLines {
			req, err := http.NewRequestWithContext(ctx, tt.method, "http://"+addr+tt.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close() // Only the log matters.
		}
		if n := strings.Count(logs.String(), tt.id); n != observe.ThrottleLines {
			t.Errorf("%d requests of %s %s logged %s %d times, want %d", 4*observe.ThrottleLines, tt.method, tt.path, tt.id, n, observe.ThrottleLines)
		}
	}
	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v", err)
	}
}
