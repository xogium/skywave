// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"crypto/tls"
	"time"

	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/netx"
)

// certCheckInterval is how often the certificate files are checked for
// changes.
const certCheckInterval = time.Minute

// certFiles returns the certificate files cfg names.
func certFiles(cfg *config.Config) []netx.CertFiles {
	files := make([]netx.CertFiles, len(cfg.TLS.Certificates))
	for i, c := range cfg.TLS.Certificates {
		files[i] = netx.CertFiles{Certificate: c.CertificateFile, Key: c.KeyFile}
	}
	return files
}

// tlsConfig returns the TLS settings of a listening address that offers
// protos through ALPN, in order of preference: the server's current
// certificates, TLS 1.2 or later, and tls12Suites over TLS 1.2.
func (s *Server) tlsConfig(protos ...string) *tls.Config {
	return &tls.Config{
		GetCertificate: s.certs.GetCertificate,
		NextProtos:     protos,
		MinVersion:     tls.VersionTLS12,
		CipherSuites:   tls12Suites,
	}
}

// tls12Suites are the cipher suites offered over TLS 1.2: ECDHE key
// exchange with AES-GCM or ChaCha20-Poly1305 only. Go's defaults also
// include two CBC suites, whose MAC-then-encrypt construction is what
// attacks such as Lucky Thirteen target; every client that supports
// TLS 1.2 well also supports these. TLS 1.3 suites are not configurable
// and are all AEAD.
var tls12Suites = []uint16{
	tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
	tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
	tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256,
	tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
	tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
	tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256,
}
