// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"log/slog"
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

// TestRefuseRoot checks that skywave refuses to run as root, euid 0,
// whatever the command and the configuration, and says how to run it
// instead, and that any other user is not refused.
func TestRefuseRoot(t *testing.T) {
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	if refuseRoot(log, 1000) {
		t.Errorf("skywave refused to run as user 1000: %s", logs.String())
	}
	if logs.Len() != 0 {
		t.Errorf("skywave as user 1000 logged %q", logs.String())
	}
	got := refuseRoot(log, 0)
	if !userIDs {
		if got {
			t.Errorf("skywave refused to run where processes have no user ID: %s", logs.String())
		}
		return
	}
	if !got {
		t.Fatal("skywave did not refuse to run as root.")
	}
	for _, w := range []string{"level=ERROR", "id=SW-ROOT-REFUSED", "sudo -u skywave", "systemd unit", "CAP_NET_BIND_SERVICE", "reverse proxy"} {
		if !strings.Contains(logs.String(), w) {
			t.Errorf("the refusal does not contain %q: %s", w, logs.String())
		}
	}
}
