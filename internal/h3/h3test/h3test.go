// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package h3test makes HTTP/3 clients for tests, so that tests outside
// package h3 need not import a QUIC implementation either.
package h3test

import (
	"crypto/tls"
	"crypto/x509"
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
	}
	t.Cleanup(func() {
		if err := tr.Close(); err != nil {
			t.Errorf("closing the HTTP/3 client: %v", err)
		}
	})
	return &http.Client{Transport: tr}
}
