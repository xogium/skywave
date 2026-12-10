// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package state

import (
	"os"
	"path/filepath"
	"runtime"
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
	})
}
