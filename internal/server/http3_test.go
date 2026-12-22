// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/auth/authtest"
	"github.com/xogium/skywave/internal/h3/h3test"
	"github.com/xogium/skywave/internal/hls/hlstest"
	"github.com/xogium/skywave/internal/observe/observetest"
)

// freeTCPAndUDPAddr returns a loopback address whose port is free on
// both TCP and UDP, for an address with http3. It asks the system for a
// port of either in turn: Windows can reserve a range of ports for one of
// them, and hands out those of the other in order, so that many in a row
// may be in it.
func freeTCPAndUDPAddr(t *testing.T) string {
	t.Helper()
	var lc net.ListenConfig
	var last error
	for range 20 {
		addr := freeAddr(t)
		pc, err := lc.ListenPacket(context.Background(), "udp", addr)
		if err == nil {
			if err := pc.Close(); err != nil {
				t.Fatal(err)
			}
			return addr
		}
		addr = freeUDPAddr(t)
		ln, err := lc.Listen(context.Background(), "tcp", addr)
		if err == nil {
			if err := ln.Close(); err != nil {
				t.Fatal(err)
			}
			return addr
		}
		last = err
	}
	t.Fatalf("no port was free on both TCP and UDP: %v", last)
	return ""
}

// h3Request sends a request over HTTP/3 with client and returns the
// response, whose body the caller closes.
func h3Request(ctx context.Context, t *testing.T, client *http.Client, method, url string, body io.Reader, header http.Header) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s over HTTP/3: %v", method, url, err)
	}
	if resp.ProtoMajor != 3 {
		t.Errorf("%s %s was answered over %s, want HTTP/3", method, url, resp.Proto)
	}
	return resp
}

// drain reads and closes resp's body and returns it.
func drain(t *testing.T, resp *http.Response) []byte {
	t.Helper()
	b, err := io.ReadAll(resp.Body)
	if cerr := resp.Body.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestHTTP3 checks that a TLS listener with http3 serves a source, a
// classic listener, HLS and the API over HTTP/3, that its answers over
// TCP announce HTTP/3 with Alt-Svc, a stream's included, while a plain
// listener's do not, and that shutting down ends a stream sent over
// HTTP/3.
func TestHTTP3(t *testing.T) {
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	plainAddr, tlsAddr := freeAddr(t), freeTCPAndUDPAddr(t)
	dir := t.TempDir()
	pool := x509.NewCertPool()
	hash := authtest.Hash(t, "secret")
	path := filepath.Join(dir, "skywave.toml")
	tables := fmt.Sprintf("[[server.listener]]\naddress = %q\ntls = true\nhttp3 = true\n", tlsAddr) +
		certTable(t, dir, "a", pool, "stream.example.com") +
		fmt.Sprintf("[[mount]]\npath = \"/live\"\nsource_password_hash = %q\nhls_segment = \"1s\"\n", hash)
	writeTOML(t, path, fmt.Sprintf("%q", plainAddr), tables)
	addrs, done := start(ctx, t, serverAt(t, &logs, path))
	if len(addrs) != 3 || addrs[2].Network() != "udp" {
		t.Errorf("the server listens on %v, want two TCP addresses and one UDP address", addrs)
	}

	client := h3test.Client(t, pool, "stream.example.com")
	base := "https://" + tlsAddr
	_, port, err := net.SplitHostPort(tlsAddr)
	if err != nil {
		t.Fatal(err)
	}
	wantAltSvc := `h3=":` + port + `"; ma=86400`

	// A source sends an ADTS stream as the body of a PUT over HTTP/3.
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

	var playlist []byte
	for deadline := time.Now().Add(10 * time.Second); ; {
		resp := h3Request(ctx, t, client, http.MethodGet, base+"/live/hls.m3u8", nil, nil)
		b := drain(t, resp)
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

	api := h3Request(ctx, t, client, http.MethodGet, base+"/api/v1/status", nil, nil)
	drain(t, api)
	if api.StatusCode >= 500 || api.Header.Get("Server") != "Skywave" {
		t.Errorf("the API answered %d with Server %q over HTTP/3", api.StatusCode, api.Header.Get("Server"))
	}
	if got := api.Header.Get("Alt-Svc"); got != "" {
		t.Errorf("an answer over HTTP/3 announces HTTP/3 again: %q", got)
	}

	// Over TCP, TLS answers announce HTTP/3, the stream taken over from
	// net/http included; plain answers do not.
	tcp := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{ServerName: "stream.example.com", RootCAs: pool, MinVersion: tls.VersionTLS12},
	}}
	defer tcp.CloseIdleConnections()
	for _, url := range []string{base + "/api/v1/status", "http://" + plainAddr + "/api/v1/status"} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := tcp.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		drain(t, resp)
		want := wantAltSvc
		if strings.HasPrefix(url, "http:") {
			want = ""
		}
		if got := resp.Header.Get("Alt-Svc"); got != want {
			t.Errorf("GET %s over TCP answered Alt-Svc %q, want %q", url, got, want)
		}
	}
	streamReq, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/live", nil)
	if err != nil {
		t.Fatal(err)
	}
	tcpStream, err := tcp.Do(streamReq)
	if err != nil {
		t.Fatal(err)
	}
	if got := tcpStream.Header.Get("Alt-Svc"); got != wantAltSvc {
		t.Errorf("a stream over TLS and HTTP/1.1 answered Alt-Svc %q, want %q", got, wantAltSvc)
	}
	if err := tcpStream.Body.Close(); err != nil {
		t.Logf("closing the stream over TCP: %v", err)
	}

	resp := h3Request(ctx, t, client, http.MethodGet, base+"/live", nil, http.Header{"Icy-Metadata": {"1"}})
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Icy-Metaint") == "" {
		t.Fatalf("GET /live answered %d with icy-metaint %q", resp.StatusCode, resp.Header.Get("Icy-Metaint"))
	}
	for name, want := range map[string]string{
		"Icy-Name": "Example FM", "Content-Type": "audio/aac", "Server": "Skywave", "X-Content-Type-Options": "nosniff",
	} {
		if got := resp.Header.Get(name); got != want {
			t.Errorf("GET /live over HTTP/3 answered %s %q, want %q", name, got, want)
		}
	}
	buf := make([]byte, 4096)
	if _, err := io.ReadFull(resp.Body, buf); err != nil || !bytes.Contains(buf, []byte{0xFF, 0xF1}) {
		t.Errorf("the listener over HTTP/3 read %d bytes, %v", len(buf), err)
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
	if err := <-srcDone; err != nil {
		t.Logf("the source's request ended with %v", err)
	}
	if strings.Contains(logs.String(), "SW-SHUTDOWN-TIMEOUT") {
		t.Errorf("the shutdown timed out; log:\n%s", logs.String())
	}
}

// TestReloadHTTP3 checks that a reload turns HTTP/3 on and off on an
// address, keeping the connections already open when it goes off, and
// that turning it on again uses the same UDP socket.
func TestReloadHTTP3(t *testing.T) {
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tlsAddr := freeTCPAndUDPAddr(t)
	dir := t.TempDir()
	pool := x509.NewCertPool()
	path := filepath.Join(dir, "skywave.toml")
	certs := certTable(t, dir, "a", pool, "stream.example.com")
	write := func(http3 bool) {
		writeTOML(t, path, "", fmt.Sprintf("[[server.listener]]\naddress = %q\ntls = true\nhttp3 = %t\n", tlsAddr, http3)+certs)
	}
	write(false)
	s := serverAt(t, &logs, path)
	_, done := start(ctx, t, s)
	base := "https://" + tlsAddr

	tcp := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{ServerName: "stream.example.com", RootCAs: pool, MinVersion: tls.VersionTLS12},
	}}
	defer tcp.CloseIdleConnections()
	altSvc := func() string {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/health", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := tcp.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		drain(t, resp)
		return resp.Header.Get("Alt-Svc")
	}
	// fails reports whether a new HTTP/3 client gets no answer.
	fails := func() bool {
		t.Helper()
		short, stop := context.WithTimeout(ctx, 700*time.Millisecond)
		defer stop()
		req, err := http.NewRequestWithContext(short, http.MethodGet, base+"/health", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := h3test.Client(t, pool, "stream.example.com").Do(req)
		if err != nil {
			return true
		}
		drain(t, resp)
		return false
	}
	reload := func() {
		t.Helper()
		if _, err := s.Reload(ctx); err != nil {
			t.Fatalf("Reload: %v; log:\n%s", err, logs.String())
		}
	}

	if got := altSvc(); got != "" {
		t.Errorf("without http3 the address announces %q", got)
	}
	if !fails() {
		t.Error("an address without http3 answered over HTTP/3")
	}

	write(true)
	reload()
	if got := altSvc(); !strings.HasPrefix(got, `h3=":`) {
		t.Errorf("after turning http3 on the address announces %q", got)
	}
	kept := h3test.Client(t, pool, "stream.example.com")
	health := func(client *http.Client) {
		t.Helper()
		resp := h3Request(ctx, t, client, http.MethodGet, base+"/health", nil, nil)
		defer func() { _ = resp.Body.Close() }() // drain closed it; this covers a failure before.
		drain(t, resp)
	}
	health(kept)

	write(false)
	reload()
	if got := altSvc(); got != "" {
		t.Errorf("after turning http3 off the address announces %q", got)
	}
	if !fails() {
		t.Error("a new HTTP/3 connection was served after http3 was turned off")
	}
	// The connection opened before stays open and keeps being served.
	health(kept)
	if !strings.Contains(logs.String(), "Stopped accepting HTTP/3 connections") {
		t.Errorf("turning http3 off was not logged; log:\n%s", logs.String())
	}

	write(true)
	reload()
	if fails() {
		t.Errorf("after turning http3 on again no new HTTP/3 connection was served; log:\n%s", logs.String())
	}

	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v", err)
	}
}

// TestHTTP3ConnectionLimit checks that QUIC connections count against
// server.max_connections_per_address.
func TestHTTP3ConnectionLimit(t *testing.T) {
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tlsAddr := freeTCPAndUDPAddr(t)
	dir := t.TempDir()
	pool := x509.NewCertPool()
	path := filepath.Join(dir, "skywave.toml")
	writeTOML(t, path, "", "max_connections_per_address = 1\n"+
		fmt.Sprintf("[[server.listener]]\naddress = %q\ntls = true\nhttp3 = true\n", tlsAddr)+
		certTable(t, dir, "a", pool, "stream.example.com"))
	_, done := start(ctx, t, serverAt(t, &logs, path))
	base := "https://" + tlsAddr

	first := h3test.Client(t, pool, "stream.example.com")
	firstResp := h3Request(ctx, t, first, http.MethodGet, base+"/health", nil, nil)
	defer func() { _ = firstResp.Body.Close() }() // drain closed it; this covers a failure before.
	drain(t, firstResp)
	short, stop := context.WithTimeout(ctx, 2*time.Second)
	defer stop()
	req, err := http.NewRequestWithContext(short, http.MethodGet, base+"/health", nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := h3test.Client(t, pool, "stream.example.com").Do(req); err == nil {
		drain(t, resp)
		t.Error("a second QUIC connection from the same address was served")
	}
	if !strings.Contains(logs.String(), "SW-CONNECTION-LIMIT") {
		t.Errorf("the refusal was not logged; log:\n%s", logs.String())
	}
	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v", err)
	}
}

// TestHTTP2AndHTTP3 checks that one TLS address with both http2 and
// http3 serves HTTP/1.1 and HTTP/2 over TCP, each answer announcing
// HTTP/3 with Alt-Svc, and HTTP/3 over UDP, whose answers do not.
func TestHTTP2AndHTTP3(t *testing.T) {
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	plainAddr, tlsAddr := freeAddr(t), freeTCPAndUDPAddr(t)
	dir := t.TempDir()
	pool := x509.NewCertPool()
	path := filepath.Join(dir, "skywave.toml")
	tables := fmt.Sprintf("[[server.listener]]\naddress = %q\ntls = true\nhttp2 = true\nhttp3 = true\n", tlsAddr) +
		certTable(t, dir, "a", pool, "stream.example.com")
	writeTOML(t, path, fmt.Sprintf("%q", plainAddr), tables)
	_, done := start(ctx, t, serverAt(t, &logs, path))

	_, port, err := net.SplitHostPort(tlsAddr)
	if err != nil {
		t.Fatal(err)
	}
	wantAltSvc := `h3=":` + port + `"; ma=86400`
	url := "https://" + tlsAddr + "/api/v1/status"
	tlsConf := &tls.Config{ServerName: "stream.example.com", RootCAs: pool, MinVersion: tls.VersionTLS12}

	// A transport with its own TLS settings offers only HTTP/1.1 unless
	// told to attempt HTTP/2.
	h1 := &http.Client{Transport: &http.Transport{TLSClientConfig: tlsConf.Clone()}}
	h2 := &http.Client{Transport: &http.Transport{TLSClientConfig: tlsConf.Clone(), ForceAttemptHTTP2: true}}
	h3 := h3test.Client(t, pool, "stream.example.com")
	for _, c := range []struct {
		client     *http.Client
		major      int
		wantAltSvc string
	}{
		{h1, 1, wantAltSvc},
		{h2, 2, wantAltSvc},
		{h3, 3, ""},
	} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := c.client.Do(req)
		if err != nil {
			t.Fatalf("GET %s with a client for HTTP/%d: %v", url, c.major, err)
		}
		drain(t, resp)
		if resp.ProtoMajor != c.major {
			t.Errorf("a client for HTTP/%d was answered over %s", c.major, resp.Proto)
		}
		if resp.StatusCode >= 500 {
			t.Errorf("GET %s over %s answered %d", url, resp.Proto, resp.StatusCode)
		}
		if got := resp.Header.Get("Alt-Svc"); got != c.wantAltSvc {
			t.Errorf("GET %s over %s answered Alt-Svc %q, want %q", url, resp.Proto, got, c.wantAltSvc)
		}
		if tr, ok := c.client.Transport.(*http.Transport); ok {
			tr.CloseIdleConnections()
		}
	}

	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v", err)
	}
	if strings.Contains(logs.String(), "SW-SHUTDOWN-TIMEOUT") {
		t.Errorf("the shutdown timed out; log:\n%s", logs.String())
	}
}
