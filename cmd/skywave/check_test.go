// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
