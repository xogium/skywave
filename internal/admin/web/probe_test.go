// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package web

import (
	"testing"

	"github.com/xogium/skywave/internal/locktest"
)

func TestHandlerProbe(t *testing.T) {
	f := newFixtureWith(t, true, nil)
	locktest.ProbeWaitsFor(t, "the sessions' lock", &f.h.sessions.mu, f.h.Probe)
	locktest.ProbeWaitsFor(t, "the ceremonies' lock", &f.h.ceremonies.mu, f.h.Probe)
	locktest.ProbeWaitsFor(t, "the lockouts' lock", &f.h.locks.mu, f.h.Probe)
}
