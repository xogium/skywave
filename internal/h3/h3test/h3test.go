// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package h3test makes HTTP/3 clients for tests, so that tests outside
// package h3 need not import a QUIC implementation either.
package h3test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
)

// Client returns an HTTP client that sends every request over HTTP/3,
// trusting the certificates in roots for serverName, or for the URL's
// host when serverName is empty. Its connections are closed when the
// test ends.
func Client(t testing.TB, roots *x509.CertPool, serverName string) *http.Client {
	t.Helper()
	return ClientTLS(t, &tls.Config{RootCAs: roots, ServerName: serverName, MinVersion: tls.VersionTLS13})
}

// ClientTLS returns an HTTP client that sends every request over HTTP/3
// with the TLS settings conf. Its connections are closed when the test
// ends.
func ClientTLS(t testing.TB, conf *tls.Config) *http.Client {
	t.Helper()
	tr := &http3.Transport{
		TLSClientConfig: conf,
		QUICConfig:      &quic.Config{HandshakeIdleTimeout: 5 * time.Second, MaxIdleTimeout: 30 * time.Second},
		Dial:            dialLoopback,
	}
	t.Cleanup(func() {
		if err := tr.Close(); err != nil {
			t.Errorf("closing the HTTP/3 client: %v", err)
		}
	})
	return &http.Client{Transport: tr}
}

// dialLoopback connects to addr from a socket bound to the loopback
// address of its family. The HTTP/3 implementation's own sockets are
// bound to no address, and macOS may give such a one a port that another
// socket has on the loopback address, which then gets all its packets.
func dialLoopback(ctx context.Context, addr string, tlsConf *tls.Config, conf *quic.Config) (*quic.Conn, error) {
	to, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		return nil, err
	}
	network, from := "udp4", net.IPv4(127, 0, 0, 1)
	if to.IP.To4() == nil {
		network, from = "udp6", net.IPv6loopback
	}
	sock, err := net.ListenUDP(network, &net.UDPAddr{IP: from})
	if err != nil {
		return nil, err
	}
	tr := &quic.Transport{Conn: sock}
	release := func() {
		_ = tr.Close()   // The connection has ended, or never began.
		_ = sock.Close() // Nothing uses it any more.
	}
	c, err := tr.Dial(ctx, to, tlsConf, conf)
	if err != nil {
		release()
		return nil, err
	}
	context.AfterFunc(c.Context(), release) //nolint:contextcheck // The connection outlives ctx.
	return c, nil
}
