// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/config"
)

// cheapParams are hash costs for tests.
var cheapParams = auth.Params{Memory: 8, Time: 1, Threads: 1, SaltLen: 16, KeyLen: 32}

func TestConfigWritesAFileThatPassesCheck(t *testing.T) {
	path := filepath.Join(t.TempDir(), "skywave.toml")
	var stdout, stderr bytes.Buffer
	if status := configure([]string{"-config", path}, strings.NewReader(strings.Repeat("\n", 20)), &stdout, &stderr, cheapParams); status != exitOK {
		t.Fatalf("status %d: %s", status, stderr.String())
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if mode := info.Mode().Perm(); mode&0o007 != 0 {
			t.Errorf("the file has mode %o; others must not read it", mode)
		}
	}
	var checked bytes.Buffer
	if status := run([]string{"check", "-config", path}, &checked, &checked); status != exitOK {
		t.Errorf("skywave check refuses the file:\n%s", checked.String())
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	for who, hash := range map[string]string{"The administrator's password": cfg.Admin.PasswordHash, "The source password": cfg.MountDefaults.SourcePasswordHash} {
		m := regexp.MustCompile(who + ` is: (\S+)\n`).FindStringSubmatch(stdout.String())
		if m == nil {
			t.Errorf("%s was not shown", who)
			continue
		}
		h, err := auth.ParseHash(hash)
		if err != nil {
			t.Fatal(err)
		}
		if !h.Verify([]byte(m[1])) {
			t.Errorf("%s shown is not the one the file holds a hash of", who)
		}
	}
	if !strings.Contains(stdout.String(), "Start Skywave with: skywave serve -config "+path+"\n") {
		t.Error("the output does not say how to start Skywave")
	}

	// A second run must leave the file alone.
	before, err := os.ReadFile(path) //nolint:gosec // A path in the test's own directory.
	if err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if status := configure([]string{"-config", path}, strings.NewReader(strings.Repeat("\n", 20)), &stdout, &stderr, cheapParams); status != exitFailure {
		t.Errorf("a second run returned %d", status)
	}
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), "already exists") {
		t.Errorf("a second run asked %q and said %q", stdout.String(), stderr.String())
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) { //nolint:gosec // As above.
		t.Errorf("a second run changed the file (%v)", err)
	}
}

// TestConfigWritesNothingWhenStopped checks that input that ends early
// and a declined confirmation leave no file and show no password.
func TestConfigWritesNothingWhenStopped(t *testing.T) {
	for name, input := range map[string]string{
		"early end": "all\n8000\n",
		"declined":  strings.Repeat("\n", 15) + strings.Repeat("no\n", 5),
	} {
		path := filepath.Join(t.TempDir(), "skywave.toml")
		var stdout, stderr bytes.Buffer
		if status := configure([]string{"-config", path}, strings.NewReader(input), &stdout, &stderr, cheapParams); status != exitFailure {
			t.Errorf("%s: status %d", name, status)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s: the file exists (%v)", name, err)
		}
		if strings.Contains(stdout.String(), "password is:") || !strings.Contains(stderr.String(), "wrote nothing") {
			t.Errorf("%s: printed %q and %q", name, stdout.String(), stderr.String())
		}
	}
}

// TestConfigReadsNamedFiles checks that a file that cannot be used is
// refused at its question, relative to the configuration's directory.
func TestConfigReadsNamedFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("not audio"), 0o600); err != nil {
		t.Fatal(err)
	}
	answers := []string{"", "", "yes", "missing.crt", "missing.key", "", "", "no", "", "", "yes", "/live", "", "", "", "file", "notes.txt", "", "no", "yes"}
	var stdout, stderr bytes.Buffer
	if status := configure([]string{"-config", filepath.Join(dir, "skywave.toml")}, strings.NewReader(strings.Join(answers, "\n")+"\n"), &stdout, &stderr, cheapParams); status != exitOK {
		t.Fatalf("status %d: %s\n%s", status, stderr.String(), stdout.String())
	}
	for _, want := range []string{filepath.Join(dir, "missing.crt"), filepath.Join(dir, "notes.txt")} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("the questions do not say why %s cannot be used", want)
		}
	}
}

func TestConfigCommandLine(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "none", "skywave.toml")
	for _, tt := range []struct {
		args   []string
		status int
		want   string
	}{
		{[]string{"extra"}, exitUsage, "takes no arguments"},
		{[]string{"-unknown"}, exitUsage, "not defined"},
		{[]string{"-h"}, exitOK, "Usage: skywave config"},
		{[]string{"-config", missing}, exitFailure, "could not find the directory"},
	} {
		var stdout, stderr bytes.Buffer
		if status := configure(tt.args, strings.NewReader(""), &stdout, &stderr, cheapParams); status != tt.status {
			t.Errorf("%q: status %d, want %d", tt.args, status, tt.status)
		}
		if !strings.Contains(stderr.String(), tt.want) {
			t.Errorf("%q: stderr lacks %q: %s", tt.args, tt.want, stderr.String())
		}
	}
}
