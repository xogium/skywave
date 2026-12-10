// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/state"
)

func TestResetTwoStep(t *testing.T) {
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	cfgPath := filepath.Join(dir, "skywave.toml")
	if err := os.WriteFile(cfgPath, []byte(fmt.Sprintf("[server]\nstate_dir = %q\n", stateDir)+testDefaults), 0o600); err != nil {
		t.Fatal(err)
	}
	noState := filepath.Join(dir, "nostate.toml")
	if err := os.WriteFile(noState, []byte(testDefaults), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := state.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	secret, err := auth.NewTOTPSecret()
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{state.AdminRole, "/live"} {
		if err := store.UpdateTOTP(role, func(*state.TOTP) (*state.TOTP, bool, error) {
			return &state.TOTP{Secret: auth.EncodeTOTPSecret(secret), Since: time.Now()}, true, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.UpdateKeys("/live", func(*state.Keys) (*state.Keys, bool, error) {
		return &state.Keys{UserID: "AAAAAAAAAAAAAAAAAAAAAA", Keys: []state.Key{{ID: "AQID", PublicKey: "pQEC", Name: "Key", Added: time.Now()}}}, true, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateKeys("/keys-only", func(*state.Keys) (*state.Keys, bool, error) {
		return &state.Keys{UserID: "AQEBAQEBAQEBAQEBAQEBAQ", Keys: []state.Key{{ID: "BAUG", PublicKey: "pQEC", Name: "Key", Added: time.Now()}}}, true, nil
	}); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name       string
		args       []string
		wantStatus int
		wantStdout string
		wantStderr string
	}{
		{name: "neither flag", args: []string{"reset-two-step", "-config", cfgPath}, wantStatus: exitUsage, wantStderr: "needs exactly one of -admin and -mount"},
		{name: "both flags", args: []string{"reset-two-step", "-config", cfgPath, "-admin", "-mount", "/live"}, wantStatus: exitUsage, wantStderr: "needs exactly one of -admin and -mount"},
		{name: "no state directory", args: []string{"reset-two-step", "-config", noState, "-admin"}, wantStatus: exitFailure, wantStderr: "sets no server.state_dir"},
		{name: "bad mount", args: []string{"reset-two-step", "-config", cfgPath, "-mount", "live"}, wantStatus: exitFailure, wantStderr: "neither"},
		{name: "administrator", args: []string{"reset-two-step", "-config", cfgPath, "-admin"}, wantStatus: exitOK, wantStdout: "TOTP is off for the administrator, who now signs in to the web admin with the password alone."},
		{name: "administrator again", args: []string{"reset-two-step", "-config", cfgPath, "-admin"}, wantStatus: exitOK, wantStdout: "The administrator had no TOTP or security keys to turn off."},
		{name: "source user", args: []string{"reset-two-step", "-config", cfgPath, "-mount", "/live"}, wantStatus: exitOK, wantStdout: "TOTP is off and the security keys are removed for the source user of /live"},
		{name: "keys only", args: []string{"reset-two-step", "-config", cfgPath, "-mount", "/keys-only"}, wantStatus: exitOK, wantStdout: "The security keys are removed for the source user of /keys-only"},
		{name: "help flag", args: []string{"reset-two-step", "-h"}, wantStatus: exitOK, wantStderr: "Usage: skywave reset-two-step"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if got := run(tt.args, &stdout, &stderr); got != tt.wantStatus {
				t.Errorf("status = %d, want %d; stderr: %s", got, tt.wantStatus, stderr.String())
			}
			if !strings.Contains(stdout.String(), tt.wantStdout) || !strings.Contains(stderr.String(), tt.wantStderr) {
				t.Errorf("stdout = %q, stderr = %q", stdout.String(), stderr.String())
			}
		})
	}
	for _, role := range []string{state.AdminRole, "/live"} {
		if cur, err := store.TOTP(role); err != nil || cur != nil {
			t.Errorf("the running store still sees %s's TOTP: %v, %v", role, cur, err)
		}
	}
}
