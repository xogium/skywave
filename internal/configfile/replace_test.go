// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package configfile

import (
	"bytes"
	"errors"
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
	if err := Replace(path, []byte("old"), []byte("new")); err != nil {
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
	if err := Replace(link, []byte("old"), []byte("new")); err != nil {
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
	if err := Replace(path, []byte("old"), []byte("new")); err == nil {
		t.Error("made a file that was not there")
	}
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Replace(path, []byte("old"), bytes.Repeat([]byte("#"), config.MaxFileSize+1)); err == nil {
		t.Error("wrote a file too large to read again")
	}
	if err := Replace(dir, []byte("old"), []byte("new")); err == nil {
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
		if err := Replace(path, []byte("old"), []byte("new")); err == nil {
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

// TestReplaceChanged checks that a file that does not hold what was read
// before is left alone, as is one that a link leads to since then, which
// may be any file that the user running the command can write.
func TestReplaceChanged(t *testing.T) {
	dir, other := t.TempDir(), t.TempDir()
	path, target := filepath.Join(dir, "skywave.toml"), filepath.Join(other, "profile")
	for name, data := range map[string]string{path: "changed", target: "another file"} {
		if err := os.WriteFile(name, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, old := range []string{"old", "change", "changed more"} {
		if err := Replace(path, []byte(old), []byte("new")); !errors.Is(err, ErrChanged) {
			t.Errorf("replacing a file that held %q gave %v, want ErrChanged", old, err)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	if err := Replace(path, []byte("changed"), []byte("new")); !errors.Is(err, ErrChanged) {
		t.Errorf("replacing through a link put there since gave %v, want ErrChanged", err)
	}
	if got, err := Read(target); err != nil || string(got) != "another file" {
		t.Errorf("the file the link leads to holds %q (%v)", got, err)
	}
	// A link in place of the file, after the path was resolved.
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := unchanged(root, "skywave.toml", path, []byte("another file")); err == nil {
		t.Error("a link was taken for the file itself")
	}
	if err := root.Close(); err != nil {
		t.Error(err)
	}
	if names := append(files(t, dir), files(t, other)...); len(names) != 2 {
		t.Errorf("the directories hold %q", names)
	}
}
