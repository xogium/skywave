// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"runtime/debug"

	"github.com/xogium/skywave/internal/config"
)

// startMemoryLimit is the Go runtime's soft memory limit when the process
// started: the one the GOMEMLIMIT environment variable sets, or none,
// which the runtime reports as the largest int64.
var startMemoryLimit = debug.SetMemoryLimit(-1)

// memoryLimit returns the soft memory limit for server.memory_limit
// configured: configured itself, or start when it is 0, so that removing
// the key on a reload restores the limit Skywave started with.
func memoryLimit(configured, start int64) int64 {
	if configured > 0 {
		return configured
	}
	return start
}

// applyMemoryLimit sets the Go runtime's soft memory limit from cfg. The
// garbage collector then works harder as the process nears it, instead
// of letting the heap grow to twice its live data first.
func applyMemoryLimit(cfg *config.Config) {
	debug.SetMemoryLimit(memoryLimit(int64(cfg.Server.MemoryLimit), startMemoryLimit))
}
