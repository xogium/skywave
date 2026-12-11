// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package mount

import (
	"testing"

	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/locktest"
)

// TestRegistryProbe checks that Probe waits for the registry's lock and
// for every lock of every mount that it takes itself; the Output's lock
// is checked in package stream.
func TestRegistryProbe(t *testing.T) {
	reg, err := NewRegistry(testMount("").MountSettings, []config.Mount{testMount("/a"), testMount("/b")}, 0)
	if err != nil {
		t.Fatal(err)
	}
	b := reg.Lookup("/b")
	locktest.ProbeWaitsFor(t, "the registry's lock", &reg.mu, reg.Probe)
	locktest.ProbeWaitsFor(t, "a mount's lock", &b.mu, reg.Probe)
	for _, i := range []int{0, listenerShards - 1} {
		locktest.ProbeWaitsFor(t, "a listener shard's lock", &b.listeners.shards[i].mu, reg.Probe)
	}
}
