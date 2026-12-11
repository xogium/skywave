// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package auth

import (
	"testing"

	"github.com/xogium/skywave/internal/locktest"
)

func TestVerifierProbe(t *testing.T) {
	v := NewVerifier(1)
	locktest.ProbeWaitsFor(t, "the backoff's lock", &v.backoff.mu, v.Probe)
	locktest.ProbeWaitsFor(t, "the remembered checks' lock", &v.memory.mu, v.Probe)
}
