// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/hls/hlstest"
	"github.com/xogium/skywave/internal/observe/observetest"
)

// TestHTTP2 checks that a TLS listener with http2 serves a source, a classic
// listener, HLS and the API to clients that negotiate HTTP/2, and that
// shutting down ends a stream sent over HTTP/2.
func TestHTTP2(t *testing.T) {
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	plainAddr, tlsAddr := freeAddr(t), freeAddr(t)
	dir := t.TempDir()
	pool := x509.NewCertPool()
	hash, err := auth.HashPassword([]byte("secret"), auth.Params{Memory: 64, Time: 1, Threads: 1, SaltLen: 16, KeyLen: 32}, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "skywave.toml")
	tables := fmt.Sprintf("[[server.listener]]\naddress = %q\ntls = true\nhttp2 = true\n", tlsAddr) +
		certTable(t, dir, "a", pool, "stream.example.com") +
		fmt.Sprintf("[[mount]]\npath = \"/live\"\nsource_password_hash = %q\nhls_segment = \"1s\"\n", hash)
	writeTOML(t, path, fmt.Sprintf("%q", plainAddr), tables)
	_, done := start(ctx, t, serverAt(t, &logs, path))

	client := &http.Client{Transport: &http.Transport{
		TLSClientConfig:   &tls.Config{ServerName: "stream.example.com", RootCAs: pool, MinVersion: tls.VersionTLS12},
		ForceAttemptHTTP2: true,
	}}
	defer client.CloseIdleConnections()
	base := "https://" + tlsAddr
	do := func(method, path string, body io.Reader, header http.Header) *http.Response {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, base+path, body)
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range header {
			req.Header[k] = v
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		if resp.ProtoMajor != 2 {
			t.Errorf("%s %s was answered over %s, want HTTP/2", method, path, resp.Proto)
		}
		return resp
	}

	// A source sends an ADTS stream as the body of a PUT, whose length
	// HTTP/2 frames without Content-Length.
	pr, pw := io.Pipe()
	frame := bytes.Repeat([]byte{0}, 100)
	copy(frame, []byte{0xFF, 0xF1, 1<<6 | 4<<2, 2 << 6, 100 >> 3, (100&7)<<5 | 0x1F, 0xFC})
	go func() {
		for {
			if _, err := pw.Write(frame); err != nil {
				return
			}
			time.Sleep(2 * time.Millisecond)
		}
	}()
	srcReq, err := http.NewRequestWithContext(ctx, http.MethodPut, base+"/live", pr)
	if err != nil {
		t.Fatal(err)
	}
	srcReq.SetBasicAuth("source", "secret")
	srcReq.Header.Set("Content-Type", "audio/aac")
	srcReq.Header.Set("Ice-Name", "Example FM")
	srcReq.Header.Set("Ice-Genre", "Jazz")
	// Closing the response body would reset the HTTP/2 stream, request
	// body included, so it stays open until the source ends.
	srcDone := make(chan error, 1)
	go func() {
		resp, err := client.Do(srcReq)
		if err == nil {
			_, err = io.Copy(io.Discard, resp.Body)
			if cerr := resp.Body.Close(); err == nil {
				err = cerr
			}
		}
		srcDone <- err
	}()

	// The playlist exists once the first segment has been cut.
	var playlist []byte
	for deadline := time.Now().Add(10 * time.Second); ; {
		resp := do(http.MethodGet, "/live/hls.m3u8", nil, nil)
		b, err := io.ReadAll(resp.Body)
		if cerr := resp.Body.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode == http.StatusOK {
			playlist = b
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the HLS playlist still answers %d %q; log:\n%s", resp.StatusCode, b, logs.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
	hlstest.CheckMultivariant(t, playlist)

	head := do(http.MethodHead, "/live", nil, nil)
	if err := head.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if head.StatusCode != http.StatusOK || head.Header.Get("Content-Type") != "audio/aac" {
		t.Errorf("HEAD /live answered %d with Content-Type %q", head.StatusCode, head.Header.Get("Content-Type"))
	}

	api := do(http.MethodGet, "/api/v1/status", nil, nil)
	if err := api.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if api.StatusCode >= 500 {
		t.Errorf("the API answered %d over HTTP/2", api.StatusCode)
	}
	if got := api.Header.Get("Server"); got != "Skywave" {
		t.Errorf("the API answered with Server %q, want Skywave", got)
	}

	resp := do(http.MethodGet, "/live", nil, http.Header{"Icy-Metadata": {"1"}})
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Icy-Metaint") == "" {
		t.Fatalf("GET /live answered %d with icy-metaint %q", resp.StatusCode, resp.Header.Get("Icy-Metaint"))
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" || resp.Header.Get("Content-Security-Policy") != "sandbox; default-src 'none'" {
		t.Errorf("GET /live over HTTP/2 answered without nosniff and the sandbox policy: %v", resp.Header)
	}
	// The source's ice- headers and the ADTS frames' parameters reach
	// the listener as icy- headers.
	for name, want := range map[string]string{
		"Icy-Name": "Example FM", "Icy-Genre": "Jazz", "Icy-Samplerate": "44100", "Icy-Channels": "2",
		"Ice-Audio-Info": "channels=2;samplerate=44100", "Access-Control-Allow-Origin": "*", "Server": "Skywave",
	} {
		if got := resp.Header.Get(name); got != want {
			t.Errorf("GET /live over HTTP/2 answered %s %q, want %q", name, got, want)
		}
	}
	buf := make([]byte, 4096)
	if _, err := io.ReadFull(resp.Body, buf); err != nil || !bytes.Contains(buf, []byte{0xFF, 0xF1}) {
		t.Errorf("the listener over HTTP/2 read %d bytes, %v", len(buf), err)
	}

	// Shutting down ends the stream: the body reaches its end or fails.
	cancel()
	if _, err := io.Copy(io.Discard, resp.Body); err == nil {
		t.Log("the stream ended cleanly at shutdown")
	}
	if err := resp.Body.Close(); err != nil {
		t.Logf("closing the stream: %v", err)
	}
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v", err)
	}
	if err := pw.Close(); err != nil {
		t.Fatal(err)
	}
	// The shutdown ended the source's request, so it may have failed.
	if err := <-srcDone; err != nil {
		t.Logf("the source's request ended with %v", err)
	}
}
