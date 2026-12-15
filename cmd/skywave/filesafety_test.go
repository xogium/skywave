// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/xogium/skywave/internal/config"
)

// fakeTree answers lstat for a tree in which every entry belongs to
// root with mode 0755, except those it lists.
type fakeTree map[string]entryInfo

func (f fakeTree) lstat(path string) (entryInfo, error) {
	if e, ok := f[path]; ok {
		return e, nil
	}
	return entryInfo{mode: fs.ModeDir | 0o755}, nil
}

// serviceUID is the user ID of the configuration's owner in these tests.
const serviceUID = 990

func TestExposedAt(t *testing.T) {
	const skywaveGID = 50
	for _, tt := range []struct {
		name string
		tree fakeTree
		want string
	}{
		{"everything root's", fakeTree{}, ""},
		{"directory of root's and the group skywave, 0750", fakeTree{"/etc/skywave": {gid: skywaveGID, mode: fs.ModeDir | 0o750}}, ""},
		{"directory the group skywave may write to", fakeTree{"/etc/skywave": {gid: skywaveGID, mode: fs.ModeDir | 0o770}}, "/etc/skywave"},
		{"directory of root's group that it may write to", fakeTree{"/etc/skywave": {mode: fs.ModeDir | 0o770}}, ""},
		{"directory of another user", fakeTree{"/etc/skywave": {uid: 1000, mode: fs.ModeDir | 0o700}}, "/etc/skywave"},
		{"directory of the configuration's owner", fakeTree{"/etc/skywave": {uid: serviceUID, gid: skywaveGID, mode: fs.ModeDir | 0o700}}, ""},
		{"directory of the configuration's owner that its group may write to", fakeTree{"/etc/skywave": {uid: serviceUID, gid: skywaveGID, mode: fs.ModeDir | 0o770}}, "/etc/skywave"},
		{"directory above that another user may change", fakeTree{"/etc": {mode: fs.ModeDir | 0o777}}, "/etc"},
		{"sticky directory, entry of root's", fakeTree{"/etc": {mode: fs.ModeDir | fs.ModeSticky | 0o777}}, ""},
		{"sticky directory, file of another user", fakeTree{"/etc/skywave": {mode: fs.ModeDir | fs.ModeSticky | 0o777}, "/etc/skywave/users": {uid: 1000, mode: 0o600}}, "/etc/skywave"},
	} {
		if got := exposedAt("/etc/skywave/users", serviceUID, tt.tree.lstat); got != tt.want {
			t.Errorf("%s: exposedAt = %q, want %q", tt.name, got, tt.want)
		}
	}
}

// TestFileWarnings checks the warnings for files in a directory that the
// service's user may write to, in the layout that admin.edit_config
// needs, where only that directory holding the configuration file alone
// is writable, and in the same layout with a users file put there too.
func TestFileWarnings(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links need privileges on Windows")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	conf, editable := filepath.Join(root, "etc", "skywave"), filepath.Join(root, "etc", "skywave", "editable")
	if err := os.MkdirAll(editable, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("editable/skywave.toml", filepath.Join(conf, "skywave.toml")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"editable/skywave.toml", "users", "editable/users"} {
		if err := os.WriteFile(filepath.Join(conf, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writable := entryInfo{gid: 50, mode: fs.ModeDir | 0o770}
	for _, tt := range []struct {
		name     string
		tree     fakeTree
		edit     bool
		users    string
		warnings []string
	}{
		{"whole directory writable", fakeTree{conf: writable, editable: writable}, false, "users", []string{
			"the configuration file, " + filepath.Join(conf, "skywave.toml") + ", is in " + conf + ",",
			"the configuration file, " + filepath.Join(editable, "skywave.toml") + ", is in " + editable + ",",
			"the listener_users_file of mount /live, " + filepath.Join(conf, "users") + ", is in " + conf + ",",
		}},
		{"layout for edit_config", fakeTree{editable: writable}, true, "users", nil},
		{"layout for edit_config without it", fakeTree{editable: writable}, false, "users", []string{
			"the configuration file, " + filepath.Join(editable, "skywave.toml") + ", is in " + editable + ",",
		}},
		{"users file beside the configuration", fakeTree{editable: writable}, true, "editable/users", []string{
			"the listener_users_file of mount /live, " + filepath.Join(editable, "users") + ", is in " + editable + ",",
		}},
	} {
		cfg := &config.Config{Admin: config.Admin{EditConfig: tt.edit}, Mounts: []config.Mount{{Path: "/live"}}}
		cfg.Mounts[0].ListenerUsersFile = filepath.Join(conf, tt.users)
		got := fileWarnings(cfg, filepath.Join(conf, "skywave.toml"), serviceUID, tt.tree.lstat)
		if len(got) != len(tt.warnings) {
			t.Errorf("%s: %d warnings, want %d:\n%s", tt.name, len(got), len(tt.warnings), strings.Join(got, "\n"))
			continue
		}
		for i, w := range tt.warnings {
			if !strings.HasPrefix(got[i], w) {
				t.Errorf("%s: warning %d is %q, want it to start with %q", tt.name, i, got[i], w)
			}
		}
	}
}

func TestOwnerNote(t *testing.T) {
	if note := ownerNote("/etc/skywave", serviceUID, serviceUID, "the user skywave"); note != "" {
		t.Errorf("run as the owner, the note is %q", note)
	}
	note := ownerNote("/etc/skywave", serviceUID, 0, "the user skywave")
	if !strings.HasPrefix(note, "the configuration's directory /etc/skywave belongs to the user skywave, and this check ran as another user") {
		t.Errorf("run as root, the note is %q", note)
	}
}

// TestCheckWarns checks that skywave check, run as the owner of the
// configuration's directory, says nothing of who can change it while
// only that user can, and warns once others can, and still passes.
func TestCheckWarns(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("files have no Unix owner on Windows")
	}
	path := writeConfig(t, "")
	run1 := func() (string, string) {
		var stdout, stderr bytes.Buffer
		if status := run([]string{"check", "-config", path}, &stdout, &stderr); status != exitOK {
			t.Fatalf("status %d: %s", status, stderr.String())
		}
		return stdout.String(), stderr.String()
	}
	if _, stderr := run1(); stderr != "" {
		t.Errorf("in a directory of the user's own, skywave check wrote %q to standard error", stderr)
	}
	if err := os.Chmod(filepath.Dir(path), 0o777); err != nil { //nolint:gosec // The test needs a directory others can change.
		t.Fatal(err)
	}
	stdout, stderr := run1()
	if !strings.Contains(stderr, "skywave check: warning: the configuration file, ") || !strings.Contains(stdout, "is valid") {
		t.Errorf("in a directory others can change: stdout %q, stderr %q", stdout, stderr)
	}
}

// TestRootProblem checks that root refuses a configuration directory
// that another user can change, and that other users are never refused.
func TestRootProblem(t *testing.T) {
	const skywave = 967
	for _, tt := range []struct {
		name   string
		dir    entryInfo
		euid   uint32
		refuse bool
	}{
		{"root, a directory of the user skywave", entryInfo{uid: skywave, gid: skywave, mode: fs.ModeDir | 0o700}, 0, true},
		{"root, a directory of root that a group can change", entryInfo{uid: 0, gid: skywave, mode: fs.ModeDir | 0o770}, 0, true},
		{"root, a directory of root", entryInfo{uid: 0, gid: 0, mode: fs.ModeDir | 0o755}, 0, false},
		{"skywave, its own directory", entryInfo{uid: skywave, gid: skywave, mode: fs.ModeDir | 0o700}, skywave, false},
		{"skywave, a directory of root", entryInfo{uid: 0, gid: 0, mode: fs.ModeDir | 0o755}, skywave, false},
	} {
		lstat := func(string) (entryInfo, error) { return tt.dir, nil }
		if err := rootProblem("/etc/skywave/skywave.toml", "/etc/skywave", tt.euid, lstat); (err != nil) != tt.refuse {
			t.Errorf("%s: %v", tt.name, err)
		}
	}

	// The file itself, and the directories above its own.
	rootDir := entryInfo{uid: 0, gid: 0, mode: fs.ModeDir | 0o755}
	for _, tt := range []struct {
		name    string
		mine    string
		entry   entryInfo
		message string
	}{
		{"a file of the user skywave", "/etc/skywave/skywave.toml", entryInfo{uid: skywave, gid: skywave, mode: 0o600}, "the configuration file /etc/skywave/skywave.toml"},
		{"a file anyone may write", "/etc/skywave/skywave.toml", entryInfo{uid: 0, gid: 0, mode: 0o666}, "the configuration file /etc/skywave/skywave.toml"},
		{"a directory above of the user skywave", "/etc", entryInfo{uid: skywave, gid: skywave, mode: fs.ModeDir | 0o755}, "the directory /etc, on the way"},
	} {
		lstat := func(p string) (entryInfo, error) {
			if p == tt.mine {
				return tt.entry, nil
			}
			if p == "/etc/skywave/skywave.toml" {
				return entryInfo{uid: 0, gid: 0, mode: 0o600}, nil
			}
			return rootDir, nil
		}
		err := rootProblem("/etc/skywave/skywave.toml", "/etc/skywave", 0, lstat)
		if err == nil || !strings.Contains(err.Error(), tt.message) {
			t.Errorf("%s: %v, want a refusal naming %s", tt.name, err, tt.message)
		}
	}
}
