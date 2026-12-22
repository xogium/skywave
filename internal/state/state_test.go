// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package state

import (
	"encoding/base64"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/auth"
)

func newTOTP(t *testing.T) *TOTP {
	t.Helper()
	secret, err := auth.NewTOTPSecret()
	if err != nil {
		t.Fatal(err)
	}
	_, hashes, err := auth.NewRecoveryCodes()
	if err != nil {
		t.Fatal(err)
	}
	return &TOTP{Secret: auth.EncodeTOTPSecret(secret), Recovery: hashes, Since: time.Unix(1_800_000_000, 0).UTC()}
}

func set(t *testing.T, s *Store, role string, next *TOTP) {
	t.Helper()
	if err := s.UpdateTOTP(role, func(*TOTP) (*TOTP, bool, error) { return next, true, nil }); err != nil {
		t.Fatal(err)
	}
}

func TestStoreKeepsTOTPAcrossOpens(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.TOTP(AdminRole); err != nil || got != nil {
		t.Fatalf("a new store has %v, %v", got, err)
	}
	want := newTOTP(t)
	set(t, s, AdminRole, want)
	set(t, s, "/live", newTOTP(t))

	info, err := os.Stat(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("the state file has mode %04o, want 0600", info.Mode().Perm())
	}
	if dinfo, err := os.Stat(dir); err != nil || runtime.GOOS != "windows" && dinfo.Mode().Perm() != 0o700 {
		t.Errorf("the state directory: %v, %v", dinfo.Mode(), err)
	}
	leftovers, err := filepath.Glob(filepath.Join(dir, ".state-*"))
	if err != nil || len(leftovers) != 0 {
		t.Errorf("temporary files were left: %v, %v", leftovers, err)
	}

	again, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, err := again.TOTP(AdminRole)
	if err != nil || got == nil || got.Secret != want.Secret || len(got.Recovery) != auth.RecoveryCodes || !got.Since.Equal(want.Since) {
		t.Fatalf("after opening again: %+v, %v", got, err)
	}
	got.Recovery[0] = "changed"
	if again2, err := again.TOTP(AdminRole); err != nil || again2.Recovery[0] == "changed" {
		t.Errorf("TOTP returned the store's own memory, or %v", err)
	}
}

func TestStoreNoticesAnotherWriter(t *testing.T) {
	dir := t.TempDir()
	server, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	set(t, server, AdminRole, newTOTP(t))
	set(t, server, "/live", newTOTP(t))

	// Another process, such as skywave reset-two-step, removes the entry.
	tool, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	set(t, tool, AdminRole, nil)

	if got, err := server.TOTP(AdminRole); err != nil || got != nil {
		t.Errorf("the server still sees %v, %v after another writer removed it", got, err)
	}
	if got, err := server.TOTP("/live"); err != nil || got == nil {
		t.Errorf("the other entry was lost: %v, %v", got, err)
	}
}

func TestUpdateTOTPCanDecline(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateTOTP(AdminRole, func(*TOTP) (*TOTP, bool, error) { return newTOTP(t), false, nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.Path()); !os.IsNotExist(err) {
		t.Errorf("a declined update wrote the file: %v", err)
	}
	if err := s.UpdateTOTP(AdminRole, func(*TOTP) (*TOTP, bool, error) { return &TOTP{Secret: "short"}, true, nil }); err == nil {
		t.Error("an invalid entry was stored")
	}
	if err := s.UpdateTOTP("live", func(*TOTP) (*TOTP, bool, error) { return newTOTP(t), true, nil }); err == nil {
		t.Error("a role that is neither admin nor a mount path was accepted")
	}
}

func TestOpenRefusesBadFiles(t *testing.T) {
	good := newTOTP(t)
	for name, content := range map[string]string{ //nolint:gosec // Invalid state files built from a random test secret.
		"not JSON":        "{",
		"wrong version":   `{"version": 2}`,
		"unknown field":   `{"version": 1, "extra": true}`,
		"two values":      `{"version": 1} {}`,
		"bad role":        `{"version": 1, "totp": {"live": {"secret": "` + good.Secret + `"}}}`,
		"null entry":      `{"version": 1, "totp": {"admin": null}}`,
		"bad secret":      `{"version": 1, "totp": {"admin": {"secret": "AAAA"}}}`,
		"bad hash":        `{"version": 1, "totp": {"admin": {"secret": "` + good.Secret + `", "recovery": ["xyz"]}}}`,
		"negative step":   `{"version": 1, "totp": {"admin": {"secret": "` + good.Secret + `", "last_step": -1}}}`,
		"too many hashes": `{"version": 1, "totp": {"admin": {"secret": "` + good.Secret + `", "recovery": [` + strings.Repeat(`"`+strings.Repeat("a", 64)+`",`, 10) + `"` + strings.Repeat("a", 64) + `"]}}}`,
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, FileName), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(dir); err == nil {
			t.Errorf("%s: the file was accepted", name)
		}
	}
	if runtime.GOOS != "windows" {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, FileName), []byte(`{"version": 1}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(dir, FileName), 0o644); err != nil { //nolint:gosec // The test makes the file readable by others on purpose.
			t.Fatal(err)
		}
		if _, err := Open(dir); err == nil || !strings.Contains(err.Error(), "mode 0600") {
			t.Errorf("a file others can read was accepted: %v", err)
		}
	}
}

func FuzzParse(f *testing.F) {
	f.Add([]byte(`{"version": 1}`))
	f.Add([]byte(`{"version": 1, "totp": {"admin": {"secret": "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ", "last_step": 5, "recovery": [], "since": "2026-12-10T00:00:00Z"}}}`))
	f.Add([]byte(`{"version": 1, "totp": {"/live": null}}`))
	f.Add([]byte(`[]`))
	f.Add([]byte(`{"version": 1, "keys": {"/live": {"user_id": "AAAAAAAAAAAAAAAAAAAAAA", "keys": [{"id": "AQID", "public_key": "pQEC", "name": "Key", "passkey": true, "added": "2026-12-10T00:00:00Z"}]}}}`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		data, err := parse(raw)
		if err != nil {
			return
		}
		for role, e := range data.TOTP {
			if checkRole(role) != nil || e == nil || checkTOTP(role, e) != nil {
				t.Fatalf("accepted an invalid entry for %q: %+v", role, e)
			}
		}
		if err := checkKeysAll(data.Keys); err != nil {
			t.Fatalf("accepted invalid keys: %v", err)
		}
	})
}

func newKeys(t *testing.T, seed byte) *Keys {
	t.Helper()
	id := make([]byte, 32)
	for i := range id {
		id[i] = seed
	}
	return &Keys{UserID: base64.RawURLEncoding.EncodeToString(id), Keys: []Key{{
		ID: base64.RawURLEncoding.EncodeToString([]byte{seed, 1, 2, 3}), PublicKey: base64.RawURLEncoding.EncodeToString([]byte{0xa5, 1, 2}),
		Name: "Key " + string(rune('A'+seed)), Passkey: true, Transports: []string{"usb"}, Added: time.Unix(1_800_000_000, 0).UTC(),
	}}}
}

func TestStoreKeepsKeys(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for i, role := range []string{AdminRole, "/live"} {
		k := newKeys(t, byte(i))
		if err := s.UpdateKeys(role, func(*Keys) (*Keys, bool, error) { return k, true, nil }); err != nil {
			t.Fatal(err)
		}
	}
	again, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	role, k, ok, err := again.KeysByUserID(newKeys(t, 1).UserID)
	if err != nil || !ok || role != "/live" || len(k.Keys) != 1 || k.Keys[0].Name != "Key B" || !k.Keys[0].Passkey {
		t.Fatalf("KeysByUserID = %q, %+v, %v, %v", role, k, ok, err)
	}
	if _, _, ok, err := again.KeysByUserID("nobody"); ok || err != nil {
		t.Errorf("an unknown user handle was found: %v", err)
	}
	// Removing the last key keeps the user handle for the next one.
	if err := again.UpdateKeys("/live", func(cur *Keys) (*Keys, bool, error) { cur.Keys = nil; return cur, true, nil }); err != nil {
		t.Fatal(err)
	}
	if got, err := again.Keys("/live"); err != nil || got != nil {
		t.Errorf("a role without keys has %+v, %v", got, err)
	}
	newID := func() (string, error) { return newKeys(t, 9).UserID, nil }
	if got, err := again.KeysForAdding("/live", newID); err != nil || got.UserID != newKeys(t, 1).UserID || len(got.Keys) != 0 {
		t.Errorf("after its last key is removed, the role has %+v to add to, %v", got, err)
	}
	if _, hadKeys, err := again.ResetTwoStep(AdminRole); err != nil || !hadKeys {
		t.Errorf("ResetTwoStep: had keys %v, %v", hadKeys, err)
	}
	if _, hadKeys, err := again.ResetTwoStep(AdminRole); err != nil || hadKeys {
		t.Errorf("a second ResetTwoStep: had keys %v, %v", hadKeys, err)
	}
	if got, err := again.KeysForAdding(AdminRole, newID); err != nil || got.UserID != newKeys(t, 0).UserID {
		t.Errorf("after a reset, the administrator has %+v to add to, %v", got, err)
	}
	// A role's first user handle is stored before it has a key.
	if _, err := again.KeysForAdding("/new", newID); err != nil {
		t.Fatal(err)
	}
	if role, _, ok, err := s.KeysByUserID(newKeys(t, 9).UserID); err != nil || !ok || role != "/new" {
		t.Errorf("the new user handle names %q, %v, %v", role, ok, err)
	}
	// A user handle or credential ID may not appear under two roles.
	dup := newKeys(t, 0)
	if err := again.UpdateKeys("/other", func(*Keys) (*Keys, bool, error) { return dup, true, nil }); err == nil {
		t.Error("a second role took the administrator's user handle and key")
	}
	for name, bad := range map[string]func(k *Keys){
		"long name":  func(k *Keys) { k.Keys[0].Name = strings.Repeat("x", MaxKeyName+1) },
		"empty name": func(k *Keys) { k.Keys[0].Name = " " },
		"line break": func(k *Keys) { k.Keys[0].Name = "a\nb" },
		"short user": func(k *Keys) { k.UserID = "AAAA" },
		"bad id":     func(k *Keys) { k.Keys[0].ID = "!" },
		"no key":     func(k *Keys) { k.Keys[0].PublicKey = "" },
		"bad aaguid": func(k *Keys) { k.Keys[0].AAGUID = "zz" },
		"too many": func(k *Keys) {
			for i := range MaxKeys {
				extra := k.Keys[0]
				extra.ID = base64.RawURLEncoding.EncodeToString([]byte{9, byte(i)})
				k.Keys = append(k.Keys, extra)
			}
		},
	} {
		k := newKeys(t, 7)
		bad(k)
		if err := again.UpdateKeys("/third", func(*Keys) (*Keys, bool, error) { return k, true, nil }); err == nil {
			t.Errorf("%s: invalid keys were stored", name)
		}
	}
}

// TestStoreReportsAMissingFile checks that a state file that held a
// second step and disappears is reported once, and that a store whose
// file never held one reports nothing.
func TestStoreReportsAMissingFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	var reported []string
	s.OnMissing(func(path string) { reported = append(reported, path) })
	if _, err := s.TOTP(AdminRole); err != nil {
		t.Fatal(err)
	}
	if len(reported) != 0 {
		t.Fatalf("a store without a file reported it missing: %q", reported)
	}
	set(t, s, AdminRole, newTOTP(t))
	if err := os.Remove(s.Path()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if cur, err := s.TOTP(AdminRole); err != nil || cur != nil {
			t.Fatalf("the TOTP setup of a removed file is %v, %v", cur, err)
		}
	}
	if len(reported) != 1 || reported[0] != s.Path() {
		t.Errorf("the removed file was reported %q, want once as %s", reported, s.Path())
	}
}

// TestOpenRefusesAWritableDir checks that a state directory other users
// may write to is refused, by Open and by Check.
func TestOpenRefusesAWritableDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no Unix modes")
	}
	for _, mode := range []fs.FileMode{0o770, 0o707, 0o777} {
		dir := filepath.Join(t.TempDir(), "state")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(dir); err == nil || !strings.Contains(err.Error(), "can be written by other users") {
			t.Errorf("Open of a directory with mode %04o returned %v", mode, err)
		}
		if err := Check(dir); err == nil {
			t.Errorf("Check of a directory with mode %04o returned nil", mode)
		}
	}
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil { //nolint:gosec // The mode under test.
		t.Fatal(err)
	}
	if _, err := Open(dir); err != nil {
		t.Errorf("Open of a directory with mode 0755 returned %v", err)
	}
}

// TestUpdatesSeeTheOtherSecondStep checks that UpdateTOTPSeeingKeys and
// UpdateKeysSeeingTOTP give fn the other second step as it is when they
// write, even when another process changed it after this store last read
// the file, so that a change that would leave no second step can be
// refused there.
func TestUpdatesSeeTheOtherSecondStep(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	set(t, s, AdminRole, newTOTP(t))
	if err := s.UpdateKeys(AdminRole, func(*Keys) (*Keys, bool, error) { return newKeys(t, 1), true, nil }); err != nil {
		t.Fatal(err)
	}
	other, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	// The other process removes the keys; this store then sees none.
	if err := other.UpdateKeys(AdminRole, func(*Keys) (*Keys, bool, error) { return nil, true, nil }); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateTOTPSeeingKeys(AdminRole, func(_ *TOTP, k *Keys) (*TOTP, bool, error) {
		if k != nil {
			t.Errorf("the keys removed by another process are given as %+v", k)
		}
		return nil, false, nil
	}); err != nil {
		t.Fatal(err)
	}
	// The other process turns TOTP off; this store then sees it off.
	if err := s.UpdateKeys(AdminRole, func(*Keys) (*Keys, bool, error) { return newKeys(t, 2), true, nil }); err != nil {
		t.Fatal(err)
	}
	if err := other.UpdateTOTP(AdminRole, func(*TOTP) (*TOTP, bool, error) { return nil, true, nil }); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateKeysSeeingTOTP(AdminRole, func(k *Keys, cur *TOTP) (*Keys, bool, error) {
		if cur != nil || k == nil {
			t.Errorf("the update was given keys %+v and TOTP %+v, want keys and no TOTP", k, cur)
		}
		return nil, false, nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestStoreRefusesToOutgrowItsLimit checks that a change which would make
// the file larger than Skywave reads is refused, and leaves a file that
// the next start can open.
func TestStoreRefusesToOutgrowItsLimit(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	keys := newKeys(t, 0)
	keys.Keys[0].PublicKey = base64.RawURLEncoding.EncodeToString(make([]byte, 1<<10))
	withUser := func(i int) *Keys {
		k := keys.clone()
		k.UserID = base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf("%032d", i)))
		k.Keys[0].ID = base64.RawURLEncoding.EncodeToString([]byte(strconv.Itoa(i)))
		return k
	}
	// Most of the file is made at once, since each change writes it whole.
	s.mu.Lock()
	data := s.data.shallow()
	for i := range 2000 {
		data.Keys["/"+strconv.Itoa(i)] = withUser(i)
	}
	err = s.write(data)
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	add := func(i int) error {
		many := withUser(10000 + i)
		for n := 1; n < 20; n++ {
			k := newKeys(t, byte(n)).Keys[0]
			k.PublicKey = keys.Keys[0].PublicKey
			k.ID = base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf("%d.%d", i, n)))
			many.Keys = append(many.Keys, k)
		}
		return s.UpdateKeys("/more"+strconv.Itoa(i), func(*Keys) (*Keys, bool, error) { return many, true, nil })
	}
	for i := 0; err == nil; i++ {
		if i == 200 {
			t.Fatal("the state file grew without a limit")
		}
		err = add(i)
	}
	if !strings.Contains(err.Error(), "so the change was not saved") {
		t.Fatalf("the change that made the file too large was refused with %v", err)
	}
	if _, err := Open(dir); err != nil {
		t.Errorf("after a refused change, the state cannot be opened: %v", err)
	}
	if err := s.UpdateKeys("/0", func(*Keys) (*Keys, bool, error) { return nil, true, nil }); err != nil {
		t.Errorf("after a refused change, keys cannot be removed: %v", err)
	}
}

// TestWriteRemovesLeftovers checks that the next write removes the
// temporary files that a crash left, and nothing else.
func TestWriteRemovesLeftovers(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".state-123456.json", "other.json", ".state-notes"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	set(t, s, AdminRole, newTOTP(t))
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if slices.Contains(names, ".state-123456.json") {
		t.Errorf("the file that a crash left is still there: %q", names)
	}
	for _, want := range []string{FileName, "other.json", ".state-notes"} {
		if !slices.Contains(names, want) {
			t.Errorf("%s is gone; the directory holds %q", want, names)
		}
	}
}
