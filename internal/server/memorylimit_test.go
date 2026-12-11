// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"fmt"
	"math"
	"runtime/debug"
	"testing"

	"github.com/xogium/skywave/internal/observe/observetest"
)

func TestMemoryLimit(t *testing.T) {
	for _, c := range []struct{ configured, start, want int64 }{
		{0, math.MaxInt64, math.MaxInt64},
		{0, 512 << 20, 512 << 20},
		{256 << 20, math.MaxInt64, 256 << 20},
		{256 << 20, 512 << 20, 256 << 20},
	} {
		if got := memoryLimit(c.configured, c.start); got != c.want {
			t.Errorf("memoryLimit(%d, %d) = %d, want %d", c.configured, c.start, got, c.want)
		}
	}
}

// TestReloadMemoryLimit checks that server.memory_limit sets the Go
// runtime's soft memory limit at start and on every reload, and that
// removing it restores the limit the process started with.
func TestReloadMemoryLimit(t *testing.T) {
	t.Cleanup(func() { debug.SetMemoryLimit(startMemoryLimit) })
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := fmt.Sprintf("%q", freeAddr(t))
	s, path := reloadable(t, &logs, a, "memory_limit = 134217728")
	if got := debug.SetMemoryLimit(-1); got != 128<<20 {
		t.Fatalf("the memory limit at start is %d, want %d", got, 128<<20)
	}
	_, done := start(ctx, t, s)

	writeTOML(t, path, a, "memory_limit = 268435456")
	if _, err := s.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if got := debug.SetMemoryLimit(-1); got != 256<<20 {
		t.Errorf("the memory limit after a reload is %d, want %d", got, 256<<20)
	}

	writeTOML(t, path, a, "")
	if _, err := s.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if got := debug.SetMemoryLimit(-1); got != startMemoryLimit {
		t.Errorf("the memory limit after removing the key is %d, want the one at start, %d", got, startMemoryLimit)
	}

	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v", err)
	}
}
