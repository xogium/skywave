// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/eventually"
	"github.com/xogium/skywave/internal/sandbox"
)

// The tests run skywave serve in their own process, which a real
// restriction would bind for good, so they never restrict it.
func init() {
	restrict = func(sandbox.Rules) (int, error) { return 0, nil }
}

// fakeLandlock makes restrictServe see a system with Landlock whose
// restriction returns abi and err, and records the rules it was given.
// On Windows it skips the rest of the test: Landlock is Linux's, and its
// rules name files such as /etc.
func fakeLandlock(t *testing.T, abi int, err error) *sandbox.Rules {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Landlock and the paths in its rules do not exist on Windows")
	}
	oldHas, oldRestrict := hasLandlock, restrict
	t.Cleanup(func() { hasLandlock, restrict = oldHas, oldRestrict })
	got := new(sandbox.Rules)
	hasLandlock = true
	restrict = func(r sandbox.Rules) (int, error) {
		*got = r
		return abi, err
	}
	return got
}

// usersFile writes a listener users file in a new directory and returns
// its name.
func usersFile(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "users")
	if err := os.WriteFile(p, []byte("alice:$argon2id$v=19$m=64,t=1,p=1$c2FsdHNhbHRzYWx0c2FsdA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRestrictServe(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state")
	path := writeConfig(t, fmt.Sprintf("server.listen = [\"127.0.0.1:8000\"]\nserver.state_dir = %q\n", state))
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))

	got := fakeLandlock(t, 6, nil)
	allowed, err := restrictServe(cfg, path, true, log)
	if err != nil || allowed == nil {
		t.Fatalf("restrictServe returned %v", err)
	}
	if !strings.Contains(logs.String(), "Landlock restricts Skywave") || !strings.Contains(logs.String(), "landlock_abi=6") {
		t.Errorf("the log does not say that Landlock restricts Skywave: %s", logs.String())
	}
	if info, err := os.Stat(state); err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Errorf("the state directory was not made with mode 0700 before the restriction: %v, %v", info, err)
	}
	if !slices.Contains(got.Write, state) || !slices.Contains(got.Read, filepath.Dir(path)) {
		t.Errorf("the rules do not allow the state directory and the configuration's directory: %+v", got)
	}
	if problems := allowed(cfg); len(problems) != 0 {
		t.Errorf("the configuration Skywave started with has problems: %q", problems)
	}
	users := usersFile(t)
	rewriteConfig(t, path, fmt.Sprintf("server.listen = [\"127.0.0.1:8000\"]\nserver.state_dir = %q\n[[mount]]\npath = \"/live\"\nlistener_users_file = %q\n", state, users))
	next, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	problems := allowed(next)
	usersDir, err := filepath.EvalSymlinks(filepath.Dir(users))
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 1 || !strings.HasPrefix(problems[0], "Skywave cannot read "+usersDir+", which the configuration now names, until it is restarted") {
		t.Errorf("a users file in a new directory gave the problems %q", problems)
	}

	logs.Reset()
	fakeLandlock(t, 0, nil)
	if allowed, err := restrictServe(cfg, path, true, log); allowed != nil || err != nil || !strings.Contains(logs.String(), "The kernel offers no Landlock") {
		t.Errorf("without Landlock in the kernel: %v, log %s", err, logs.String())
	}

	logs.Reset()
	refused := errors.New("refused")
	fakeLandlock(t, 0, refused)
	if _, err := restrictServe(cfg, path, true, log); !errors.Is(err, refused) {
		t.Errorf("a refused restriction returned %v", err)
	}

	logs.Reset()
	got = fakeLandlock(t, 6, nil)
	*got = sandbox.Rules{Read: []string{"untouched"}}
	if allowed, err := restrictServe(cfg, path, false, log); allowed != nil || err != nil || !strings.Contains(logs.String(), "was given -no-landlock") || got.Read[0] != "untouched" {
		t.Errorf("with -no-landlock: %v, log %s, rules %+v", err, logs.String(), got)
	}
}

// TestServeReloadOutsideLandlock checks that a reload that names a file
// in a directory that Landlock did not allow is rejected and says why.
func TestServeReloadOutsideLandlock(t *testing.T) {
	fakeLandlock(t, 6, nil)
	addr := freeAddr(t)
	path := writeConfig(t, fmt.Sprintf("server.listen = [%q]\n", addr))
	var logs lockedBuffer
	ctx, cancel := context.WithCancel(context.Background())
	hup := make(chan os.Signal, 1)
	status := make(chan int, 1)
	go func() { status <- serve(ctx, func() {}, hup, path, true, &logs) }()
	eventually.True(t, 5*time.Second, "the server to serve", func() bool { return serves(addr) })
	users := usersFile(t)
	rewriteConfig(t, path, fmt.Sprintf("server.listen = [%q]\n[[mount]]\npath = \"/live\"\nlistener_users_file = %q\n", addr, users))
	hup <- syscall.SIGHUP
	eventually.True(t, 5*time.Second, "the rejected reload", func() bool {
		return strings.Contains(logs.String(), "SW-RELOAD-REJECTED") && strings.Contains(logs.String(), "until it is restarted")
	})
	cancel()
	if got := <-status; got != exitOK {
		t.Fatalf("serve returned %d; logs:\n%s", got, logs.String())
	}
}

// TestCommandsRestrict checks the rules that each command gives
// Landlock: what it may read, where it may write, and whether it may
// read everything.
func TestCommandsRestrict(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	path := writeConfig(t, fmt.Sprintf("server.listen = [\"127.0.0.1:8000\"]\nserver.state_dir = %q\n", state))
	confDir, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "url.key")
	if err := os.WriteFile(key, []byte(strings.Repeat("k", 64)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "imported.toml")
	sampleAbs, err := filepath.Abs(sample)
	if err != nil {
		t.Fatal(err)
	}
	quiet := new(bytes.Buffer)
	for _, tt := range []struct {
		name    string
		run     func()
		read    []string
		write   []string
		readAll bool
	}{
		{"check", func() { run([]string{"check", "-config", path}, quiet, quiet) }, []string{confDir, state}, nil, false},
		{"reset-two-step", func() { run([]string{"reset-two-step", "-config", path, "-admin"}, quiet, quiet) }, []string{confDir}, []string{state}, false},
		{"set-admin-password", func() {
			setAdminPassword([]string{"-config", path, "-random"}, strings.NewReader(""), false, quiet, quiet, importHashParams)
		}, nil, []string{confDir}, false},
		{"config", func() {
			configure([]string{"-config", filepath.Join(dir, "new.toml")}, strings.NewReader(""), quiet, quiet, importHashParams)
		}, nil, []string{dir}, true},
		{"import-icecast", func() { run([]string{"import-icecast", "-output", out, sample}, quiet, quiet) }, []string{sampleAbs}, []string{filepath.Dir(out)}, false},
		{"generate-key", func() { run([]string{"generate-key", "-key-file", filepath.Join(dir, "new.key")}, quiet, quiet) }, nil, []string{dir}, false},
		{"sign-url", func() { run([]string{"sign-url", "-key-file", key, "https://example.com/live"}, quiet, quiet) }, []string{key}, nil, false},
		{"ctl", func() {
			ctl([]string{"-server", "http://127.0.0.1:1", "-password-file", key, "status"}, func(string) string { return "" }, nil, quiet, quiet)
		}, []string{key}, nil, false},
		{"hash-password", func() { hashPassword(nil, strings.NewReader("pw\n"), false, quiet, quiet) }, nil, nil, false},
		{"version", func() { run([]string{"version"}, quiet, quiet) }, nil, nil, false},
	} {
		got := fakeLandlock(t, 6, nil)
		*got = sandbox.Rules{Read: []string{"not restricted"}}
		tt.run()
		if slices.Contains(got.Read, "not restricted") {
			t.Errorf("skywave %s did not restrict itself", tt.name)
			continue
		}
		if got.ReadAll != tt.readAll {
			t.Errorf("skywave %s: ReadAll is %v", tt.name, got.ReadAll)
		}
		if !tt.readAll && !slices.Contains(got.Read, "/etc") {
			t.Errorf("skywave %s may not read the system files: %q", tt.name, got.Read)
		}
		for _, p := range tt.read {
			if !slices.ContainsFunc(append(got.Read, got.Write...), func(a string) bool { return a == p || strings.HasPrefix(p, a+"/") }) {
				t.Errorf("skywave %s may not read %s: %q", tt.name, p, got.Read)
			}
		}
		if want := append([]string{"/dev/null"}, tt.write...); !slices.Equal(withoutLinks(t, got.Write), withoutLinks(t, want)) {
			t.Errorf("skywave %s may write %q, want %q", tt.name, got.Write, want)
		}
	}
}

// withoutLinks returns the sorted names that the paths lead to, once.
func withoutLinks(t *testing.T, paths []string) []string {
	t.Helper()
	var out []string
	for _, p := range paths {
		if real, err := filepath.EvalSymlinks(p); err == nil {
			p = real
		}
		out = append(out, p)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// TestConfigCannotTurnOffLandlock checks that a configuration cannot
// turn Landlock off: the key that once did so is refused, so that the
// user Skywave runs as, who may change the file, cannot.
func TestConfigCannotTurnOffLandlock(t *testing.T) {
	path := writeConfig(t, "server.listen = [\"127.0.0.1:8000\"]\nserver.landlock = false\n")
	if _, err := config.Load(path); err == nil {
		t.Error("a configuration with server.landlock was accepted")
	}
}

// TestCommandRefused checks the message when the kernel refuses the
// rules.
func TestCommandRefused(t *testing.T) {
	fakeLandlock(t, 0, errors.New("invalid argument"))
	var stderr bytes.Buffer
	if status := run([]string{"version"}, new(bytes.Buffer), &stderr); status != exitFailure || !strings.HasPrefix(stderr.String(), "skywave version did nothing, because Landlock could not restrict it: invalid argument.") {
		t.Errorf("status %d, stderr %q", status, stderr.String())
	}
}

// TestRestrictServeConfigLink checks the warning when the web admin may
// edit a configuration file that is a link out of its directory, and
// that Landlock may write only in the link's directory.
func TestRestrictServeConfigLink(t *testing.T) {
	elsewhere := writeConfig(t, "server.listen = [\"127.0.0.1:8000\"]\nadmin.edit_config = true\n")
	path := filepath.Join(t.TempDir(), "skywave.toml")
	if err := os.Symlink(elsewhere, path); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	got := fakeLandlock(t, 6, nil)
	if _, err := restrictServe(cfg, path, true, slog.New(slog.NewTextHandler(&logs, nil))); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "SW-LANDLOCK-CONFIG-LINK") {
		t.Errorf("no warning about the link: %s", logs.String())
	}
	home, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(withoutLinks(t, got.Write), home) || slices.Contains(withoutLinks(t, got.Write), withoutLinks(t, []string{filepath.Dir(elsewhere)})[0]) {
		t.Errorf("Landlock may write %q, want the link's directory %s and not the target's", got.Write, home)
	}
}

// TestLandlockBlocked checks that a system call filter refusing
// Landlock lets Skywave run without it and that serve says so.
func TestLandlockBlocked(t *testing.T) {
	path := writeConfig(t, "server.listen = [\"127.0.0.1:8000\"]\n")
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	fakeLandlock(t, 0, sandbox.ErrBlocked)
	if allowed, err := restrictServe(cfg, path, true, slog.New(slog.NewTextHandler(&logs, nil))); allowed != nil || err != nil || !strings.Contains(logs.String(), "SW-LANDLOCK-BLOCKED") {
		t.Errorf("restrictServe returned %v, log %s", err, logs.String())
	}
	if err := restrictCommand("version", sandbox.Rules{}); err != nil {
		t.Errorf("a command refused to run without Landlock: %v", err)
	}
}

// TestImportIcecastStandardInputReadsNoFile checks that import-icecast
// given - restricts itself before it reads standard input, and may read
// no file of its own then: standard input is open already, and a file
// named - in the current directory must stay out of reach.
func TestImportIcecastStandardInputReadsNoFile(t *testing.T) {
	cheapHashes(t)
	got := fakeLandlock(t, 6, nil)
	*got = sandbox.Rules{Read: []string{"not restricted"}}
	xml, err := os.ReadFile(sample)
	if err != nil {
		t.Fatal(err)
	}
	quiet := new(bytes.Buffer)
	if code := importIcecast([]string{"-"}, bytes.NewReader(xml), quiet, quiet); code != exitOK {
		t.Fatalf("exit %d: %s", code, quiet.String())
	}
	if slices.Contains(got.Read, "not restricted") {
		t.Fatal("skywave import-icecast - did not restrict itself")
	}
	for _, p := range got.Read {
		if filepath.Base(p) == "-" {
			t.Errorf("skywave import-icecast - may read a file named -: %q", got.Read)
		}
	}
	if !slices.Equal(got.Write, []string{"/dev/null"}) {
		t.Errorf("skywave import-icecast - may write %q", got.Write)
	}
}
