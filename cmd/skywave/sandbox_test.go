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
func fakeLandlock(t *testing.T, abi int, err error) *sandbox.Rules {
	t.Helper()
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
	allowed, err := restrictServe(cfg, path, log)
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
	if allowed, err := restrictServe(cfg, path, log); allowed != nil || err != nil || !strings.Contains(logs.String(), "The kernel offers no Landlock") {
		t.Errorf("without Landlock in the kernel: %v, log %s", err, logs.String())
	}

	logs.Reset()
	refused := errors.New("refused")
	fakeLandlock(t, 0, refused)
	if _, err := restrictServe(cfg, path, log); !errors.Is(err, refused) {
		t.Errorf("a refused restriction returned %v", err)
	}

	logs.Reset()
	got = fakeLandlock(t, 6, nil)
	*got = sandbox.Rules{Read: []string{"untouched"}}
	cfg.Server.Landlock = false
	if allowed, err := restrictServe(cfg, path, log); allowed != nil || err != nil || !strings.Contains(logs.String(), "server.landlock is false") || got.Read[0] != "untouched" {
		t.Errorf("with server.landlock false: %v, log %s, rules %+v", err, logs.String(), got)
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
	go func() { status <- serve(ctx, func() {}, hup, path, &logs) }()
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
