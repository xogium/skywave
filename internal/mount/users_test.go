// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package mount

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/config"
)

// writeUsers writes a users file holding the accounts names, each with
// testHash, and returns its path.
func writeUsers(t *testing.T, path string, names ...string) string {
	t.Helper()
	var b strings.Builder
	for _, n := range names {
		b.WriteString(n + ":" + testHash + "\n")
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestListenerUsers(t *testing.T) {
	dir := t.TempDir()
	shared := writeUsers(t, filepath.Join(dir, "shared"), "alice")
	own := writeUsers(t, filepath.Join(dir, "own"), "bob")
	defaults := testMount("").MountSettings
	defaults.ListenerUsersFile = shared
	a := testMount("/a")
	a.ListenerUsersFile = own
	reg, err := NewRegistry(defaults, []config.Mount{a, testMount("/open")}, 4)
	if err != nil {
		t.Fatal(err)
	}
	known := func(m *Mount, user string) bool {
		name, _ := m.Access().UserCheck(user)
		return name == user
	}
	if !known(reg.Lookup("/a"), "bob") || known(reg.Lookup("/a"), "alice") {
		t.Error("/a does not use its own users file")
	}
	if reg.Lookup("/open").Access().Restricted() {
		t.Error("/open restricts listeners although it sets no users file")
	}
	dyn := reg.ForSource("/x")
	if dyn == nil || !known(dyn, "alice") {
		t.Error("a mount created on the fly does not use the users file of mount_defaults")
	}

	// A reload reads the files again.
	writeUsers(t, own, "bob", "carol")
	reload(t, reg, defaults, a, testMount("/open"))
	if !known(reg.Lookup("/a"), "carol") {
		t.Error("the reload did not read /a's users file again")
	}

	// A file that cannot be used rejects the reload.
	if err := os.WriteFile(own, []byte("carol\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Prepare(defaults, []config.Mount{a}, 4); err == nil || !strings.Contains(err.Error(), "mount /a has a listener_users_file that cannot be used") {
		t.Errorf("Prepare with a broken users file: %v", err)
	}
	defaults.ListenerUsersFile = filepath.Join(dir, "missing")
	if _, err := NewRegistry(defaults, nil, 4); err == nil || !strings.Contains(err.Error(), "mount_defaults has a listener_users_file") {
		t.Errorf("NewRegistry with a missing users file: %v", err)
	}
}

func TestListenerURLKey(t *testing.T) {
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "url.key")
	if err := os.WriteFile(keyFile, []byte(auth.NewURLKey()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	defaults := testMount("").MountSettings
	defaults.ListenerURLKeyFile = keyFile
	reg, err := NewRegistry(defaults, []config.Mount{testMount("/a")}, 4)
	if err != nil {
		t.Fatal(err)
	}
	if reg.Lookup("/a").Access().Restricted() {
		t.Error("/a restricts listeners although it sets no URL key file")
	}
	if m := reg.ForSource("/x"); m == nil || !m.Access().Restricted() {
		t.Error("a mount created on the fly does not use the URL key file of mount_defaults")
	}
	if err := os.WriteFile(keyFile, []byte("made up\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Prepare(defaults, nil, 4); err == nil || !strings.Contains(err.Error(), "mount_defaults has a listener_url_key_file that cannot be used") {
		t.Errorf("Prepare with a made-up key: %v", err)
	}
}
