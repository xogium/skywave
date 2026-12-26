// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/xogium/skywave/internal/config"
)

func TestCheck(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content+testDefaults), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	good := write("good.toml", "[server]\nlisten = [\":8000\"]\n")
	bad := write("bad.toml", "[server]\nlisten = [\"nope\"]\ntypo = 1\n")
	// A users file that does not exist, and a state directory whose
	// file other users can read: valid as configuration, but neither
	// can be used.
	noUsers := write("no-users.toml", "[[mount]]\npath = \"/live\"\nlistener_users_file = \"missing-users\"\n")
	badAudio := write("bad-audio.toml", "[[mount]]\npath = \"/live\"\nfallback_file = \"good.toml\"\n")
	noSRT := write("no-srt.toml", "[[mount]]\npath = \"/live\"\nsrt_passphrase_file = \"live.srt\"\n")
	onlySRT := write("only-srt.toml", "[[server.srt]]\naddress = \"192.0.2.1:9000\"\n")
	if err := os.WriteFile(filepath.Join(dir, "short.srt"), []byte("0123456789\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	shortSRT := write("short-srt.toml", "[[server.srt]]\naddress = \"192.0.2.1:9000\"\n[[mount]]\npath = \"/live\"\nsrt_passphrase_file = \"short.srt\"\n")
	shoutcast := write("shoutcast.toml", "[[server.listener]]\naddress = \"192.0.2.1:8001\"\nshoutcast_mount = \"/live\"\n")
	if err := os.Mkdir(filepath.Join(dir, "open-state"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "open-state", "state.json"), []byte(`{"version": 1}`), 0o644); err != nil { //nolint:gosec // The test needs a file other users can read.
		t.Fatal(err)
	}
	openState := write("open-state.toml", "[server]\nstate_dir = \"open-state\"\n")
	newState := write("new-state.toml", "[server]\nstate_dir = \"new-state\"\n")

	tests := []struct {
		name       string
		args       []string
		wantStatus int
		wantStdout string
		wantStderr []string
	}{
		{name: "valid file", args: []string{"check", "-config", good}, wantStatus: exitOK, wantStdout: "The configuration in " + good + " is valid, and the files it names can be used."},
		{name: "missing users file", args: []string{"check", "-config", noUsers}, wantStatus: exitFailure, wantStderr: []string{
			noUsers + ": mount /live has a listener_users_file that cannot be used",
		}},
		{name: "fallback file that is not audio", args: []string{"check", "-config", badAudio}, wantStatus: exitFailure, wantStderr: []string{
			badAudio + ": mount /live has a fallback_file that cannot be used: the audio file " + good,
		}},
		{name: "passphrase without an SRT address", args: []string{"check", "-no-files", "-config", noSRT}, wantStatus: exitOK, wantStdout: "is valid", wantStderr: []string{
			"skywave check: note: /live sets srt_passphrase_file, but there is no [[server.srt]] table",
		}},
		{name: "SRT address without a passphrase", args: []string{"check", "-config", onlySRT}, wantStatus: exitOK, wantStdout: "is valid", wantStderr: []string{
			"skywave check: note: The file has a [[server.srt]] table, but no mount sets srt_passphrase_file",
		}},
		{name: "short passphrase", args: []string{"check", "-config", shortSRT}, wantStatus: exitOK, wantStdout: "can be used.", wantStderr: []string{
			"skywave check: note: The SRT passphrase of /live is shorter than 20 characters",
		}},
		{name: "Shoutcast address", args: []string{"check", "-no-files", "-config", shoutcast}, wantStatus: exitOK, wantStdout: "is valid", wantStderr: []string{
			"skywave check: note: Shoutcast sources send their password and stream unprotected",
		}},
		{name: "missing users file not read", args: []string{"check", "-no-files", "-config", noUsers}, wantStatus: exitOK, wantStdout: "The configuration in " + noUsers + " is valid; the files it names were not read."},
		{name: "state file others can read", args: []string{"check", "-config", openState}, wantStatus: exitFailure, wantStderr: []string{"can be read or written by other users than its owner"}},
		{name: "state directory not made yet", args: []string{"check", "-config", newState}, wantStatus: exitOK, wantStdout: "can be used."},
		{name: "invalid file", args: []string{"check", "-config", bad}, wantStatus: exitFailure, wantStderr: []string{
			bad + ":3:1: server.typo is not a known configuration key.",
		}},
		{name: "missing file", args: []string{"check", "-config", filepath.Join(dir, "none.toml")}, wantStatus: exitFailure, wantStderr: []string{"could not open the configuration file"}},
		{name: "stray argument", args: []string{"check", "extra"}, wantStatus: exitUsage, wantStderr: []string{"takes no arguments"}},
		{name: "unknown flag", args: []string{"check", "-bogus"}, wantStatus: exitUsage, wantStderr: []string{"flag provided but not defined"}},
		{name: "help flag", args: []string{"check", "-h"}, wantStatus: exitOK, wantStderr: []string{"Usage: skywave check"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.name == "state file others can read" && runtime.GOOS == "windows" {
				t.Skip("file modes do not say who can read a file on Windows")
			}
			var stdout, stderr bytes.Buffer
			if got := run(tt.args, &stdout, &stderr); got != tt.wantStatus {
				t.Errorf("status = %d, want %d; stderr: %s", got, tt.wantStatus, stderr.String())
			}
			if !strings.Contains(stdout.String(), tt.wantStdout) {
				t.Errorf("stdout = %q, want it to contain %q", stdout.String(), tt.wantStdout)
			}
			for _, w := range tt.wantStderr {
				if !strings.Contains(stderr.String(), w) {
					t.Errorf("stderr = %q, want it to contain %q", stderr.String(), w)
				}
			}
		})
	}
	// check reads the state directory but never makes it: made by root,
	// Skywave's own user could not use it.
	if _, err := os.Stat(filepath.Join(dir, "new-state")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("skywave check made the state directory, or it cannot be described: %v", err)
	}
}

// TestUserNote checks that a source user with the administrator's name is
// noted, whichever table sets it, and only when there is an administrator.
func TestUserNote(t *testing.T) {
	with := func(admin, hash, defaults, mount string) *config.Config {
		cfg := &config.Config{Admin: config.Admin{User: admin, PasswordHash: hash}}
		cfg.MountDefaults.SourceUser = defaults
		m := config.Mount{Path: "/live"}
		m.SourceUser = mount
		cfg.Mounts = []config.Mount{m}
		return cfg
	}
	for _, tt := range []struct {
		cfg  *config.Config
		want string
	}{
		{with("admin", "h", "source", "source"), ""},
		{with("admin", "", "admin", "admin"), ""},
		{with("admin", "h", "source", "admin"), "The source_user of /live is also admin.user"},
		{with("admin", "h", "admin", "admin"), "mount_defaults.source_user is also admin.user"},
	} {
		if got := userNote(tt.cfg); (got == "") != (tt.want == "") || !strings.HasPrefix(got, tt.want) {
			t.Errorf("the note for %+v is %q, want it to start with %q", tt.cfg.Admin, got, tt.want)
		}
	}
}

// TestShoutcastNote checks that every address that takes Shoutcast
// sources from the network is named, and no other.
func TestShoutcastNote(t *testing.T) {
	listeners := func(addrs ...string) *config.Config {
		cfg := &config.Config{Server: config.Server{Listen: []string{"192.0.2.1:8000"}}}
		for _, a := range addrs {
			cfg.Server.Listeners = append(cfg.Server.Listeners, config.Listener{Address: a, ShoutcastMount: "/live"})
		}
		return cfg
	}
	for _, tt := range []struct {
		cfg  *config.Config
		want string
	}{
		{listeners(), ""},
		{listeners("127.0.0.1:8001", "[::1]:8001", "[::ffff:127.0.0.1]:8003", "localhost:8005"), ""},
		{listeners("127.0.0.1:8001", ":8003", "[2001:db8::1]:8005"), "send to :8003, [2001:db8::1]:8005;"},
	} {
		if got := shoutcastNote(tt.cfg); (got == "") != (tt.want == "") || !strings.Contains(got, tt.want) {
			t.Errorf("the note for %+v is %q, want it to contain %q", tt.cfg.Server.Listeners, got, tt.want)
		}
	}
}

// TestPassphraseNote checks that every mount with a short SRT passphrase
// is named, and that the note does not hold a passphrase.
func TestPassphraseNote(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{Mounts: []config.Mount{{Path: "/none"}, {Path: "/missing", SRTPassphraseFile: filepath.Join(dir, "missing")}}}
	add := func(path, passphrase string) {
		t.Helper()
		file := filepath.Join(dir, path)
		if err := os.WriteFile(file, []byte(passphrase+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg.Mounts = append(cfg.Mounts, config.Mount{Path: path, SRTPassphraseFile: file})
	}
	add("/long", strings.Repeat("x", shortPassphrase))
	if got := passphraseNote(cfg); got != "" {
		t.Errorf("without a short passphrase, the note is %q", got)
	}
	add("/one", "hidden-one")
	add("/two", strings.Repeat("é", shortPassphrase-1))
	got := passphraseNote(cfg)
	if !strings.HasPrefix(got, "The SRT passphrase of /one, /two is shorter") {
		t.Errorf("the note is %q, want it to name /one and /two alone", got)
	}
	if strings.Contains(got, "hidden-one") || strings.Contains(got, "ééé") {
		t.Errorf("the note %q holds a passphrase", got)
	}
}
