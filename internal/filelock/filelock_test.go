// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package filelock

import (
	"path/filepath"
	"testing"
)

func TestTry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	unlock, held, err := Try(path)
	if err != nil || held {
		t.Fatalf("Try on a free lock: held %t, %v", held, err)
	}
	if _, held, err := Try(path); err != nil || !held {
		t.Errorf("Try on a lock that is taken: held %t, %v", held, err)
	}
	if err := unlock(); err != nil {
		t.Fatal(err)
	}
	unlock, held, err = Try(path)
	if err != nil || held {
		t.Fatalf("Try on a released lock: held %t, %v", held, err)
	}
	if err := unlock(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Try(filepath.Join(path, "lock")); err == nil {
		t.Error("a lock below a file was taken")
	}
}
