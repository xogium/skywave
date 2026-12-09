// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package auth

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const usersHash = "$argon2id$v=19$m=64,t=1,p=1$c2FsdHNhbHQ$AAAAAAAAAAAAAAAAAAAAAA"

func TestParseUsers(t *testing.T) {
	data := "# Listeners\n\nalice:" + usersHash + "\r\n  # indented comment\nbob smith: " + usersHash + " \n"
	users, err := ParseUsers([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	if len(users) != 2 || users["alice"] == nil || users["bob smith"] == nil {
		t.Fatalf("ParseUsers = %v, want alice and bob smith", users)
	}
	if users["alice"].String() != usersHash {
		t.Errorf("alice's hash is %s", users["alice"])
	}

	for data, want := range map[string]string{ //nolint:gosec // Malformed test accounts, not credentials.
		"alice " + usersHash:                       "line 1 has no colon",
		"\n:" + usersHash:                          "line 2 has an empty user name",
		strings.Repeat("a", 129) + ":" + usersHash: "longer than 128 bytes",
		"a:" + usersHash + "\na:" + usersHash:      `line 2 names the user "a" again`,
		"a:plain-password":                         `line 1 has an invalid hash for the user "a"`,
	} {
		if _, err := ParseUsers([]byte(data)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("ParseUsers(%q) error = %v, want one containing %q", data, err, want)
		}
	}

	users, err = ParseUsers(nil)
	if err != nil || users == nil || len(users) != 0 {
		t.Errorf("ParseUsers(nil) = %v, %v; want an empty, non-nil set", users, err)
	}
}

func TestLoadUsers(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "users")
	if err := os.WriteFile(path, []byte("alice:"+usersHash+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if users, err := LoadUsers(path); err != nil || len(users) != 1 {
		t.Errorf("LoadUsers = %v, %v", users, err)
	}
	if _, err := LoadUsers(filepath.Join(dir, "missing")); err == nil || !strings.Contains(err.Error(), "could not be opened") {
		t.Errorf("LoadUsers of a missing file: %v", err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadUsers(path); err == nil || !strings.Contains(err.Error(), "is invalid: line 1") {
		t.Errorf("LoadUsers of a bad file: %v", err)
	}
	big, err := os.Create(filepath.Join(dir, "big")) //nolint:gosec // A path in the test's temporary directory.
	if err != nil {
		t.Fatal(err)
	}
	if err := big.Truncate(MaxUsersFile + 1); err != nil {
		t.Fatal(err)
	}
	_ = big.Close() // Test cleanup.
	if _, err := LoadUsers(big.Name()); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("LoadUsers of a large file: %v", err)
	}
}

// TestDecoyCosts checks that unknown names are checked against a hash
// with the costs most accounts have, whatever the order of the map.
func TestDecoyCosts(t *testing.T) {
	hash := func(memory uint32) string {
		t.Helper()
		h, err := HashPassword([]byte("pw"), Params{Memory: memory, Time: 1, Threads: 1, SaltLen: 16, KeyLen: 32}, rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	file := "alice:" + hash(64) + "\nbob:" + hash(128) + "\ncarol:" + hash(128) + "\ndave:" + hash(256) + "\n"
	users, err := ParseUsers([]byte(file))
	if err != nil {
		t.Fatal(err)
	}
	for range 20 {
		_, h := NewAccess(nil, nil, Methods{Users: users}).UserCheck("mallory")
		if h.Params().Memory != 128 {
			t.Fatalf("the decoy has %d KiB of memory, want 128, the costs of most accounts", h.Params().Memory)
		}
	}
	// Equally common costs: the highest.
	delete(users, "carol")
	if _, h := NewAccess(nil, nil, Methods{Users: users}).UserCheck("mallory"); h.Params().Memory != 256 {
		t.Errorf("with no most common costs the decoy has %d KiB, want the highest, 256", h.Params().Memory)
	}
}

func TestAccessUserCheck(t *testing.T) {
	users, err := ParseUsers([]byte("alice:" + usersHash))
	if err != nil {
		t.Fatal(err)
	}
	a := NewAccess(nil, nil, Methods{Users: users})
	if !a.Restricted() || !a.HasUsers() {
		t.Error("an Access with users does not restrict listeners")
	}
	if name, h := a.UserCheck("alice"); name != "alice" || h != users["alice"] {
		t.Errorf("UserCheck(alice) = %q, %v", name, h)
	}
	// An unknown name is checked against a real hash under a name no
	// request can carry.
	if name, h := a.UserCheck("mallory"); name != noUser || h == nil {
		t.Errorf("UserCheck(mallory) = %q, %v", name, h)
	}
	if name, h := NewAccess(nil, nil, Methods{Users: Users{}}).UserCheck(""); name != noUser || h != nil {
		t.Errorf("UserCheck on an empty users file = %q, %v", name, h)
	}
	if NewAccess(nil, nil, Methods{}).Restricted() {
		t.Error("an Access without users restricts listeners")
	}
}
