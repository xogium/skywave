// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/auth"
)

func TestSignURL(t *testing.T) {
	key := auth.NewURLKey()
	keyFile := filepath.Join(t.TempDir(), "url.key")
	if err := os.WriteFile(keyFile, []byte(key+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	var stdout, stderr bytes.Buffer
	status := signURL([]string{"-key-file", keyFile, "-valid", "2h", "https://example.com:8443/live?player=web&sig=old"}, now, &stdout, &stderr)
	if status != exitOK {
		t.Fatalf("status = %d, stderr: %s", status, stderr.String())
	}
	out := strings.TrimSuffix(stdout.String(), "\n")
	u, err := url.Parse(out)
	if err != nil {
		t.Fatalf("output %q is not a URL: %v", out, err)
	}
	if u.Scheme != "https" || u.Host != "example.com:8443" || u.Path != "/live" || u.Query().Get("player") != "web" {
		t.Errorf("the URL lost a part: %s", out)
	}
	if got := u.Query().Get(auth.ExpiresParam); got != "1800007200" {
		t.Errorf("expires = %s, want 1800007200", got)
	}
	if got := auth.CheckURL([]byte(key), "/live", u.Query(), now.Add(2*time.Hour)); got != auth.URLValid {
		t.Errorf("the printed URL checks as %d, want valid", got)
	}
	if strings.Contains(out+stderr.String(), key) {
		t.Error("the key was printed")
	}

	stdout.Reset()
	if status := signURL([]string{"-key-file", keyFile, "/radio/backup.ogg"}, now, &stdout, &stderr); status != exitOK {
		t.Fatalf("a bare path: status %d, stderr: %s", status, stderr.String())
	}
	if !strings.HasPrefix(stdout.String(), "/radio/backup.ogg?expires=1800086400&sig=") {
		t.Errorf("a bare path printed %q", stdout.String())
	}
}

func TestSignURLErrors(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "url.key")
	if err := os.WriteFile(keyFile, []byte("a phrase that somebody made up for this"), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name   string
		args   []string
		status int
		want   string
	}{
		{"no argument", []string{"-key-file", keyFile}, exitUsage, "exactly one argument"},
		{"no key file", []string{"/live"}, exitUsage, "needs -key-file"},
		{"zero validity", []string{"-key-file", keyFile, "-valid", "0s", "/live"}, exitUsage, "-valid must be greater than 0s"},
		{"not a mount path", []string{"-key-file", keyFile, "https://example.com/"}, exitUsage, "is not a mount path"},
		{"a made-up key", []string{"-key-file", keyFile, "/live"}, exitFailure, "does not hold a key made by skywave generate-key"},
	}
	for _, tt := range tests {
		var stdout, stderr bytes.Buffer
		if status := signURL(tt.args, time.Now(), &stdout, &stderr); status != tt.status || !strings.Contains(stderr.String(), tt.want) {
			t.Errorf("%s: status %d, stderr %q; want %d and %q", tt.name, status, stderr.String(), tt.status, tt.want)
		}
		if stdout.Len() != 0 {
			t.Errorf("%s: printed %q", tt.name, stdout.String())
		}
	}
}
