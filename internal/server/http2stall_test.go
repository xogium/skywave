// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/auth/authtest"
	"github.com/xogium/skywave/internal/eventually"
	"github.com/xogium/skywave/internal/observe/observetest"
)

// TestHTTP2StalledListener checks that an HTTP/2 client that opens a
// large flow-control window, asks for a stream and stops reading its
// connection is disconnected after listener_write_timeout, connection
// and all: once its socket is full, the connection's frame writer
// blocks, and a stream's write deadline ends the listener but not that.
func TestHTTP2StalledListener(t *testing.T) {
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	plainAddr, tlsAddr := freeAddr(t), freeAddr(t)
	dir := t.TempDir()
	pool := x509.NewCertPool()
	hash := authtest.Hash(t, "secret")
	path := filepath.Join(dir, "skywave.toml")
	tables := "listener_write_timeout = \"1s\"\n" + fmt.Sprintf("[[server.listener]]\naddress = %q\ntls = true\nhttp2 = true\n", tlsAddr) +
		certTable(t, dir, "a", pool, "stream.example.com") +
		fmt.Sprintf("[[mount]]\npath = \"/live\"\nsource_password_hash = %q\n", hash)
	writeTOML(t, path, fmt.Sprintf("%q", plainAddr), tables)
	s := serverAt(t, &logs, path)
	_, done := start(ctx, t, s)
	defer func() {
		cancel()
		if err := wait(t, done); err != nil {
			t.Errorf("Run returned %v", err)
		}
	}()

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
	srcCtx, stopSrc := context.WithCancel(ctx)
	defer stopSrc()
	go func() {
		buf := make([]byte, 64<<10)
		for srcCtx.Err() == nil {
			if _, err := src.Write(buf); err != nil {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()

	small := &net.Dialer{Control: func(_, _ string, rc syscall.RawConn) error {
		var serr error
		if err := rc.Control(func(fd uintptr) { serr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF, 4096) }); err != nil {
			return err
		}
		return serr
	}}
	raw, err := small.DialContext(ctx, "tcp", tlsAddr)
	if err != nil {
		t.Fatal(err)
	}
	c := tls.Client(raw, &tls.Config{ServerName: "stream.example.com", RootCAs: pool, NextProtos: []string{"h2"}, MinVersion: tls.VersionTLS12})
	defer func() { _ = c.Close() }() // Test cleanup.
	if err := c.HandshakeContext(ctx); err != nil {
		t.Fatal(err)
	}
	// The largest windows RFC 9113 allows, so that flow control never
	// stops the server: only the full socket does.
	b := []byte("PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n")
	settings := binary.BigEndian.AppendUint16(nil, 4)
	settings = binary.BigEndian.AppendUint32(settings, 0x7fffffff)
	b = h2Frame(b, h2Settings, 0, 0, settings)
	b = h2Frame(b, 0x8, 0, 0, binary.BigEndian.AppendUint32(nil, 0x7fffffff-65535))
	b = h2Frame(b, h2Headers, h2EndStream|h2EndHeaders, 1, h2Request("stream.example.com", "/live"))
	if _, err := c.Write(b); err != nil {
		t.Fatal(err)
	}
	eventually.True(t, 5*time.Second, "the client to become a listener", func() bool { return s.stream.Listeners() == 1 })
	// The client never reads again.
	eventually.True(t, 15*time.Second, "the stalled listener to be disconnected", func() bool { return s.stream.Listeners() == 0 })
	// The stream's reset leaves the connection's frame writer blocked on
	// the full socket; the connection must be closed too. Reading what
	// is left then reaches its end, where an open connection would make
	// the read wait.
	time.Sleep(2 * time.Second)
	if err := c.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, c); isTimeout(err) {
		t.Errorf("the stalled connection is still open: %v", err)
	}
}

// isTimeout reports whether err is a deadline that passed.
func isTimeout(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}
