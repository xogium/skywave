// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/config"
)

// sample is the icecast.xml the converter's tests use.
const sample = "../../internal/icecastxml/testdata/icecast.xml"

// cheapHashes lowers the costs of the hashes import-icecast makes for
// the duration of the test.
func cheapHashes(t *testing.T) {
	t.Helper()
	saved := importHashParams
	importHashParams = auth.Params{Memory: 8, Time: 1, Threads: 1, SaltLen: 16, KeyLen: 32}
	t.Cleanup(func() { importHashParams = saved })
}

func TestImportIcecastToStandardOutput(t *testing.T) {
	cheapHashes(t)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"import-icecast", sample}, &stdout, &stderr); code != exitOK {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if _, err := config.Parse("out.toml", stdout.Bytes()); err != nil {
		t.Fatalf("the output is not a valid configuration: %v", err)
	}
	errs := stderr.String()
	for _, want := range []string{
		sample + ":17: Plain-text password: <source-password> holds a password in plain text.",
		sample + ":65: <dump-file> was not translated: Skywave does not record streams.",
		"name that file in relay_password_file",
		"and 5 about passwords that " + sample + " holds in plain text.",
		"Read the warnings, then run skywave check on the result.",
	} {
		if !strings.Contains(errs, want) {
			t.Errorf("standard error lacks %q:\n%s", want, errs)
		}
	}
	if strings.Contains(stdout.String()+errs, "secret") {
		t.Error("a password was printed")
	}
}

func TestImportIcecastToFiles(t *testing.T) {
	cheapHashes(t)
	dir := t.TempDir()
	out := filepath.Join(dir, "skywave.toml")
	var stdout, stderr bytes.Buffer
	if code := run([]string{"import-icecast", "-output", out, sample}, &stdout, &stderr); code != exitOK {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("standard output holds %q", stdout.String())
	}
	cfg, err := config.Load(out)
	if err != nil {
		t.Fatal(err)
	}
	password := filepath.Join(dir, "skywave-relay-news-relay.password")
	for _, p := range []string{out, password} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Errorf("%s has mode %v, want 0600", p, info.Mode().Perm())
		}
	}
	data, err := os.ReadFile(password) //nolint:gosec // A file the test wrote in its temporary directory.
	if err != nil || string(data) != "pull-secret\n" {
		t.Errorf("the relay password file holds %q, %v", data, err)
	}
	for _, m := range cfg.Mounts {
		if m.Path == "/news-relay" && m.RelayPasswordFile != password {
			t.Errorf("relay_password_file resolves to %s, want %s", m.RelayPasswordFile, password)
		}
	}

	// A second run overwrites nothing.
	stderr.Reset()
	before, err := os.ReadFile(out) //nolint:gosec // A file the test wrote in its temporary directory.
	if err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"import-icecast", "-output", out, sample}, &stdout, &stderr); code != exitFailure ||
		!strings.Contains(stderr.String(), out+" already exists") {
		t.Errorf("exit %d: %s", code, stderr.String())
	}
	after, err := os.ReadFile(out) //nolint:gosec // A file the test wrote in its temporary directory.
	if err != nil || !bytes.Equal(before, after) {
		t.Error("the existing output was changed")
	}

	// Nor does a run whose relay password file alone exists.
	other := filepath.Join(dir, "skywave.conf")
	if code := run([]string{"import-icecast", "-output", other, sample}, &stdout, &stderr); code != exitFailure {
		t.Errorf("exit %d with an existing password file", code)
	}
	if _, err := os.Stat(other); !os.IsNotExist(err) {
		t.Errorf("%s was written although a file beside it exists: %v", other, err)
	}
}

func TestImportIcecastRefusals(t *testing.T) {
	cheapHashes(t)
	dir := t.TempDir()
	notIcecast := filepath.Join(dir, "rss.xml")
	if err := os.WriteFile(notIcecast, []byte("<rss/>"), 0o600); err != nil {
		t.Fatal(err)
	}
	incomplete := filepath.Join(dir, "incomplete.xml")
	if err := os.WriteFile(incomplete, []byte("<icecast><listen-socket><port>8000</port></listen-socket></icecast>"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		args []string
		code int
		text string
	}{
		{[]string{}, exitUsage, "needs one argument"},
		{[]string{"a.xml", "b.xml"}, exitUsage, "needs one argument"},
		{[]string{filepath.Join(dir, "missing.xml")}, exitFailure, "could not open"},
		{[]string{notIcecast}, exitFailure, "not an Icecast configuration"},
		{[]string{incomplete}, exitFailure, "Skywave refuses the result as it is"},
	} {
		var stdout, stderr bytes.Buffer
		code := run(append([]string{"import-icecast"}, c.args...), &stdout, &stderr)
		if code != c.code || !strings.Contains(stderr.String(), c.text) {
			t.Errorf("%q: exit %d, want %d with %q:\n%s", c.args, code, c.code, c.text, stderr.String())
		}
	}
}

// TestImportIcecastFromStandardInput checks that - reads icecast.xml
// from standard input, to standard output and to files, so that root can
// read a file only it may read with cat and leave the conversion to
// another user.
func TestImportIcecastFromStandardInput(t *testing.T) {
	cheapHashes(t)
	xml, err := os.ReadFile(sample)
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := importIcecast([]string{"-"}, bytes.NewReader(xml), &stdout, &stderr); code != exitOK {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if _, err := config.Parse("out.toml", stdout.Bytes()); err != nil {
		t.Fatalf("the output is not a valid configuration: %v", err)
	}
	for _, want := range []string{
		"standard input:17: Plain-text password: <source-password> holds a password in plain text.",
		"skywave import-icecast converted standard input, with",
	} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("standard error lacks %q:\n%s", want, stderr.String())
		}
	}

	dir := t.TempDir()
	out := filepath.Join(dir, "skywave.toml")
	stdout.Reset()
	stderr.Reset()
	if code := importIcecast([]string{"-output", out, "-"}, bytes.NewReader(xml), &stdout, &stderr); code != exitOK {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("with -output, standard output got %q", stdout.String())
	}
	if _, err := config.Load(out); err != nil {
		t.Errorf("the written configuration does not load: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "skywave-relay-news-relay.password")); err != nil {
		t.Errorf("a relay's password was not written beside the configuration from standard input: %v", err)
	}

	stderr.Reset()
	big := bytes.NewReader(make([]byte, 2<<20))
	if code := importIcecast([]string{"-"}, big, io.Discard, &stderr); code != exitFailure || !strings.Contains(stderr.String(), "standard input is larger than") {
		t.Errorf("an oversized standard input: exit %d, %q", code, stderr.String())
	}
}
