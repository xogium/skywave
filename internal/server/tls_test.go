// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/auth/authtest"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/eventually"
	"github.com/xogium/skywave/internal/netx/netxtest"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/observe/observetest"
)

// certTable writes a certificate for names into dir, adds it to pool,
// and returns a [[tls.certificate]] table naming its files relative to
// dir.
func certTable(t *testing.T, dir, base string, pool *x509.CertPool, names ...string) string {
	t.Helper()
	certFile, _ := netxtest.WriteCert(t, dir, base, names...)
	b, err := os.ReadFile(certFile) //nolint:gosec // A file the test wrote.
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(b)
	c, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	pool.AddCert(c)
	return fmt.Sprintf("[[tls.certificate]]\ncertificate_file = %q\nkey_file = %q\n", base+".crt", base+".key")
}

// serverAt returns a server for the configuration file at path.
func serverAt(t *testing.T, logs *observetest.Logs, path string) *Server {
	t.Helper()
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(cfg, observe.NewLogger(logs, observe.Options{}), Options{ConfigPath: path})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// certFor dials addr with TLS, asking for name, and returns the first
// DNS name of the certificate presented and the protocol negotiated
// when the client offers h2 and http/1.1.
func certFor(ctx context.Context, t *testing.T, addr, name string, pool *x509.CertPool) (string, string) {
	t.Helper()
	d := tls.Dialer{Config: &tls.Config{ServerName: name, RootCAs: pool, NextProtos: []string{"h2", "http/1.1"}, MinVersion: tls.VersionTLS12}}
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }() // Only the handshake matters.
	st := c.(*tls.Conn).ConnectionState()
	return st.PeerCertificates[0].DNSNames[0], st.NegotiatedProtocol
}

func TestTLSListener(t *testing.T) {
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	plainAddr, tlsAddr := freeAddr(t), freeAddr(t)
	dir := t.TempDir()
	pool := x509.NewCertPool()
	hash := authtest.Hash(t, "secret")
	path := filepath.Join(dir, "skywave.toml")
	tables := fmt.Sprintf("[[server.listener]]\naddress = %q\ntls = true\n", tlsAddr) +
		certTable(t, dir, "a", pool, "stream.example.com") +
		certTable(t, dir, "b", pool, "radio.example.net") +
		fmt.Sprintf("[[mount]]\npath = \"/live\"\nsource_password_hash = %q\n", hash)
	writeTOML(t, path, fmt.Sprintf("%q", plainAddr), tables)
	_, done := start(ctx, t, serverAt(t, &logs, path))

	for name, want := range map[string]string{"stream.example.com": "stream.example.com", "radio.example.net": "radio.example.net", "other.example.org": "stream.example.com"} {
		if name == "other.example.org" {
			// The default certificate does not name it; check only
			// which one is presented.
			d := tls.Dialer{Config: &tls.Config{ServerName: name, InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}} //nolint:gosec // Only the certificate presented is checked.
			c, err := d.DialContext(ctx, "tcp", tlsAddr)
			if err != nil {
				t.Fatal(err)
			}
			if got := c.(*tls.Conn).ConnectionState().PeerCertificates[0].DNSNames[0]; got != want {
				t.Errorf("asking for %q got the certificate for %q, want %q", name, got, want)
			}
			_ = c.Close() // Test cleanup.
			continue
		}
		got, proto := certFor(ctx, t, tlsAddr, name, pool)
		if got != want {
			t.Errorf("asking for %q got the certificate for %q, want %q", name, got, want)
		}
		if proto != "http/1.1" {
			t.Errorf("a client offering h2 to a listener without http2 negotiated %q, want http/1.1", proto)
		}
	}

	// A source on the plain address, a listener over TLS.
	var d net.Dialer
	source, err := d.DialContext(ctx, "tcp", plainAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = source.Close() }() // Test cleanup.
	cred := base64.StdEncoding.EncodeToString([]byte("source:secret"))
	if _, err := fmt.Fprintf(source, "SOURCE /live HTTP/1.0\r\nAuthorization: Basic %s\r\nContent-Type: application/octet-stream\r\n\r\n", cred); err != nil {
		t.Fatal(err)
	}
	sr := bufio.NewReader(source)
	if status, err := sr.ReadString('\n'); err != nil || !strings.Contains(status, "200") {
		t.Fatalf("the source got %q, %v", status, err)
	}
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		chunk := []byte(strings.Repeat("audio!", 100))
		for {
			select {
			case <-stop:
				return
			case <-time.After(10 * time.Millisecond):
			}
			if _, err := source.Write(chunk); err != nil {
				return
			}
		}
	}()
	td := tls.Dialer{Config: &tls.Config{ServerName: "stream.example.com", RootCAs: pool, MinVersion: tls.VersionTLS12}}
	lc, err := td.DialContext(ctx, "tcp", tlsAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lc.Close() }() // Test cleanup.
	if _, err := io.WriteString(lc, "GET /live HTTP/1.1\r\nHost: stream.example.com\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	if err := lc.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(lc), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }() // Test cleanup.
	buf := make([]byte, 1200)
	if _, err := io.ReadFull(resp.Body, buf); err != nil || !strings.Contains(string(buf), "audio!") {
		t.Errorf("the listener over TLS read %q, %v", buf, err)
	}
	_ = lc.Close() // Done listening.

	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v", err)
	}
}

func TestReloadTLS(t *testing.T) {
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr := freeAddr(t)
	dir := t.TempDir()
	pool := x509.NewCertPool()
	path := filepath.Join(dir, "skywave.toml")
	listener := fmt.Sprintf("[[server.listener]]\naddress = %q\ntls = %%v\n", addr)
	first := certTable(t, dir, "a", pool, "stream.example.com")
	writeTOML(t, path, "", fmt.Sprintf(listener, true)+first)
	s := serverAt(t, &logs, path)
	_, done := start(ctx, t, s)

	// A certificate whose file cannot be loaded rejects the reload whole.
	writeTOML(t, path, "", fmt.Sprintf(listener, true)+"[[tls.certificate]]\ncertificate_file = \"none.crt\"\nkey_file = \"none.key\"\n")
	if _, err := s.Reload(ctx); err == nil {
		t.Fatal("a reload naming a missing certificate was accepted")
	}
	if got, _ := certFor(ctx, t, addr, "stream.example.com", pool); got != "stream.example.com" {
		t.Errorf("after a rejected reload the certificate is for %q", got)
	}

	// A new certificate applies to the next handshake.
	second := certTable(t, dir, "b", pool, "radio.example.net")
	writeTOML(t, path, "", fmt.Sprintf(listener, true)+second)
	if _, err := s.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := certFor(ctx, t, addr, "radio.example.net", pool); got != "radio.example.net" {
		t.Errorf("after the reload the certificate is for %q, want radio.example.net", got)
	}

	// Turning http2 on offers HTTP/2 to the next connection.
	writeTOML(t, path, "", fmt.Sprintf(listener, true)+"http2 = true\n"+second)
	if _, err := s.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	waitLog(t, &logs, "The listener now offers HTTP/2 to new TLS connections.")
	if _, proto := certFor(ctx, t, addr, "radio.example.net", pool); proto != "h2" {
		t.Errorf("after turning http2 on, a client offering h2 negotiated %q", proto)
	}

	// Turning TLS off makes the address accept plain connections.
	writeTOML(t, path, "", fmt.Sprintf(listener, false)+second)
	if _, err := s.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	waitLog(t, &logs, "The listener now accepts plain connections instead of TLS on new connections.")
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }() // Test cleanup.
	if got := request(t, c, bufio.NewReader(c), 10); got != http.StatusNotFound {
		t.Errorf("a plain request after TLS was turned off got %d, want 404", got)
	}

	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v", err)
	}
}

func TestTLSBehindProxy(t *testing.T) {
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr := freeAddr(t)
	dir := t.TempDir()
	pool := x509.NewCertPool()
	path := filepath.Join(dir, "skywave.toml")
	writeTOML(t, path, "", fmt.Sprintf("proxy_protocol_from = [\"127.0.0.1\"]\n[[server.listener]]\naddress = %q\ntls = true\nproxy_protocol = true\n", addr)+
		certTable(t, dir, "a", pool, "stream.example.com"))
	_, done := start(ctx, t, serverAt(t, &logs, path))

	var d net.Dialer
	raw, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }() // Test cleanup.
	if _, err := io.WriteString(raw, "PROXY TCP6 2001:db8::7 2001:db8::1 6000 443\r\n"); err != nil {
		t.Fatal(err)
	}
	c := tls.Client(raw, &tls.Config{ServerName: "stream.example.com", RootCAs: pool, MinVersion: tls.VersionTLS12})
	if got := wrongSource(t, c, nil); got != http.StatusUnauthorized {
		t.Errorf("a wrong source password over PROXY and TLS got %d, want 401", got)
	}
	waitLog(t, &logs, "remote=[2001:db8::7]:6000")
	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v", err)
	}
}

// TestTLSHandshakeLimits checks what a TLS address does with clients
// that never finish a handshake or ask for a version older than TLS 1.2:
// a stalled handshake is closed after server.read_header_timeout, an old
// version or a TLS 1.2 client offering only CBC cipher suites is
// refused, and each failure is counted for /metrics without a
// warning in the log.
func TestTLSHandshakeLimits(t *testing.T) {
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	plainAddr, tlsAddr := freeAddr(t), freeAddr(t)
	dir := t.TempDir()
	pool := x509.NewCertPool()
	path := filepath.Join(dir, "skywave.toml")
	const timeout = time.Second
	// Few listeners, so that a low open-file limit logs no warning.
	tables := "read_header_timeout = \"1s\"\nmax_listeners = 32\n" +
		fmt.Sprintf("[[server.listener]]\naddress = %q\ntls = true\n", tlsAddr) +
		certTable(t, dir, "a", pool, "stream.example.com")
	writeTOML(t, path, fmt.Sprintf("%q", plainAddr), tables)
	s := serverAt(t, &logs, path)
	_, done := start(ctx, t, s)

	for name, prefix := range map[string][]byte{
		"nothing sent": nil,
		// The header of a handshake record promising 512 bytes, then
		// nothing more.
		"partial ClientHello": {0x16, 0x03, 0x01, 0x02, 0x00},
	} {
		t.Run(name, func(t *testing.T) {
			var d net.Dialer
			c, err := d.DialContext(ctx, "tcp", tlsAddr)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = c.Close() }() // Test cleanup.
			if _, err := c.Write(prefix); err != nil {
				t.Fatal(err)
			}
			began := time.Now()
			if err := c.SetReadDeadline(began.Add(timeout + 5*time.Second)); err != nil {
				t.Fatal(err)
			}
			_, err = io.Copy(io.Discard, c)
			waited := time.Since(began)
			if err != nil {
				t.Fatalf("the stalled handshake was not closed by the server after %v: %v", waited, err)
			}
			if waited < timeout-200*time.Millisecond {
				t.Errorf("the stalled handshake was closed after %v, before read_header_timeout of %v", waited, timeout)
			}
		})
	}

	for _, version := range []uint16{tls.VersionTLS10, tls.VersionTLS11} {
		t.Run(tls.VersionName(version), func(t *testing.T) {
			d := tls.Dialer{Config: &tls.Config{
				ServerName: "stream.example.com", RootCAs: pool, MinVersion: version, MaxVersion: version,
			}}
			c, err := d.DialContext(ctx, "tcp", tlsAddr)
			if err == nil {
				_ = c.Close() // Test cleanup.
				t.Fatalf("a client offering only %s completed a handshake", tls.VersionName(version))
			}
		})
	}

	t.Run("CBC suites only", func(t *testing.T) {
		d := tls.Dialer{Config: &tls.Config{
			ServerName: "stream.example.com", RootCAs: pool, MinVersion: tls.VersionTLS12, MaxVersion: tls.VersionTLS12,
			CipherSuites: []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_CBC_SHA, tls.TLS_ECDHE_ECDSA_WITH_AES_256_CBC_SHA}, //nolint:gosec // The test offers CBC suites on purpose.
		}}
		c, err := d.DialContext(ctx, "tcp", tlsAddr)
		if err == nil {
			_ = c.Close() // Test cleanup.
			t.Fatal("a TLS 1.2 client offering only CBC cipher suites completed a handshake")
		}
	})

	// The last failure is counted as the client reads its alert, so
	// give the server a moment to finish.
	deadline := time.Now().Add(5 * time.Second)
	for s.counters.TLSHandshakeFailures.Load() < 5 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := s.counters.TLSHandshakeFailures.Load(); n != 5 {
		t.Errorf("%d failed handshakes were counted, want 5", n)
	}
	if out := logs.String(); strings.Contains(out, "WARN") {
		t.Errorf("failed handshakes were logged as warnings:\n%s", out)
	}

	cancel()
	if err := <-done; err != nil {
		t.Errorf("Run returned %v", err)
	}
}

// TestHandshakePanicClosesConnection checks that a panic while a
// connection's TLS handshake is completed ends that connection only, and
// is logged with its stack.
func TestHandshakePanicClosesConnection(t *testing.T) {
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	plainAddr, tlsAddr := freeAddr(t), freeAddr(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "skywave.toml")
	writeTOML(t, path, fmt.Sprintf("%q", plainAddr), fmt.Sprintf("[[server.listener]]\naddress = %q\ntls = true\n", tlsAddr)+
		certTable(t, dir, "a", x509.NewCertPool(), "stream.example.com"))
	s := serverAt(t, &logs, path)
	s.certs = nil // Looking up a certificate panics.
	_, done := start(ctx, t, s)
	for range 2 {
		d := tls.Dialer{Config: &tls.Config{ServerName: "stream.example.com", MinVersion: tls.VersionTLS12}}
		if c, err := d.DialContext(ctx, "tcp", tlsAddr); err == nil {
			_ = c.Close() // Test cleanup.
			t.Error("a handshake that panicked was completed")
		}
	}
	eventually.True(t, 5*time.Second, "both panics to be logged", func() bool {
		return strings.Count(logs.String(), "id=SW-HTTP-PANIC") == 2
	})
	if !strings.Contains(logs.String(), "stack=") {
		t.Errorf("the panic was logged without its stack:\n%s", logs.String())
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Run returned %v", err)
	}
}
