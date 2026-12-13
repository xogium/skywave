// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/config"
)

// sourceOnly is a configuration without an administrator.
const sourceOnly = `# Kept.
[mount_defaults]
source_password_hash = "$argon2id$v=19$m=65536,t=3,p=4$1ki0py4X1xGkBpOkpwEJNw$d0uflE7Mn7m0dNjbpYtk3So8iYdMHdTqGvgvnuS4DRE" # Kept too.
`

// setAdmin runs skywave set-admin-password on the file at path.
func setAdmin(path, stdin string, args ...string) (status int, stdout, stderr string) {
	var out, errs bytes.Buffer
	status = setAdminPassword(append([]string{"-config", path}, args...), strings.NewReader(stdin), false, &out, &errs, cheapParams)
	return status, out.String(), errs.String()
}

// verify checks that the file at path has the administrator user with
// password, and still starts with the text of sourceOnly.
func verify(t *testing.T, path, user, password string) {
	t.Helper()
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := auth.ParseHash(cfg.Admin.PasswordHash)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Admin.User != user || !h.Verify([]byte(password)) {
		t.Errorf("the administrator is %q, want %q, or the password does not match", cfg.Admin.User, user)
	}
	data, err := os.ReadFile(path) //nolint:gosec // A path in the test's own directory.
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(data), sourceOnly) {
		t.Errorf("the rest of the file changed:\n%s", data)
	}
}

func TestSetAdminPassword(t *testing.T) {
	path := filepath.Join(t.TempDir(), "skywave.toml")
	if err := os.WriteFile(path, []byte(sourceOnly), 0o600); err != nil {
		t.Fatal(err)
	}
	if status, _, stderr := setAdmin(path, "first\n"); status != exitOK {
		t.Fatalf("status %d: %s", status, stderr)
	}
	verify(t, path, "admin", "first")
	if status, _, stderr := setAdmin(path, "second\n", "-user", "boss"); status != exitOK {
		t.Fatalf("status %d: %s", status, stderr)
	}
	verify(t, path, "boss", "second")
	status, stdout, stderr := setAdmin(path, "", "-random")
	if status != exitOK {
		t.Fatalf("status %d: %s", status, stderr)
	}
	m := regexp.MustCompile(`(?m)^It is: (\S+)$`).FindStringSubmatch(stdout)
	if m == nil {
		t.Fatalf("the random password was not shown: %s", stdout)
	}
	verify(t, path, "boss", m[1])
}

// TestSetAdminPasswordRefusals checks that nothing is written when
// something is wrong.
func TestSetAdminPasswordRefusals(t *testing.T) {
	path := filepath.Join(t.TempDir(), "skywave.toml")
	for _, tt := range []struct {
		name, doc, stdin string
		args             []string
		status           int
		want             string
	}{
		{"no password", sourceOnly, "", nil, exitFailure, "no password"},
		{"bad user", sourceOnly, "pw\n", []string{"-user", "a:b"}, exitFailure, "must not contain a colon"},
		{"invalid configuration", "[server]\nnope = 1\n", "pw\n", nil, exitFailure, "nope"},
		{"inline table", "admin = { user = \"a\" }\n" + sourceOnly, "pw\n", nil, exitFailure, "by hand"},
		{"password as an argument", sourceOnly, "", []string{"secret"}, exitUsage, "not on the command line"},
	} {
		if err := os.WriteFile(path, []byte(tt.doc), 0o600); err != nil {
			t.Fatal(err)
		}
		status, _, stderr := setAdmin(path, tt.stdin, tt.args...)
		if status != tt.status || !strings.Contains(stderr, tt.want) {
			t.Errorf("%s: status %d, stderr %q", tt.name, status, stderr)
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != tt.doc { //nolint:gosec // As above.
			t.Errorf("%s: the file changed (%v)", tt.name, err)
		}
	}
}
