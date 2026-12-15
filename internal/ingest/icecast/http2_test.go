// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package icecast

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/eventually"
)

// TestPutOverHTTP2Stays checks that a source streaming over HTTP/2 stays
// connected past the deadline of the response that accepted it and past
// the server's own write timeout: over HTTP/2 either resets the stream
// when it passes, even while nothing is being written.
func TestPutOverHTTP2Stays(t *testing.T) {
	old := responseTimeout
	responseTimeout = 300 * time.Millisecond
	t.Cleanup(func() { responseTimeout = old })
	var protocols http.Protocols
	protocols.SetUnencryptedHTTP2(true)
	h := newHarnessServer(t, 5*time.Second, func(*config.Mount) {}, func(srv *http.Server) {
		srv.Protocols = &protocols
		srv.WriteTimeout = 2500 * time.Millisecond
	})
	client := &http.Client{Transport: &http.Transport{Protocols: &protocols}}
	defer client.CloseIdleConnections()

	pr, pw := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			if _, err := pw.Write([]byte("audio")); err != nil {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, "http://"+h.addr+"/live", pr)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", basic("source", password))
	req.Header.Set("Content-Type", "application/octet-stream")
	ended := make(chan error, 1)
	go func() {
		resp, err := client.Do(req)
		if err == nil {
			if resp.ProtoMajor != 2 {
				t.Errorf("the source was answered over %s, want HTTP/2", resp.Proto)
			}
			_, err = io.Copy(io.Discard, resp.Body)
			if cerr := resp.Body.Close(); err == nil {
				err = cerr
			}
		}
		ended <- err
	}()
	eventually.True(t, 5*time.Second, "the source's data to reach the ring", func() bool { return bytes.Contains([]byte(received(h)), []byte("audio")) })
	select {
	case err := <-ended:
		t.Fatalf("the source's request ended while it was streaming: %v; log:\n%s", err, h.logs.String())
	// The reply comes after about replyWait, and both deadlines pass by
	// then.
	case <-time.After(replyWait + 3*time.Second):
	}
	if h.mount.Feed() == nil {
		t.Fatalf("the mount has no source any more; log:\n%s", h.logs.String())
	}
	if err := pw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-ended; err != nil {
		t.Errorf("the source's request ended with %v after its body ended", err)
	}
}
