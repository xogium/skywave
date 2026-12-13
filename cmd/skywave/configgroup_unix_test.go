// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build unix

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGiveGroupRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "skywave.toml")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// Changing the group to one of the user's own needs no privilege.
	if err := giveGroupRead(path, os.Getgid()); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o640 {
		t.Errorf("mode %o, want 640", mode)
	}
	if err := giveGroupRead(path+".missing", os.Getgid()); err == nil {
		t.Error("a missing file gave no error")
	}
}
