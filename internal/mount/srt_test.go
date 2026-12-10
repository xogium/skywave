// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package mount

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xogium/skywave/internal/auth/authtest"
	"github.com/xogium/skywave/internal/config"
)

func TestSRTPassphrase(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "passphrase")
	if err := os.WriteFile(file, []byte("first passphrase\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	defaults := config.DefaultMountSettings()
	defaults.SourcePasswordHash = authtest.Hash(t, "hackme")
	live := config.Mount{Path: "/live", SRTPassphraseFile: file, MountSettings: defaults}
	plain := config.Mount{Path: "/plain", MountSettings: defaults}
	reg, err := NewRegistry(defaults, []config.Mount{live, plain}, 4)
	if err != nil {
		t.Fatal(err)
	}
	if got := reg.Lookup("/live").SRTPassphrase(); got != "first passphrase" {
		t.Errorf("/live's passphrase is %q", got)
	}
	if got := reg.Lookup("/plain").SRTPassphrase(); got != "" {
		t.Errorf("/plain has the passphrase %q", got)
	}
	if got := reg.ForSource("/other").SRTPassphrase(); got != "" {
		t.Errorf("a mount created on the fly has the passphrase %q", got)
	}

	// A reload reads the file again.
	if err := os.WriteFile(file, []byte("second passphrase\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	u, err := reg.Prepare(defaults, []config.Mount{live, plain}, 4)
	if err != nil {
		t.Fatal(err)
	}
	reg.Apply(u)
	if got := reg.Lookup("/live").SRTPassphrase(); got != "second passphrase" {
		t.Errorf("after a reload /live's passphrase is %q", got)
	}

	// A file that cannot be used rejects the reload and changes nothing.
	if err := os.WriteFile(file, []byte("short\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Prepare(defaults, []config.Mount{live, plain}, 4); err == nil || !strings.Contains(err.Error(), "mount /live has an srt_passphrase_file that cannot be used") {
		t.Errorf("Prepare with a short passphrase returned %v", err)
	}
	if got := reg.Lookup("/live").SRTPassphrase(); got != "second passphrase" {
		t.Errorf("after a rejected reload /live's passphrase is %q", got)
	}
}
