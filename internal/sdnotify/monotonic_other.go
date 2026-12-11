// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build !linux

package sdnotify

// monotonicUsec reports false: only systemd, which runs on Linux, reads
// MONOTONIC_USEC.
func monotonicUsec() (uint64, bool) { return 0, false }
