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
	"net/netip"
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
		if err := rc.Control(func(fd uintptr) { serr = setReceiveBuffer(fd, 4096) }); err != nil {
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
	// The source and the client.
	open := func() int { return s.limits.Load().perAddress.Count(netip.MustParseAddr("127.0.0.1")) }
	if n := open(); n != 2 {
		t.Fatalf("the server counts %d open connections, want 2", n)
	}
	// The client never reads again.
	eventually.True(t, 15*time.Second, "the stalled listener to be disconnected", func() bool { return s.stream.Listeners() == 0 })
	// The stream's reset leaves the connection's frame writer blocked on
	// the full socket; the connection must be closed too, while the client
	// still reads nothing. The system may take a little more data after
	// all and let the reset through, which leaves nothing to write and the
	// connection merely idle, so the client asks for the stream again until
	// the socket is full for good.
	stream, asked := uint32(1), time.Now()
	eventually.True(t, 15*time.Second, "the stalled connection to be closed", func() bool {
		if s.stream.Listeners() == 0 && time.Since(asked) > 500*time.Millisecond {
			stream, asked = stream+2, time.Now()
			_, _ = c.Write(h2Frame(nil, h2Headers, h2EndStream|h2EndHeaders, stream, h2Request("stream.example.com", "/live"))) // It may be closed by now.
		}
		return open() == 1
	})
}
