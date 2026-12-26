// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"os"
	"strings"
	"testing"
)

// TestDisableHugePages checks that the kernel reports huge pages as
// turned off for the process.
func TestDisableHugePages(t *testing.T) {
	if err := disableHugePages(); err != nil {
		t.Fatal(err)
	}
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(status)) {
		if v, ok := strings.CutPrefix(line, "THP_enabled:"); ok {
			if got := strings.TrimSpace(v); got != "0" {
				t.Errorf("THP_enabled is %q, want 0", got)
			}
			return
		}
	}
	t.Skip("this kernel does not report whether a process may have huge pages")
}
