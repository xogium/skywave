// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build unix

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestGiveGroupRead also checks that a link put in place of the new file
// while it is open does not have the file it leads to changed instead.
func TestGiveGroupRead(t *testing.T) {
	dir := t.TempDir()
	path, moved, other := filepath.Join(dir, "skywave.toml"), filepath.Join(dir, "moved"), filepath.Join(dir, "other")
	if err := os.WriteFile(other, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	err := writeExclusiveThen(path, []byte("# New.\n"), func(f *os.File) {
		if err := os.Rename(path, moved); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(other, path); err != nil {
			t.Fatal(err)
		}
		// Changing the group to one of the user's own needs no privilege.
		if err := giveGroupRead(f, os.Getgid()); err != nil {
			t.Error(err)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]os.FileMode{moved: 0o640, other: 0o600} {
		info, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		if mode := info.Mode().Perm(); mode != want {
			t.Errorf("%s has mode %o, want %o", filepath.Base(name), mode, want)
		}
	}
}
