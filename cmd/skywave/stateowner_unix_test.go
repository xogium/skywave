// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build unix

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestCheckStateOwner checks that the state directory must be a
// directory of the user running the command, and not a link to one.
func TestCheckStateOwner(t *testing.T) {
	dir := t.TempDir()
	if err := checkStateOwner(dir); err != nil {
		t.Errorf("the command's own directory: %v", err)
	}
	link := filepath.Join(t.TempDir(), "state")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if err := checkStateOwner(link); err == nil || !strings.Contains(err.Error(), "is not a directory but a link") {
		t.Errorf("a link to the command's own directory: %v", err)
	}
	if err := checkStateOwner(filepath.Join(dir, "missing")); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Errorf("a directory that does not exist: %v", err)
	}
}
