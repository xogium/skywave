// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package locktest checks, in tests, that a probe waits for a lock.
package locktest

import (
	"sync"
	"testing"
	"time"
)

// ProbeWaitsFor checks that probe does not return while mu, named name,
// is held, and returns once it is released.
func ProbeWaitsFor(t testing.TB, name string, mu *sync.Mutex, probe func()) {
	t.Helper()
	mu.Lock()
	done := make(chan struct{})
	go func() {
		probe()
		close(done)
	}()
	select {
	case <-done:
		mu.Unlock()
		t.Fatalf("Probe returned while %s was held", name)
	case <-time.After(100 * time.Millisecond):
	}
	mu.Unlock()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("Probe did not return within 5 seconds of %s being released", name)
	}
}
