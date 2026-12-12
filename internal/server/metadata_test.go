// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/observe/observetest"
)

// TestMountMetadataRoutes checks that a mount's metadata and cover art
// endpoints are served at the mount's path, without credentials, and
// that a mount that does not exist gives 404.
func TestMountMetadataRoutes(t *testing.T) {
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr := freeAddr(t)
	s, _ := reloadable(t, &logs, fmt.Sprintf("%q", addr), "\n[[mount]]\npath = \"/radio/main\"\n")
	_, done := start(ctx, t, s)
	for _, c := range []struct {
		path   string
		status int
		body   string
	}{
		{"/radio/main/metadata", http.StatusOK, `"metadata": ""`},
		{"/radio/main/metadata-history", http.StatusOK, "[]"},
		{"/radio/main/song-log", http.StatusOK, `"songs": []`},
		{"/nowhere/metadata", http.StatusNotFound, "There is no mount at /nowhere."},
		{"/art/radio/main/" + strings.Repeat("0", 64) + ".jpg", http.StatusNotFound, "The mount /radio/main has no cover art named"},
		{"/art/nowhere/cover.jpg", http.StatusNotFound, "There is no mount at /nowhere."},
	} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+c.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close() // Test cleanup.
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != c.status || !strings.Contains(string(body), c.body) {
			t.Errorf("GET %s: %d %s, want %d with %q", c.path, resp.StatusCode, body, c.status, c.body)
		}
	}
	// An open metadata event stream gets its first event and does not
	// hold up shutdown.
	streamCtx, stopStream := context.WithCancel(context.Background())
	defer stopStream()
	req, err := http.NewRequestWithContext(streamCtx, http.MethodGet, "http://"+addr+"/radio/main/metadata", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() //nolint:errcheck // Test cleanup.
	first, err := bufio.NewReader(resp.Body).ReadString('\n')
	if err != nil || first != "data: {\"metadata\":\"\",\"metadata_ext\":{}}\n" {
		t.Errorf("the event stream starts with %q, %v", first, err)
	}
	started := time.Now()
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Run returned %v after the context ended", err)
	}
	if took := time.Since(started); took > 5*time.Second || strings.Contains(logs.String(), "SW-SHUTDOWN-TIMEOUT") {
		t.Errorf("shutting down with an open event stream took %s:\n%s", took, logs.String())
	}
}
