// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/xogium/skywave/internal/auth"
)

// TestGenerateKey checks that generate-key writes a key that serve and
// sign-url take, keeps it to its owner and off the screen, and never
// replaces a file.
func TestGenerateKey(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "url.key")
	var stdout, stderr bytes.Buffer
	if status := runGenerateKey([]string{"-key-file", keyFile}, &stdout, &stderr); status != exitOK {
		t.Fatalf("status = %d, stderr: %s", status, stderr.String())
	}
	key, err := auth.LoadURLKey(keyFile)
	if err != nil {
		t.Fatalf("the key written is refused: %v", err)
	}
	if out := stdout.String() + stderr.String(); strings.Contains(out, string(key)) || !strings.Contains(out, keyFile) {
		t.Errorf("printed %q, want the file's name and not the key", out)
	}
	info, err := os.Stat(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("the key file has mode %v, want 0600", info.Mode().Perm())
	}

	stdout.Reset()
	if status := runGenerateKey([]string{"-key-file", keyFile}, &stdout, &stderr); status != exitFailure || !strings.Contains(stderr.String(), "could not create") {
		t.Errorf("over an existing file: status %d, stderr %q", status, stderr.String())
	}
	if again, err := auth.LoadURLKey(keyFile); err != nil || !bytes.Equal(again, key) {
		t.Errorf("the existing key was changed (%v)", err)
	}

	stdout.Reset()
	stderr.Reset()
	if status := run([]string{"sign-url", "-key-file", keyFile, "/live"}, &stdout, &stderr); status != exitOK {
		t.Errorf("sign-url with the new key: status %d, stderr %q", status, stderr.String())
	}
}

func TestGenerateKeyErrors(t *testing.T) {
	for _, tt := range []struct {
		name   string
		args   []string
		status int
		want   string
	}{
		{"no file", nil, exitUsage, "needs -key-file"},
		{"an argument", []string{"url.key"}, exitUsage, "takes no arguments"},
		{"a missing directory", []string{"-key-file", filepath.Join(t.TempDir(), "missing", "url.key")}, exitFailure, "could not create"},
	} {
		var stdout, stderr bytes.Buffer
		if status := runGenerateKey(tt.args, &stdout, &stderr); status != tt.status || !strings.Contains(stderr.String(), tt.want) {
			t.Errorf("%s: status %d, stderr %q; want %d and %q", tt.name, status, stderr.String(), tt.status, tt.want)
		}
	}
}
