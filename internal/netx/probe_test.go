// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package netx

import (
	"testing"

	"github.com/xogium/skywave/internal/locktest"
)

func TestPerGroupProbe(t *testing.T) {
	g := NewPerGroup(1)
	locktest.ProbeWaitsFor(t, "the group's lock", &g.mu, g.Probe)
}
