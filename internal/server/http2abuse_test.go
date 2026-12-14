// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/auth/authtest"
	"github.com/xogium/skywave/internal/observe/observetest"
)

// HTTP/2 frame types and flags, from RFC 9113 section 6, for the raw
// frames TestHTTP2Abuse writes.
const (
	h2Headers    = 0x1
	h2RSTStream  = 0x3
	h2Settings   = 0x4
	h2EndStream  = 0x1
	h2EndHeaders = 0x4
	h2Ack        = 0x1
	h2Cancel     = 0x8
)

// h2Frame appends an HTTP/2 frame to b; payload is shorter than 16 KiB.
func h2Frame(b []byte, kind, flags byte, stream uint32, payload []byte) []byte {
	var n [4]byte
	binary.BigEndian.PutUint32(n[:], uint32(len(payload))) //nolint:gosec // Payloads here are a few bytes.
	b = append(b, n[1], n[2], n[3], kind, flags)
	b = binary.BigEndian.AppendUint32(b, stream&0x7FFFFFFF)
	return append(b, payload...)
}

// h2Request returns the HPACK block of a GET request for path at
// authority, as RFC 7541 encodes it with the static table: :method GET
// and :scheme https indexed, :path and :authority literal values
// without indexing. Both values are shorter than 127 bytes, so that
// their length fits the one-byte prefix.
func h2Request(authority, path string) []byte {
	b := []byte{0x82, 0x87}
	b = append(b, 0x04, uint8(len(path))) //nolint:gosec // Short, as documented.
	b = append(b, path...)
	b = append(b, 0x01, uint8(len(authority))) //nolint:gosec // Short, as documented.
	return append(b, authority...)
}

// TestHTTP2Abuse checks that a client abusing HTTP/2 on a TLS listener
// with http2 cannot get past Skywave's limits or starve other clients.
// Many listener streams on one connection are held to
// server.max_listeners_per_address, like separate connections. Opening
// and at once resetting tens of thousands of streams, the rapid reset
// attack of CVE-2023-44487, leaves the number of goroutines bounded
// and another client served promptly.
func TestHTTP2Abuse(t *testing.T) {
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	plainAddr, tlsAddr := freeAddr(t), freeAddr(t)
	dir := t.TempDir()
	pool := x509.NewCertPool()
	hash := authtest.Hash(t, "secret")
	path := filepath.Join(dir, "skywave.toml")
	tables := fmt.Sprintf("[[server.listener]]\naddress = %q\ntls = true\nhttp2 = true\n", tlsAddr) +
		certTable(t, dir, "a", pool, "stream.example.com") +
		fmt.Sprintf("[[mount]]\npath = \"/live\"\nsource_password_hash = %q\n", hash)
	writeTOML(t, path, fmt.Sprintf("%q", plainAddr), tables)
	_, done := start(ctx, t, serverAt(t, &logs, path))
	tlsConf := &tls.Config{ServerName: "stream.example.com", RootCAs: pool, MinVersion: tls.VersionTLS12}

	// A source on the plain address, so that the mount has a stream.
	var d net.Dialer
	src, err := d.DialContext(ctx, "tcp", plainAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = src.Close() }() // Test cleanup.
	if _, err := io.WriteString(src, "PUT /live HTTP/1.1\r\nHost: example.com\r\nAuthorization: Basic c291cmNlOnNlY3JldA==\r\nContent-Type: application/octet-stream\r\nExpect: 100-continue\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(src).ReadString('\n'); err != nil || line != "HTTP/1.1 100 Continue\r\n" {
		t.Fatalf("the source got %q, %v", line, err)
	}
	if _, err := src.Write(make([]byte, 4096)); err != nil {
		t.Fatal(err)
	}

	// Part one: more listener streams on one connection than one address
	// may have.
	// Each transport gets its own copy of tlsConf: net/http sets the
	// NextProtos of a transport's TLS configuration when it is first
	// used, which would race with the other transport's dials.
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: tlsConf.Clone(), ForceAttemptHTTP2: true}}
	defer client.CloseIdleConnections()
	const streams = 40
	var mu sync.Mutex
	statuses := map[int]int{}
	var bodies []io.Closer
	var wg sync.WaitGroup
	for range streams {
		wg.Go(func() {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+tlsAddr+"/live", nil)
			if err != nil {
				t.Error(err)
				return
			}
			resp, err := client.Do(req) //nolint:bodyclose // Closed after all streams are open.
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if resp.ProtoMajor != 2 {
				t.Errorf("a listener was answered over %s, want HTTP/2", resp.Proto)
			}
			statuses[resp.StatusCode]++
			bodies = append(bodies, resp.Body)
		})
	}
	wg.Wait()
	if statuses[http.StatusOK] != 32 || statuses[http.StatusOK]+countOthers(statuses) != streams {
		t.Errorf("%d listener streams on one connection got the statuses %v, want 32 of them 200 and the rest refused", streams, statuses)
	}
	for _, b := range bodies {
		_ = b.Close() // Ends the listener's stream.
	}

	// Part two: rapid reset.
	before := runtime.NumGoroutine()
	h2Dialer := &tls.Dialer{Config: &tls.Config{ServerName: "stream.example.com", RootCAs: pool, MinVersion: tls.VersionTLS12, NextProtos: []string{"h2"}}}
	conn, err := h2Dialer.DialContext(ctx, "tcp", tlsAddr)
	if err != nil {
		t.Fatal(err)
	}
	raw, ok := conn.(*tls.Conn)
	if !ok {
		t.Fatalf("dialed a %T, want a TLS connection", conn)
	}
	defer func() { _ = raw.Close() }() // Test cleanup.
	if p := raw.ConnectionState().NegotiatedProtocol; p != "h2" {
		t.Fatalf("negotiated %q, want h2", p)
	}
	out := []byte("PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n")
	out = h2Frame(out, h2Settings, 0, 0, nil)
	out = h2Frame(out, h2Settings, h2Ack, 0, nil)
	if _, err := raw.Write(out); err != nil {
		t.Fatal(err)
	}
	if got := h2MaxStreams(t, raw); got != maxHTTP2Streams {
		t.Errorf("the server allows %d streams on a connection, want %d", got, maxHTTP2Streams)
	}
	go func() { _, _ = io.Copy(io.Discard, raw) }() // Drains the server's frames until the connection closes.
	block := h2Request("stream.example.com", "/live")
	cancelCode := binary.BigEndian.AppendUint32(nil, h2Cancel)
	const resets = 20000
	flood := make(chan int, 1)
	var peak int
	go func() {
		sent := 0
		var batch []byte
		for id := uint32(1); sent < resets; id += 2 {
			batch = h2Frame(batch, h2Headers, h2EndStream|h2EndHeaders, id, block)
			batch = h2Frame(batch, h2RSTStream, 0, id, cancelCode)
			sent++
			if sent%200 == 0 {
				if _, err := raw.Write(batch); err != nil {
					break // The server closed the connection, as it may.
				}
				batch = batch[:0]
			}
		}
		flood <- sent
	}()
	// While the flood runs, another client must still be served promptly.
	other := &http.Client{Transport: &http.Transport{TLSClientConfig: tlsConf.Clone(), ForceAttemptHTTP2: true}}
	defer other.CloseIdleConnections()
	var sent int
	for waiting := true; waiting; {
		select {
		case sent = <-flood:
			waiting = false
		default:
		}
		peak = max(peak, runtime.NumGoroutine())
		start := time.Now()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+tlsAddr+"/health", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := other.Do(req)
		if err != nil {
			t.Fatalf("another client could not be served during the flood: %v", err)
		}
		_, err = io.Copy(io.Discard, resp.Body)
		if cerr := resp.Body.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			t.Fatal(err)
		}
		if took := time.Since(start); resp.StatusCode != http.StatusOK || took > 2*time.Second {
			t.Errorf("another client got %d after %s during the flood, want 200 within 2 seconds", resp.StatusCode, took)
		}
	}
	t.Logf("sent %d of %d reset streams; goroutines %d before, at most %d during", sent, resets, before, peak)
	// Go's HTTP/2 server runs at most MaxConcurrentStreams handlers per
	// connection, maxHTTP2Streams here.
	if peak > before+1000 {
		t.Errorf("the flood raised the goroutines from %d to %d", before, peak)
	}

	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v", err)
	}
}

// h2MaxStreams reads the server's first frame, which is its settings,
// and returns SETTINGS_MAX_CONCURRENT_STREAMS from them (RFC 9113
// section 6.5.2), or 0 when they do not give it.
func h2MaxStreams(t *testing.T, r io.Reader) uint32 {
	t.Helper()
	head := make([]byte, 9)
	if _, err := io.ReadFull(r, head); err != nil {
		t.Fatal(err)
	}
	if head[3] != h2Settings {
		t.Fatalf("the server's first frame has type %d, want its settings", head[3])
	}
	settings := make([]byte, int(head[1])<<8|int(head[2]))
	if _, err := io.ReadFull(r, settings); err != nil {
		t.Fatal(err)
	}
	for ; len(settings) >= 6; settings = settings[6:] {
		if binary.BigEndian.Uint16(settings) == 3 {
			return binary.BigEndian.Uint32(settings[2:])
		}
	}
	return 0
}

// countOthers returns how many statuses are not 200.
func countOthers(statuses map[int]int) int {
	n := 0
	for status, count := range statuses {
		if status != http.StatusOK {
			n += count
		}
	}
	return n
}
