// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package httpstream

import (
	"bufio"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/observe"
)

// TestHTTP2ListenerWaits checks that a listener served over HTTP/2 stays
// connected while its mount sends nothing for longer than
// listener_write_timeout and the server's own write timeout, as when a
// source has left within reconnect_grace: over HTTP/2 a write deadline
// that passes resets the stream even while nothing is being written.
func TestHTTP2ListenerWaits(t *testing.T) {
	m := testMount(t, 1<<20, 4, 0)
	handler := NewHandler(Options{WriteTimeout: 200 * time.Millisecond, SendBuffer: 8192, MaxListeners: 10},
		auth.NewVerifier(2), &observe.Counters{}, slog.New(slog.DiscardHandler))
	life, cancel := context.WithCancel(context.Background())
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.Serve(life, w, r, m)
	}))
	var protocols http.Protocols
	protocols.SetUnencryptedHTTP2(true)
	srv.Config.Protocols = &protocols
	srv.Config.WriteTimeout = 400 * time.Millisecond
	srv.Start()
	t.Cleanup(func() {
		cancel()
		srv.Close()
		handler.Wait()
	})
	client := &http.Client{Transport: &http.Transport{Protocols: &protocols}}
	defer client.CloseIdleConnections()

	src, err := m.Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	src.Write([]byte("abcd"))
	req, err := http.NewRequestWithContext(life, http.MethodGet, srv.URL+"/live", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Logf("closing the stream: %v", err)
		}
	}()
	if resp.ProtoMajor != 2 || resp.StatusCode != http.StatusOK {
		t.Fatalf("the listener was answered %d over %s, want 200 over HTTP/2", resp.StatusCode, resp.Proto)
	}
	br := bufio.NewReader(resp.Body)
	if got := readN(t, br, 4); got != "abcd" {
		t.Fatalf("burst = %q, want abcd", got)
	}
	time.Sleep(time.Second)
	src.Write([]byte("live"))
	if got := readN(t, br, 4); got != "live" {
		t.Errorf("after a quiet second the listener read %q, want live", got)
	}
}
