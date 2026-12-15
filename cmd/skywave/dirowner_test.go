// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"runtime"
	"strings"
	"testing"
)

// TestWritesOnlyAsTheDirectoryOwner checks that the commands that write
// next to a configuration refuse a directory that belongs to another
// user, here root's /, and write nothing, and that they write in one of
// the user's own.
func TestWritesOnlyAsTheDirectoryOwner(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory of another user than the one running the test")
	}
	const theirs = "/skywave-test-never-made.toml"
	check := func(name string, status int, stderr string) {
		t.Helper()
		if status != exitFailure || !strings.Contains(stderr, "belongs to the user root, but this command runs as") || !strings.Contains(stderr, "sudo -u root") {
			t.Errorf("%s in a directory of root's: status %d, stderr %q", name, status, stderr)
		}
		if _, err := os.Lstat(theirs); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s made %s, or it cannot be described: %v", name, theirs, err)
		}
	}
	var stderr bytes.Buffer
	status := configure([]string{"-config", theirs}, strings.NewReader(""), new(bytes.Buffer), &stderr, importHashParams)
	check("skywave config", status, stderr.String())
	stderr.Reset()
	status = setAdminPassword([]string{"-config", "/etc/hosts"}, strings.NewReader("new-password\n"), false, new(bytes.Buffer), &stderr, importHashParams)
	check("skywave set-admin-password", status, stderr.String())
	stderr.Reset()
	status = run([]string{"import-icecast", "-output", theirs, sample}, new(bytes.Buffer), &stderr)
	check("skywave import-icecast", status, stderr.String())

	mine := t.TempDir() + "/skywave.toml"
	stderr.Reset()
	if status := run([]string{"import-icecast", "-output", mine, sample}, new(bytes.Buffer), &stderr); status != exitOK {
		t.Errorf("import-icecast in the user's own directory: status %d, stderr %q", status, stderr.String())
	}
}
