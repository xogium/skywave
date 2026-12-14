// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package configfile

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/xogium/skywave/internal/config"
)

// valid is a configuration Skywave accepts.
const valid = `[mount_defaults]
source_password_hash = "$argon2id$v=19$m=65536,t=3,p=4$1ki0py4X1xGkBpOkpwEJNw$d0uflE7Mn7m0dNjbpYtk3So8iYdMHdTqGvgvnuS4DRE"
`

// edited returns an Editor of a new file holding valid, the snapshot it
// loads, and that snapshot's document with server.max_mounts changed.
func edited(t *testing.T) (*Editor, *Snapshot) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "skywave.toml")
	if err := os.WriteFile(path, []byte(valid), 0o600); err != nil {
		t.Fatal(err)
	}
	e := NewEditor(path, func(*config.Config) []error { return nil })
	snap, err := e.Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := snap.Document.Set(server, "max_mounts", 5); err != nil {
		t.Fatal(err)
	}
	return e, snap
}

// holds fails the test unless e's file holds want.
func holds(t *testing.T, e *Editor, want string) {
	t.Helper()
	if got, err := Read(e.Path()); err != nil || string(got) != want {
		t.Errorf("the file holds\n%s\n(%v), want\n%s", got, err, want)
	}
}

func TestSave(t *testing.T) {
	e, snap := edited(t)
	applied := false
	err := e.Save(snap.Version, snap.Document, func() error {
		applied = true
		holds(t, e, string(snap.Document.Bytes()))
		return nil
	})
	if err != nil || !applied {
		t.Fatalf("Save: %v, applied %v", err, applied)
	}
	holds(t, e, string(snap.Document.Bytes()))
	if err := e.Save(snap.Version, snap.Document, func() error { return nil }); !errors.Is(err, ErrChanged) {
		t.Errorf("saving over a newer file gives %v, want ErrChanged", err)
	}
}

// TestSaveRejected checks that a configuration the server does not take
// does not stay in the file, but that someone else's newer one does.
func TestSaveRejected(t *testing.T) {
	rejected := errors.New("rejected")
	e, snap := edited(t)
	if err := e.Save(snap.Version, snap.Document, func() error { return rejected }); !errors.Is(err, rejected) {
		t.Errorf("Save gives %v", err)
	}
	holds(t, e, valid)

	err := e.Save(snap.Version, snap.Document, func() error {
		if err := os.WriteFile(e.Path(), []byte("# Newer."), 0o600); err != nil {
			t.Fatal(err)
		}
		return rejected
	})
	if !errors.Is(err, rejected) {
		t.Errorf("Save gives %v", err)
	}
	holds(t, e, "# Newer.")

	e, snap = edited(t)
	err = e.Save(snap.Version, snap.Document, func() error {
		if err := os.Remove(e.Path()); err != nil {
			t.Fatal(err)
		}
		return rejected
	})
	var restore *RestoreError
	if !errors.As(err, &restore) || !errors.Is(err, rejected) {
		t.Errorf("Save gives %v, want both errors", err)
	}
}

func TestLoadAndCheck(t *testing.T) {
	e, snap := edited(t)
	if p := e.Check(snap.Document); len(p) != 0 {
		t.Errorf("problems with a valid document: %v", p)
	}
	if err := snap.Document.Set(server, "max_mounts", -1); err != nil {
		t.Fatal(err)
	}
	if p := e.Check(snap.Document); len(p) != 1 || p[0].Key != "server.max_mounts" {
		t.Errorf("problems = %v, want one with server.max_mounts", p)
	}
	e.check = func(*config.Config) []error { return []error{errors.New("no such file")} }
	if err := snap.Document.Unset(server, "max_mounts"); err != nil {
		t.Fatal(err)
	}
	if p := e.CheckValues(snap.Document); len(p) != 0 {
		t.Errorf("CheckValues looked at the files: %v", p)
	}
	if p := e.Check(snap.Document); len(p) != 1 || p[0].Message != "A file cannot be used: no such file." {
		t.Errorf("problems = %v", p)
	}
	if err := os.WriteFile(e.Path(), []byte("[nope]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var invalid *config.Error
	if _, err := e.Load(); !errors.As(err, &invalid) {
		t.Errorf("loading an invalid file gives %v", err)
	}
}
