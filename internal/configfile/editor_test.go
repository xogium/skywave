// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package configfile

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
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

// TestCheckOutside checks that a file other than audio that an edit
// names for the first time must be in the configuration's directory.
func TestCheckOutside(t *testing.T) {
	e, snap := edited(t)
	defaults := Table{Name: "mount_defaults"}
	system := ""
	if runtime.GOOS == "windows" {
		system = "C:" // A path without a drive is relative there.
	}
	for _, tt := range []struct {
		name, file string
		ok         bool
	}{
		{"a file of the system", system + "/etc/passwd", false},
		{"the process's environment", system + "/proc/self/environ", false},
		{"a name that leaves the directory", "../users", false},
		{"a file beside the configuration", "users", true},
		{"a file below the configuration", filepath.Join(filepath.Dir(e.Path()), "keys", "users"), true},
	} {
		if err := snap.Document.Set(defaults, "listener_users_file", tt.file); err != nil {
			t.Fatal(err)
		}
		p := e.CheckValues(snap.Document)
		if ok := len(p) == 0; ok != tt.ok {
			t.Errorf("%s: problems %v", tt.name, p)
		}
	}

	// A file the configuration already names stays allowed, and audio
	// files may be anywhere.
	if err := os.WriteFile(e.Path(), []byte(valid+"listener_users_file = \""+system+"/etc/passwd\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	snap, err := e.Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := snap.Document.Set(server, "max_mounts", 3); err != nil {
		t.Fatal(err)
	}
	if p := e.CheckValues(snap.Document); len(p) != 0 {
		t.Errorf("an edit elsewhere failed on a file the configuration already names: %v", p)
	}
}

// TestCheckWebhookHeadersStay checks that the web admin cannot send the
// headers of an event webhook, which it never shows, to another server,
// while edits that keep them where they go are allowed.
func TestCheckWebhookHeadersStay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "skywave.toml")
	file := valid + "\n[[event_webhook]]\nurl = \"https://hooks.example.com/notify\"\n[event_webhook.headers]\nAuthorization = \"Bearer secret\"\n\n[[event_webhook]]\nurl = \"https://plain.example.com/notify\"\n"
	if err := os.WriteFile(path, []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	e := NewEditor(path, func(*config.Config) []error { return nil })
	withHeaders, plain := Table{Name: "event_webhook", Index: 1}, Table{Name: "event_webhook", Index: 2}
	for _, tt := range []struct {
		name string
		edit func(d *Document) error
		ok   bool
	}{
		{"the host of a webhook with headers changed", func(d *Document) error {
			return d.Set(withHeaders, "url", "https://attacker.example.net/notify")
		}, false},
		{"the scheme of a webhook with headers changed", func(d *Document) error {
			return d.Set(withHeaders, "url", "http://hooks.example.com/notify")
		}, false},
		{"the port of a webhook with headers changed", func(d *Document) error {
			return d.Set(withHeaders, "url", "https://hooks.example.com:8443/notify")
		}, false},
		{"the path of a webhook with headers changed", func(d *Document) error {
			return d.Set(withHeaders, "url", "https://hooks.example.com/other")
		}, true},
		{"the host of a webhook without headers changed", func(d *Document) error {
			return d.Set(plain, "url", "https://attacker.example.net/notify")
		}, true},
		{"the events of a webhook with headers changed", func(d *Document) error {
			return d.Set(withHeaders, "events", []string{"source_connected"})
		}, true},
	} {
		snap, err := e.Load()
		if err != nil {
			t.Fatal(err)
		}
		if err := tt.edit(snap.Document); err != nil {
			t.Fatal(err)
		}
		p := e.CheckValues(snap.Document)
		if ok := len(p) == 0; ok != tt.ok {
			t.Errorf("%s: problems %v", tt.name, p)
		}
	}
}

// TestCheckSecretsStay checks that the web admin cannot name a file that
// another setting already names, nor send a relay's password to another
// server, while edits that keep both are allowed.
func TestCheckSecretsStay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "skywave.toml")
	secret := filepath.Join(t.TempDir(), "relay.password")
	file := valid + "\n[[mount]]\npath = \"/a\"\nrelay_url = \"http://source@origin.example.com:8000/a\"\nrelay_password_file = " + strconv.Quote(secret) + "\n\n[[mount]]\npath = \"/b\"\n"
	if err := os.WriteFile(path, []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	e := NewEditor(path, func(*config.Config) []error { return nil })
	a, b := Table{Name: "mount", Index: 1}, Table{Name: "mount", Index: 2}
	for _, tt := range []struct {
		name string
		edit func(d *Document) error
		ok   bool
	}{
		{"another mount's relay password for a new relay", func(d *Document) error {
			if err := d.Set(b, "relay_url", "http://source@attacker.example.net/"); err != nil {
				return err
			}
			return d.Set(b, "relay_password_file", secret)
		}, false},
		{"a relay password as a users file", func(d *Document) error {
			return d.Set(b, "listener_users_file", secret)
		}, false},
		{"the relay's host changed", func(d *Document) error {
			return d.Set(a, "relay_url", "http://source@attacker.example.net:8000/a")
		}, false},
		{"the relay's scheme changed", func(d *Document) error {
			return d.Set(a, "relay_url", "https://source@origin.example.com:8000/a")
		}, false},
		{"the relay's path changed", func(d *Document) error {
			return d.Set(a, "relay_url", "http://source@origin.example.com:8000/other")
		}, true},
		{"another setting changed", func(d *Document) error {
			return d.Set(b, "max_listeners", 5)
		}, true},
	} {
		snap, err := e.Load()
		if err != nil {
			t.Fatal(err)
		}
		if err := tt.edit(snap.Document); err != nil {
			t.Fatal(err)
		}
		p := e.CheckValues(snap.Document)
		if ok := len(p) == 0; ok != tt.ok {
			t.Errorf("%s: problems %v", tt.name, p)
		}
	}
}

// TestCheckAudioByTheSettingAlone checks that whether a file may be
// outside the configuration's directory depends on the setting that
// names it, not on a mount path that holds the name of an audio
// setting.
func TestCheckAudioByTheSettingAlone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "skywave.toml")
	file := valid + "\n[[mount]]\npath = \"/fallback_file\"\n"
	if err := os.WriteFile(path, []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	e := NewEditor(path, func(*config.Config) []error { return nil })
	elsewhere := filepath.Join(t.TempDir(), "elsewhere")
	mount := Table{Name: "mount", Index: 1}
	for _, tt := range []struct {
		key string
		ok  bool
	}{
		{"listener_users_file", false},
		{"listener_url_key_file", false},
		{"srt_passphrase_file", false},
		{"fallback_file", true},
		{"preroll_file", true},
	} {
		snap, err := e.Load()
		if err != nil {
			t.Fatal(err)
		}
		if err := snap.Document.Set(mount, tt.key, elsewhere); err != nil {
			t.Fatal(err)
		}
		if p := e.CheckValues(snap.Document); (len(p) == 0) != tt.ok {
			t.Errorf("%s outside the directory for mount /fallback_file: problems %v", tt.key, p)
		}
	}
}

// TestCheckOtherSpellings checks that a file another setting names is
// refused under any name that leads to it, a link included, while a
// setting may name its own file otherwise, and that a new file beside
// the configuration is accepted, both when the configuration's own path
// is relative and when it is not.
func TestCheckOtherSpellings(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "skywave.toml")
	for _, name := range []string{"relay.password", "users", "new.users"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("relay.password", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(dir, "relay.password"), filepath.Join(dir, "hard")); err != nil {
		t.Fatal(err)
	}
	// Whether RELAY.password is the same file depends on the file system.
	_, err := os.Stat(filepath.Join(dir, "RELAY.password"))
	sameInAnyCase := err == nil
	file := valid + "\n[[mount]]\npath = \"/a\"\nrelay_url = \"http://source@origin.example.com:8000/a\"\nrelay_password_file = \"relay.password\"\nlistener_users_file = \"users\"\n\n[[mount]]\npath = \"/b\"\n"
	if err := os.WriteFile(path, []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	a, b := Table{Name: "mount", Index: 1}, Table{Name: "mount", Index: 2}
	for _, tt := range []struct {
		table Table
		key   string
		name  string
		ok    bool
	}{
		{b, "listener_users_file", "./relay.password", false},
		{b, "listener_users_file", "sub/../relay.password", false},
		{b, "listener_users_file", filepath.Join(dir, "relay.password"), false},
		{b, "listener_users_file", "link", false},
		{b, "listener_users_file", "hard", false},
		{b, "listener_users_file", "RELAY.password", !sameInAnyCase},
		{b, "listener_users_file", "new.users", true},
		{b, "listener_users_file", filepath.Join(dir, "new.users"), true},
		{a, "listener_users_file", "./users", true},
		{a, "listener_users_file", "sub/../users", true},
	} {
		for _, configPath := range []string{path, "skywave.toml", "./skywave.toml"} {
			e := NewEditor(configPath, func(*config.Config) []error { return nil })
			snap, err := e.Load()
			if err != nil {
				t.Fatal(err)
			}
			if err := snap.Document.Set(tt.table, tt.key, tt.name); err != nil {
				t.Fatal(err)
			}
			if p := e.CheckValues(snap.Document); (len(p) == 0) != tt.ok {
				t.Errorf("with -config %s, %s = %q: problems %v", configPath, tt.key, tt.name, p)
			}
		}
	}
}
