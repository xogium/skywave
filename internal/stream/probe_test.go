// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package stream

import (
	"testing"

	"github.com/xogium/skywave/internal/locktest"
)

func TestOutputProbe(t *testing.T) {
	o := NewOutput(1<<16, 64, 0)
	locktest.ProbeWaitsFor(t, "the Output's lock", &o.mu, o.Probe)
}
