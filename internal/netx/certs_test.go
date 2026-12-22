// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package netx

import (
	"crypto/tls"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/netx/netxtest"
)

// writeTestCert writes a certificate for names in dir.
func writeTestCert(t *testing.T, dir, base string, names ...string) CertFiles {
	t.Helper()
	c, k := netxtest.WriteCert(t, dir, base, names...)
	return CertFiles{Certificate: c, Key: k}
}

// lockedBuffer is a log destination safe for concurrent use.
type lockedBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func nameOf(t *testing.T, c *Certs, server string) string {
	t.Helper()
	got, err := c.GetCertificate(&tls.ClientHelloInfo{ServerName: server})
	if err != nil {
		t.Fatal(err)
	}
	return got.Leaf.DNSNames[0]
}

func TestCertsChooseByName(t *testing.T) {
	dir := t.TempDir()
	set, err := LoadCerts([]CertFiles{
		writeTestCert(t, dir, "a", "stream.example.com"),
		writeTestCert(t, dir, "b", "*.example.net", "example.net"),
	})
	if err != nil {
		t.Fatal(err)
	}
	c := NewCerts(slog.New(slog.DiscardHandler))
	c.Set(set)
	for server, want := range map[string]string{
		"stream.example.com":  "stream.example.com",
		"STREAM.example.com.": "stream.example.com",
		"radio.example.net":   "*.example.net",
		"example.net":         "*.example.net",
		"a.b.example.net":     "stream.example.com", // A wildcard covers one label.
		"other.example.org":   "stream.example.com",
		"":                    "stream.example.com",
	} {
		if got := nameOf(t, c, server); got != want {
			t.Errorf("a client asking for %q got the certificate for %q, want %q", server, got, want)
		}
	}
}

func TestCertsLoadErrors(t *testing.T) {
	dir := t.TempDir()
	good := writeTestCert(t, dir, "a", "stream.example.com")
	other := writeTestCert(t, dir, "b", "other.example.com")
	if err := os.WriteFile(filepath.Join(dir, "empty.crt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, files := range map[string]CertFiles{
		"missing certificate": {Certificate: filepath.Join(dir, "none.crt"), Key: good.Key},
		"missing key":         {Certificate: good.Certificate, Key: filepath.Join(dir, "none.key")},
		"wrong key":           {Certificate: good.Certificate, Key: other.Key},
		"empty certificate":   {Certificate: filepath.Join(dir, "empty.crt"), Key: good.Key},
	} {
		if _, err := LoadCerts([]CertFiles{good, files}); err == nil {
			t.Errorf("%s: LoadCerts succeeded", name)
		}
	}
	if _, err := NewCerts(slog.New(slog.DiscardHandler)).GetCertificate(&tls.ClientHelloInfo{}); err == nil {
		t.Error("GetCertificate without certificates succeeded")
	}
}

func TestCertsReloadChangedFiles(t *testing.T) {
	dir := t.TempDir()
	files := writeTestCert(t, dir, "a", "old.example.com")
	set, err := LoadCerts([]CertFiles{files})
	if err != nil {
		t.Fatal(err)
	}
	var logs lockedBuffer
	c := NewCerts(slog.New(slog.NewTextHandler(&logs, nil)))
	c.Set(set)

	c.Check()
	if strings.Contains(logs.String(), "Reloaded") {
		t.Error("Check reloaded files that did not change")
	}

	// A renewal that has written the certificate but not yet its key
	// fails, and the old certificate stays, logged once.
	next := writeTestCert(t, t.TempDir(), "n", "new.example.com")
	copyFile(t, next.Certificate, files.Certificate)
	future := time.Now().Add(time.Minute)
	if err := os.Chtimes(files.Certificate, future, future); err != nil {
		t.Fatal(err)
	}
	c.Check()
	c.Check()
	if got := strings.Count(logs.String(), "SW-TLS-RELOAD-FAILED"); got != 1 {
		t.Errorf("a mismatched pair was logged %d times, want once:\n%s", got, logs.String())
	}
	if got := nameOf(t, c, ""); got != "old.example.com" {
		t.Errorf("after a failed reload the certificate is for %q, want the old one", got)
	}

	// Once the key is written too, the new certificate is used.
	copyFile(t, next.Key, files.Key)
	later := future.Add(time.Minute)
	if err := os.Chtimes(files.Key, later, later); err != nil {
		t.Fatal(err)
	}
	c.Check()
	if got := nameOf(t, c, ""); got != "new.example.com" {
		t.Errorf("after the renewal the certificate is for %q, want the new one", got)
	}
	if !strings.Contains(logs.String(), "Reloaded a TLS certificate whose files changed.") {
		t.Errorf("the reload was not logged:\n%s", logs.String())
	}
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	b, err := os.ReadFile(from) //nolint:gosec // A file the test wrote.
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, b, 0o600); err != nil { //nolint:gosec // A path in the test's temporary directory.
		t.Fatal(err)
	}
}

// TestCertsWarnOfExpiry checks that a certificate which expires soon, and
// one that has expired, are logged once each, and again only when loaded
// anew.
func TestCertsWarnOfExpiry(t *testing.T) {
	var out lockedBuffer
	c := NewCerts(slog.New(slog.NewTextHandler(&out, nil)))
	set, err := LoadCerts([]CertFiles{writeTestCert(t, t.TempDir(), "a", "stream.example.com")})
	if err != nil {
		t.Fatal(err)
	}
	c.Set(set)
	certs, leaf := *c.certs.Load(), set.certs[0].tls.Leaf
	c.Expiries(func(file string, at time.Time) {
		if file != set.certs[0].files.Certificate || !at.Equal(leaf.NotAfter) {
			t.Errorf("%s is said to expire at %v, want %v", file, at, leaf.NotAfter)
		}
	})
	count := func() [2]int {
		return [2]int{strings.Count(out.String(), "id=SW-TLS-CERTIFICATE-EXPIRING"), strings.Count(out.String(), "id=SW-TLS-CERTIFICATE-EXPIRED")}
	}
	// It is valid for two hours, so the notice is 20 minutes.
	for _, tt := range []struct {
		left time.Duration
		want [2]int
	}{{time.Hour, [2]int{0, 0}}, {19 * time.Minute, [2]int{1, 0}}, {18 * time.Minute, [2]int{1, 0}}, {-time.Second, [2]int{1, 1}}, {-time.Hour, [2]int{1, 1}}} {
		c.mu.Lock()
		c.checkExpiry(certs, leaf.NotAfter.Add(-tt.left))
		c.mu.Unlock()
		if got := count(); got != tt.want {
			t.Errorf("with %v left, %v warnings of expiry and of having expired were logged in all, want %v:\n%s", tt.left, got, tt.want, out.String())
		}
	}
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for days, want := range map[int]time.Duration{90: 14 * 24 * time.Hour, 3650: 14 * 24 * time.Hour, 6: 24 * time.Hour} {
		if got := expiryNotice(from, from.AddDate(0, 0, days)); got != want {
			t.Errorf("a certificate valid for %d days is warned of %v before, want %v", days, got, want)
		}
	}
}
