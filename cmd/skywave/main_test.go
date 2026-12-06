// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestRunDispatch(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantStatus int
		wantStdout string
		wantStderr string
	}{
		{name: "no arguments", args: nil, wantStatus: exitUsage, wantStderr: "skywave needs a subcommand."},
		{name: "help", args: []string{"help"}, wantStatus: exitOK, wantStdout: "Usage: skywave"},
		{name: "help flag", args: []string{"--help"}, wantStatus: exitOK, wantStdout: "Subcommands:"},
		{name: "unknown subcommand", args: []string{"frobnicate"}, wantStatus: exitUsage, wantStderr: `no subcommand named "frobnicate"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			got := run(tt.args, &stdout, &stderr)
			if got != tt.wantStatus {
				t.Errorf("run(%q) returned status %d, want %d", tt.args, got, tt.wantStatus)
			}
			if !strings.Contains(stdout.String(), tt.wantStdout) {
				t.Errorf("run(%q) stdout = %q, want it to contain %q", tt.args, stdout.String(), tt.wantStdout)
			}
			if !strings.Contains(stderr.String(), tt.wantStderr) {
				t.Errorf("run(%q) stderr = %q, want it to contain %q", tt.args, stderr.String(), tt.wantStderr)
			}
		})
	}
}
