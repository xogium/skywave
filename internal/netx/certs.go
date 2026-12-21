// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package netx

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xogium/skywave/internal/observe"
)

// CertFiles names the PEM files of one certificate and its key.
type CertFiles struct {
	Certificate, Key string
}

// cert is one loaded certificate.
type cert struct {
	files CertFiles
	tls   *tls.Certificate
	// names are the DNS names the certificate is valid for, in lower
	// case; a wildcard name starts with "*.".
	names []string
	// stamp describes both files as last loaded or last tried.
	stamp string
}

// Certs holds the certificates TLS listeners present, chosen by the
// name a client asks for, and reloads them when their files change.
// Handshakes read it without locking.
type Certs struct {
	certs atomic.Pointer[[]*cert]
	// mu serializes Set and Check, which replace certs.
	mu sync.Mutex
	// failed holds, by certificate file, the stamp of files that failed
	// to load, so that the same failure is logged once.
	failed map[string]string
	// warned holds, by certificate file, the message ID of the last
	// warning about its expiry, so that each is logged once.
	warned map[string]string
	log    *slog.Logger
}

// NewCerts returns an empty Certs that logs to log.
func NewCerts(log *slog.Logger) *Certs {
	c := &Certs{failed: make(map[string]string), warned: make(map[string]string), log: log}
	c.certs.Store(&[]*cert{})
	return c
}

// CertSet is a loaded set of certificates, ready for Set.
type CertSet struct {
	certs []*cert
}

// LoadCerts loads every certificate in files, in order. It fails if any
// cannot be loaded.
func LoadCerts(files []CertFiles) (*CertSet, error) {
	set := &CertSet{}
	for _, f := range files {
		c, err := loadCert(f)
		if err != nil {
			return nil, err
		}
		set.certs = append(set.certs, c)
	}
	return set, nil
}

// Set makes set the certificates in use, for handshakes from now on.
func (c *Certs) Set(set *CertSet) {
	c.mu.Lock()
	defer c.mu.Unlock()
	certs := slices.Clone(set.certs)
	c.certs.Store(&certs)
	clear(c.failed)
	clear(c.warned)
	for _, ce := range certs {
		c.log.Info("Loaded a TLS certificate.", "certificate_file", ce.files.Certificate, "names", ce.names, "expires", ce.tls.Leaf.NotAfter.UTC().Format(time.RFC3339))
	}
	c.checkExpiry(certs, time.Now())
}

// Expiries calls f with the certificate file and the expiry time of each
// certificate in use.
func (c *Certs) Expiries(f func(file string, at time.Time)) {
	for _, ce := range *c.certs.Load() {
		f(ce.files.Certificate, ce.tls.Leaf.NotAfter)
	}
}

// expiryNotice returns how long before it expires a certificate valid
// from notBefore to notAfter is warned of: 14 days, or a sixth of its
// lifetime when that is shorter, by when any renewal should have run.
func expiryNotice(notBefore, notAfter time.Time) time.Duration {
	return min(14*24*time.Hour, notAfter.Sub(notBefore)/6)
}

// checkExpiry logs each certificate of certs that expires soon at now, or
// has expired, once each. c.mu must be held.
func (c *Certs) checkExpiry(certs []*cert, now time.Time) {
	for _, ce := range certs {
		leaf, file := ce.tls.Leaf, ce.files.Certificate
		id := ""
		switch {
		case now.After(leaf.NotAfter):
			id = "SW-TLS-CERTIFICATE-EXPIRED"
		case leaf.NotAfter.Sub(now) < expiryNotice(leaf.NotBefore, leaf.NotAfter):
			id = "SW-TLS-CERTIFICATE-EXPIRING"
		}
		if c.warned[file] == id {
			continue
		}
		c.warned[file] = id
		expires := leaf.NotAfter.UTC().Format(time.RFC3339)
		switch id {
		case "SW-TLS-CERTIFICATE-EXPIRED":
			c.log.Error("A TLS certificate has expired, so players and browsers refuse to connect to the names it is for.",
				observe.ID("SW-TLS-CERTIFICATE-EXPIRED"), "certificate_file", file, "names", ce.names, "expires", expires)
		case "SW-TLS-CERTIFICATE-EXPIRING":
			c.log.Warn("A TLS certificate expires soon and its files have not been renewed.",
				observe.ID("SW-TLS-CERTIFICATE-EXPIRING"), "certificate_file", file, "names", ce.names, "expires", expires)
		}
	}
}

// Len returns how many certificates are in use.
func (c *Certs) Len() int { return len(*c.certs.Load()) }

// GetCertificate returns the certificate for the name hello asks for:
// the first whose names match it, or the first certificate when none
// does or the client asks for no name.
func (c *Certs) GetCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	certs := *c.certs.Load()
	if len(certs) == 0 {
		return nil, errors.New("no TLS certificate is configured")
	}
	name := strings.ToLower(strings.TrimSuffix(hello.ServerName, "."))
	if name != "" {
		for _, ce := range certs {
			if matches(ce.names, name) {
				return ce.tls, nil
			}
		}
	}
	return certs[0].tls, nil
}

// matches reports whether name is one of names, or matches a wildcard
// name in its first label.
func matches(names []string, name string) bool {
	for _, n := range names {
		if n == name {
			return true
		}
		if rest, ok := strings.CutPrefix(n, "*."); ok {
			if _, after, found := strings.Cut(name, "."); found && after == rest {
				return true
			}
		}
	}
	return false
}

// Check reloads every certificate whose files changed since they were
// last loaded. A certificate that fails to load keeps its old version
// and is logged once for each change of its files. It also logs those
// that expire soon or have expired.
func (c *Certs) Check() {
	c.mu.Lock()
	defer c.mu.Unlock()
	certs := *c.certs.Load()
	var next []*cert
	for i, ce := range certs {
		s, err := stamp(ce.files)
		if err == nil && s == ce.stamp {
			continue
		}
		if err == nil {
			var loaded *cert
			loaded, err = loadCert(ce.files)
			if err == nil {
				if next == nil {
					next = slices.Clone(certs)
				}
				next[i] = loaded
				delete(c.failed, ce.files.Certificate)
				c.log.Info("Reloaded a TLS certificate whose files changed.", "certificate_file", ce.files.Certificate, "names", loaded.names, "expires", loaded.tls.Leaf.NotAfter.UTC().Format(time.RFC3339))
				continue
			}
		}
		key := err.Error()
		if s != "" {
			key = s
		}
		if c.failed[ce.files.Certificate] == key {
			continue
		}
		c.failed[ce.files.Certificate] = key
		c.log.Warn("A TLS certificate's files changed but could not be loaded, so the certificate loaded before stays in use.",
			observe.ID("SW-TLS-RELOAD-FAILED"), "certificate_file", ce.files.Certificate, "key_file", ce.files.Key, "error", err)
	}
	if next != nil {
		c.certs.Store(&next)
		certs = next
	}
	c.checkExpiry(certs, time.Now())
}

// Watch calls Check every interval until ctx ends.
func (c *Certs) Watch(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.Check()
		}
	}
}

// loadCert loads one certificate and its key.
func loadCert(f CertFiles) (*cert, error) {
	s, err := stamp(f)
	if err != nil {
		return nil, err
	}
	pair, err := tls.LoadX509KeyPair(f.Certificate, f.Key)
	if err != nil {
		return nil, fmt.Errorf("could not load the TLS certificate %s with the key %s: %w", f.Certificate, f.Key, err)
	}
	if pair.Leaf == nil {
		return nil, fmt.Errorf("the TLS certificate %s holds no certificate", f.Certificate)
	}
	names := make([]string, 0, len(pair.Leaf.DNSNames))
	for _, n := range pair.Leaf.DNSNames {
		names = append(names, strings.ToLower(n))
	}
	return &cert{files: f, tls: &pair, names: names, stamp: s}, nil
}

// stamp describes the size and modification time of both files, so that
// a change to either is noticed.
func stamp(f CertFiles) (string, error) {
	var b strings.Builder
	for _, name := range []string{f.Certificate, f.Key} {
		fi, err := os.Stat(name)
		if err != nil {
			return "", fmt.Errorf("could not read the TLS file %s: %w", name, err)
		}
		fmt.Fprintf(&b, "%d %d;", fi.Size(), fi.ModTime().UnixNano())
	}
	return b.String(), nil
}
