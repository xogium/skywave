// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package eventually lets tests wait for a condition that another
// goroutine or process makes true.
package eventually

import (
	"testing"
	"time"
)

// True calls cond until it returns true, failing t if it has not within
// limit; what describes the condition in the failure message. cond is
// called every thousandth of limit, and at most every millisecond.
func True(t testing.TB, limit time.Duration, what string, cond func() bool) {
	t.Helper()
	poll := max(limit/1000, time.Millisecond)
	deadline := time.Now().Add(limit)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %s waiting for %s", limit, what)
		}
		time.Sleep(poll)
	}
}
