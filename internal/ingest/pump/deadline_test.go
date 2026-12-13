// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package pump

import (
	"context"
	"testing"
	"time"
)

// TestDeadlineGuardStop ends the context just before Stop, so that the
// guard's hook may already be running in its own goroutine: no deadline
// may be set once Stop has returned. The race detector sees one that is,
// since set writes used without a lock, as net/http clears an HTTP/2
// response when its handler returns.
func TestDeadlineGuardStop(t *testing.T) {
	for range 2000 {
		ctx, cancel := context.WithCancel(t.Context())
		used := 0
		g := NewDeadlineGuard(ctx, func(time.Time) error {
			used++
			return nil
		})
		if err := g.Set(time.Now()); err != nil {
			t.Fatal(err)
		}
		cancel()
		g.Stop()
		if used > 2 {
			t.Fatalf("the deadline was set %d times, want at most once by Set and once by the hook", used)
		}
		used = -1
	}
}
