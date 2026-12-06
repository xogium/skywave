// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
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

	tests := []struct {
		name       string
		args       []string
		wantStatus int
		wantStdout string
		wantStderr []string
	}{
		{name: "valid file", args: []string{"check", "-config", good}, wantStatus: exitOK, wantStdout: "The configuration in " + good + " is valid."},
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
}
