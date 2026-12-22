// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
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
	if strings.Contains(stdout, "passkey") {
		t.Errorf("the command speaks of passkeys without server.state_dir: %s", stdout)
	}

	// The keys added with the password before go on working.
	withState := fmt.Sprintf("[server]\nstate_dir = %q\n", t.TempDir()) + sourceOnly
	if err := os.WriteFile(path, []byte(withState), 0o600); err != nil {
		t.Fatal(err)
	}
	if status, stdout, stderr := setAdmin(path, "third\n"); status != exitOK || !strings.Contains(stdout, "a passkey signs in without the password") {
		t.Errorf("status %d, output %q and %q, want a word on passkeys", status, stdout, stderr)
	}
}

// TestSetAdminPasswordTypedTwice checks that, when someone types the
// password, it is asked for twice, and that nothing is written when the
// two differ.
func TestSetAdminPasswordTypedTwice(t *testing.T) {
	path := filepath.Join(t.TempDir(), "skywave.toml")
	if err := os.WriteFile(path, []byte(sourceOnly), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(stdin string) (int, string) {
		var out, errs bytes.Buffer
		status := setAdminPassword([]string{"-config", path}, strings.NewReader(stdin), true, &out, &errs, cheapParams)
		return status, errs.String()
	}
	if status, stderr := run("first\nsecond\n"); status != exitFailure || !strings.Contains(stderr, "the two passwords typed differ") {
		t.Errorf("two different passwords gave status %d: %s", status, stderr)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != sourceOnly { //nolint:gosec // A path in the test's own directory.
		t.Errorf("the file changed after two different passwords: %v\n%s", err, data)
	}
	if status, stderr := run("first\nfirst\n"); status != exitOK || !strings.Contains(stderr, "Type it again") {
		t.Fatalf("status %d: %s", status, stderr)
	}
	verify(t, path, "admin", "first")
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

// readerFunc is an io.Reader that calls itself.
type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// TestSetAdminPasswordWhileFileChanges changes the file while the
// command waits for the password: an edit must stay, and a link to
// another file must not have that file replaced.
func TestSetAdminPasswordWhileFileChanges(t *testing.T) {
	dir := t.TempDir()
	path, other := filepath.Join(dir, "skywave.toml"), filepath.Join(t.TempDir(), "profile")
	write := func(path, data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(meanwhile func()) (int, string) {
		var out, errs bytes.Buffer
		typed := strings.NewReader("secret\n")
		once := sync.OnceFunc(meanwhile)
		stdin := readerFunc(func(p []byte) (int, error) { once(); return typed.Read(p) })
		status := setAdminPassword([]string{"-config", path}, stdin, false, &out, &errs, cheapParams)
		return status, errs.String()
	}
	write(path, sourceOnly)
	const edit = "listener_deny_from = [\"192.0.2.1\"]\n"
	if status, stderr := run(func() { write(path, sourceOnly+edit) }); status != exitOK {
		t.Fatalf("status %d: %s", status, stderr)
	}
	verify(t, path, "admin", "secret")
	if data, err := os.ReadFile(path); err != nil || !strings.Contains(string(data), edit) { //nolint:gosec // A path in the test's own directory.
		t.Errorf("the edit made meanwhile is gone (%v):\n%s", err, data)
	}
	write(other, "another file\n")
	status, _ := run(func() {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(other, path); err != nil {
			t.Skipf("no symbolic links here: %v", err)
		}
	})
	if data, err := os.ReadFile(other); status == exitOK || err != nil || string(data) != "another file\n" { //nolint:gosec // As above.
		t.Errorf("status %d, and the file the link leads to holds %q (%v)", status, data, err)
	}
}

// TestSetAdminPasswordLinkOut checks that a configuration file that is a
// link to a file in another directory is refused, whatever that file
// holds, and that the command writes only in the link's directory.
func TestSetAdminPasswordLinkOut(t *testing.T) {
	elsewhere := filepath.Join(t.TempDir(), "skywave.toml")
	valid := "server.listen = [\"127.0.0.1:8000\"]\n" + testDefaults
	if err := os.WriteFile(elsewhere, []byte(valid), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "skywave.toml")
	if err := os.Symlink(elsewhere, path); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	var stderr bytes.Buffer
	status := setAdminPassword([]string{"-config", path, "-random"}, strings.NewReader(""), false, new(bytes.Buffer), &stderr, cheapParams)
	if status != exitFailure || !strings.Contains(stderr.String(), "is a link to") || !strings.Contains(stderr.String(), "give the file's own path with -config") {
		t.Errorf("status %d, stderr %q", status, stderr.String())
	}
	if data, err := os.ReadFile(elsewhere); err != nil || string(data) != valid { //nolint:gosec // A path in the test's own directory.
		t.Errorf("the file the link leads to was changed (%v):\n%s", err, data)
	}

	// The file's own path works, and Landlock may write only there.
	got := fakeLandlock(t, 6, nil)
	stderr.Reset()
	if status := setAdminPassword([]string{"-config", elsewhere, "-random"}, strings.NewReader(""), false, new(bytes.Buffer), &stderr, cheapParams); status != exitOK {
		t.Fatalf("status %d: %s", status, stderr.String())
	}
	home, err := filepath.EvalSymlinks(filepath.Dir(elsewhere))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(withoutLinks(t, got.Write), withoutLinks(t, []string{"/dev/null", home})) {
		t.Errorf("Landlock may write %q, want /dev/null and %s", got.Write, home)
	}
}
