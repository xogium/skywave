// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build linux

package sandbox

import (
	"crypto/x509"
	"errors"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	ll "github.com/landlock-lsm/go-landlock/landlock/syscall"
)

// childEnv, when set, makes TestRestrict restrict the test process
// itself, in a child, since a restriction can never be undone.
const childEnv = "SKYWAVE_SANDBOX_CHILD"

// TestRestrict runs a child that restricts itself to reading one
// directory and writing another, then checks what it may still do.
func TestRestrict(t *testing.T) {
	if abi, err := ll.LandlockGetABIVersion(); err != nil || abi < 1 {
		t.Skip("this kernel offers no Landlock")
	}
	if dir := os.Getenv(childEnv); dir != "" {
		if all, ok := strings.CutPrefix(dir, "all:"); ok {
			restrictedReadAll(t, all)
		} else if dir == "system" {
			restrictedSystem(t)
		} else {
			restricted(t, dir)
		}
		return
	}
	dir := t.TempDir()
	for _, sub := range []string{"read", "write", "other"} {
		if err := os.Mkdir(filepath.Join(dir, sub), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, sub, "file"), []byte(sub), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// A link in the writable directory that leads out of it.
	if err := os.Symlink(filepath.Join(dir, "other", "file"), filepath.Join(dir, "write", "link")); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"", "all:"} {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestRestrict$", "-test.v") //nolint:gosec // The test runs its own binary.
		cmd.Env = append(os.Environ(), childEnv+"="+mode+dir)
		// Standard input is a pipe, which the child names in its rules
		// as /dev/stdin, as a command given -password-file /dev/stdin
		// does.
		cmd.Stdin = strings.NewReader("from a pipe")
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "--- PASS: TestRestrict") {
			t.Fatalf("the restricted child %q failed: %v\n%s", mode, err, out)
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, "other", "file")); err != nil || string(b) != "other" { //nolint:gosec // A path in the test's own directory.
		t.Errorf("the file outside the allowed directories holds %q, %v; the child wrote to it through a link", b, err)
	}
}

// restricted restricts the process and checks what it may still do.
func restricted(t *testing.T, dir string) {
	abi, err := Restrict(Rules{
		Read:  []string{filepath.Join(dir, "read"), "/dev/stdin"},
		Write: []string{filepath.Join(dir, "write")},
	})
	if err != nil || abi < 1 {
		t.Fatalf("Restrict returned ABI %d and %v", abi, err)
	}
	denied := func(what string, err error) {
		t.Helper()
		if !errors.Is(err, fs.ErrPermission) {
			t.Errorf("%s: %v, want permission denied", what, err)
		}
	}
	if b, err := os.ReadFile("/dev/stdin"); err != nil || string(b) != "from a pipe" {
		t.Errorf("reading a pipe named in the rules: %q, %v", b, err)
	}
	if _, err := os.ReadFile(filepath.Join(dir, "read", "file")); err != nil { //nolint:gosec // A path in the test's own directory.
		t.Errorf("reading in the readable directory: %v", err)
	}
	denied("writing in the readable directory", os.WriteFile(filepath.Join(dir, "read", "new"), nil, 0o600)) //nolint:gosec // A path in the test's own directory.
	_, err = os.ReadFile(filepath.Join(dir, "other", "file"))                                                //nolint:gosec // A path in the test's own directory.
	denied("reading elsewhere", err)
	if err := os.WriteFile(filepath.Join(dir, "write", "new"), []byte("x"), 0o600); err != nil { //nolint:gosec // A path in the test's own directory.
		t.Errorf("writing in the writable directory: %v", err)
	}
	if err := os.Rename(filepath.Join(dir, "write", "new"), filepath.Join(dir, "write", "renamed")); err != nil { //nolint:gosec // A path in the test's own directory.
		t.Errorf("renaming within the writable directory: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "write", "a", "b"), 0o700); err != nil { //nolint:gosec // A path in the test's own directory.
		t.Errorf("making directories in the writable directory: %v", err)
	}
	denied("writing through a link that leads out", os.WriteFile(filepath.Join(dir, "write", "link"), []byte("changed"), 0o600)) //nolint:gosec // A path in the test's own directory.
	denied("making a link", os.Symlink("/etc/passwd", filepath.Join(dir, "write", "made")))
	denied("running a program", exec.CommandContext(t.Context(), "/bin/true").Run())
}

// restrictedReadAll restricts the process to reading everything and
// writing one directory, and checks what it may still do.
func restrictedReadAll(t *testing.T, dir string) {
	abi, err := Restrict(Rules{ReadAll: true, Write: []string{filepath.Join(dir, "write")}})
	if err != nil || abi < 1 {
		t.Fatalf("Restrict returned ABI %d and %v", abi, err)
	}
	if _, err := os.ReadFile(filepath.Join(dir, "other", "file")); err != nil { //nolint:gosec // A path in the test's own directory.
		t.Errorf("reading elsewhere with ReadAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "write", "new-all"), []byte("x"), 0o600); err != nil { //nolint:gosec // A path in the test's own directory.
		t.Errorf("writing in the writable directory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "other", "new"), nil, 0o600); !errors.Is(err, fs.ErrPermission) { //nolint:gosec // A path in the test's own directory.
		t.Errorf("writing elsewhere with ReadAll: %v, want permission denied", err)
	}
	if err := exec.CommandContext(t.Context(), "/bin/true").Run(); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("running a program with ReadAll: %v, want permission denied", err)
	}
}

// TestRestrictSystem checks, in a child restricted to the rules of
// System on this machine, that the standard library still resolves host
// names and finds the trusted certificates, wherever the system keeps
// the files it reads for them: /etc/resolv.conf, for one, is a link out
// of /etc where systemd-resolved runs.
func TestRestrictSystem(t *testing.T) {
	if os.Getenv(childEnv) != "" {
		return
	}
	if abi, err := ll.LandlockGetABIVersion(); err != nil || abi < 1 {
		t.Skip("this kernel offers no Landlock")
	}
	if _, err := net.DefaultResolver.LookupHost(t.Context(), "example.com"); err != nil {
		t.Skipf("host names do not resolve here even without Landlock: %v", err)
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestRestrict$", "-test.v") //nolint:gosec // The test runs its own binary.
	cmd.Env = append(os.Environ(), childEnv+"=system")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS: TestRestrict") {
		t.Fatalf("the child restricted to the system's rules failed: %v\n%s", err, out)
	}
}

// restrictedSystem restricts the process to the rules of System and
// checks that name resolution and the trusted certificates still work.
func restrictedSystem(t *testing.T) {
	r := System(Env{Getenv: os.Getenv, EvalSymlinks: filepath.EvalSymlinks})
	if abi, err := Restrict(r); err != nil || abi < 1 {
		t.Fatalf("Restrict returned ABI %d and %v", abi, err)
	}
	if target, err := filepath.EvalSymlinks("/etc/resolv.conf"); err == nil {
		t.Logf("/etc/resolv.conf leads to %s", target)
	}
	if _, err := net.DefaultResolver.LookupHost(t.Context(), "example.com"); err != nil {
		t.Errorf("resolving a host name under the system's rules: %v", err)
	}
	if pool, err := x509.SystemCertPool(); err != nil || pool.Equal(x509.NewCertPool()) {
		t.Errorf("the trusted certificates under the system's rules: %v", err)
	}
	if _, err := os.ReadFile("/proc/self/statm"); err != nil {
		t.Errorf("reading the process's memory for the metrics: %v", err)
	}
	if _, err := os.ReadDir("/proc/self/fd"); err != nil {
		t.Errorf("listing the process's open files for the metrics: %v", err)
	}
	if _, err := os.ReadFile("/proc/self/environ"); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("reading the process's environment: %v, want permission denied", err)
	}
}
