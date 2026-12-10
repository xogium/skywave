// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package auth

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadPassphrase(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for content, want := range map[string]string{
		"0123456789":                       "0123456789",
		"correct horse battery\n":          "correct horse battery",
		"correct horse battery\r\n":        "correct horse battery",
		strings.Repeat("p", MaxPassphrase): strings.Repeat("p", MaxPassphrase),
	} {
		got, err := LoadPassphrase(write("ok", content))
		if err != nil || got != want {
			t.Errorf("LoadPassphrase(%q) = %q, %v; want %q", content, got, err, want)
		}
	}
	for _, content := range []string{
		"", "short\n", "123456789",
		strings.Repeat("p", MaxPassphrase+1),
		"first line\nsecond line\n",
		"tab\tin the middle",
		"\xff\xfe not utf-8 at all",
	} {
		if got, err := LoadPassphrase(write("bad", content)); err == nil {
			t.Errorf("LoadPassphrase(%q) = %q, want an error", content, got)
		}
	}
	if _, err := LoadPassphrase(filepath.Join(dir, "missing")); err == nil {
		t.Error("LoadPassphrase of a missing file succeeded")
	}
}
