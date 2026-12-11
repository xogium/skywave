// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package httpstream

import (
	"log/slog"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/locktest"
	"github.com/xogium/skywave/internal/observe"
)

// TestHandlerProbe checks that Probe waits for the HLS sessions' lock;
// the per-address counts' locks are checked in package netx.
func TestHandlerProbe(t *testing.T) {
	h := NewHandler(Options{WriteTimeout: time.Second, MaxListeners: 10}, auth.NewVerifier(1), &observe.Counters{}, slog.New(slog.DiscardHandler))
	locktest.ProbeWaitsFor(t, "the HLS sessions' lock", &h.hls.mu, h.Probe)
}
