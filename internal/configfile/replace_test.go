// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package configfile

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/xogium/skywave/internal/config"
)

// files returns the names in dir.
func files(t *testing.T, dir string) []string {
	t.Helper()
	list, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(list))
	for i, e := range list {
		names[i] = e.Name()
	}
	return names
}

func TestReplace(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "skywave.toml")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o640); err != nil { //nolint:gosec // The mode of an installed configuration, which must be kept.
		t.Fatal(err)
	}
	if err := Writable(path); err != nil {
		t.Errorf("Writable: %v", err)
	}
	if err := Replace(path, []byte("new")); err != nil {
		t.Fatal(err)
	}
	got, err := Read(path)
	if err != nil || string(got) != "new" {
		t.Errorf("the file holds %q (%v)", got, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o640 {
		t.Errorf("mode %o, want 640", info.Mode().Perm())
	}
	if names := files(t, dir); len(names) != 1 {
		t.Errorf("the directory holds %q", names)
	}
}

func TestReplaceFollowsALink(t *testing.T) {
	dir, other := t.TempDir(), t.TempDir()
	target := filepath.Join(other, "real.toml")
	link := filepath.Join(dir, "skywave.toml")
	if err := os.WriteFile(target, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	if err := Replace(link, []byte("new")); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the link is gone (%v)", err)
	}
	if got, err := Read(target); err != nil || string(got) != "new" {
		t.Errorf("the file the link leads to holds %q (%v)", got, err)
	}
}

func TestReplaceFailures(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "skywave.toml")
	if err := Replace(path, []byte("new")); err == nil {
		t.Error("made a file that was not there")
	}
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Replace(path, bytes.Repeat([]byte("#"), config.MaxFileSize+1)); err == nil {
		t.Error("wrote a file too large to read again")
	}
	if err := Replace(dir, []byte("new")); err == nil {
		t.Error("replaced a directory")
	}
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		if err := os.Chmod(dir, 0o500); err != nil { //nolint:gosec // A directory has to be entered.
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.Chmod(dir, 0o700); err != nil { //nolint:gosec // As above.
				t.Error(err)
			}
		})
		if err := Writable(path); err == nil {
			t.Error("Writable allows a directory nothing can be made in")
		}
		if err := Replace(path, []byte("new")); err == nil {
			t.Error("replaced a file in a directory nothing can be made in")
		}
	}
	if got, err := Read(path); err != nil || string(got) != "old" {
		t.Errorf("the file holds %q (%v)", got, err)
	}
	if names := files(t, dir); len(names) != 1 {
		t.Errorf("the directory holds %q", names)
	}
}
