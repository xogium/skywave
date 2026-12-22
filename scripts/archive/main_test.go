// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// makeTree creates a small directory to archive and returns its path.
func makeTree(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "skywave-v1.2.3-linux-amd64")
	files := map[string]os.FileMode{
		"skywave":                  0o700,
		"LICENSE":                  0o600,
		"docs/examples/mount.toml": 0o664,
	}
	for name, mode := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("contents of "+name), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// archive runs the command on dir and returns the archive's bytes.
func archive(t *testing.T, dir, ext string, mtime string) []byte {
	t.Helper()
	out := filepath.Join(t.TempDir(), "out"+ext)
	if err := run([]string{"-mtime", mtime, "-o", out, dir}); err != nil {
		t.Fatalf("run: %v", err)
	}
	b, err := os.ReadFile(out) //nolint:gosec // A file in the test's own directory.
	if err != nil {
		t.Fatal(err)
	}
	return b
}

var wantNames = []string{
	"skywave-v1.2.3-linux-amd64/",
	"skywave-v1.2.3-linux-amd64/LICENSE",
	"skywave-v1.2.3-linux-amd64/docs/",
	"skywave-v1.2.3-linux-amd64/docs/examples/",
	"skywave-v1.2.3-linux-amd64/docs/examples/mount.toml",
	"skywave-v1.2.3-linux-amd64/skywave",
}

// modes is false on Windows, where files have no execute bit to archive.
const modes = runtime.GOOS != "windows"

func wantMode(name string) int64 {
	if strings.HasSuffix(name, "/") || strings.HasSuffix(name, "/skywave") {
		return 0o755
	}
	return 0o644
}

func TestTarGz(t *testing.T) {
	dir := makeTree(t)
	a := archive(t, dir, ".tar.gz", "1765353600")
	// Touching a file changes its time on disk but not the archive.
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(filepath.Join(dir, "LICENSE"), later, later); err != nil {
		t.Fatal(err)
	}
	if b := archive(t, dir, ".tar.gz", "1765353600"); !bytes.Equal(a, b) {
		t.Error("two archives of the same files differ")
	}
	gz, err := gzip.NewReader(bytes.NewReader(a))
	if err != nil {
		t.Fatal(err)
	}
	if gz.Name != "" || !gz.ModTime.IsZero() {
		t.Errorf("gzip header has name %q and time %v, want neither", gz.Name, gz.ModTime)
	}
	tr := tar.NewReader(gz)
	var names []string
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, hdr.Name)
		if modes && hdr.Mode != wantMode(hdr.Name) || hdr.Uid != 0 || hdr.Gid != 0 || hdr.Uname != "root" {
			t.Errorf("%s has mode %o, owner %d:%d %s, want mode %o and owner root", hdr.Name, hdr.Mode, hdr.Uid, hdr.Gid, hdr.Uname, wantMode(hdr.Name))
		}
		if hdr.ModTime.Unix() != 1765353600 {
			t.Errorf("%s has time %v, want 1765353600", hdr.Name, hdr.ModTime.Unix())
		}
	}
	if !slices.Equal(names, wantNames) {
		t.Errorf("archive holds %q, want %q", names, wantNames)
	}
}

func TestZip(t *testing.T) {
	dir := makeTree(t)
	a := archive(t, dir, ".zip", "1765353600")
	if b := archive(t, dir, ".zip", "1765353600"); !bytes.Equal(a, b) {
		t.Error("two archives of the same files differ")
	}
	zr, err := zip.NewReader(bytes.NewReader(a), int64(len(a)))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range zr.File {
		names = append(names, f.Name)
		if modes && int64(f.Mode().Perm()) != wantMode(f.Name) {
			t.Errorf("%s has mode %o, want %o", f.Name, f.Mode().Perm(), wantMode(f.Name))
		}
		if f.Modified.Unix() != 1765353600 {
			t.Errorf("%s has time %v, want 1765353600", f.Name, f.Modified.Unix())
		}
	}
	if !slices.Equal(names, wantNames) {
		t.Errorf("archive holds %q, want %q", names, wantNames)
	}
}

func TestRefusals(t *testing.T) {
	dir := makeTree(t)
	if err := os.Symlink("LICENSE", filepath.Join(dir, "link")); err != nil {
		t.Skipf("cannot make a symbolic link here: %v", err)
	}
	if err := run([]string{"-mtime", "0", "-o", filepath.Join(t.TempDir(), "a.tar.gz"), dir}); err == nil || !strings.Contains(err.Error(), "neither a directory nor a regular file") {
		t.Errorf("archiving a symbolic link returned %v, want a refusal", err)
	}
	if err := run([]string{"-mtime", "0", "-o", filepath.Join(t.TempDir(), "a.tar.xz"), makeTree(t)}); err == nil {
		t.Error("an unknown archive extension was accepted")
	}
	if err := run([]string{"-o", "a.zip", dir}); err == nil {
		t.Error("a missing -mtime was accepted")
	}
}
