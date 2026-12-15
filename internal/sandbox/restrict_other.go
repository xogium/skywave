// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build !linux

package sandbox

// Restrict restricts nothing where there is no Landlock, and returns 0
// as the Landlock ABI used.
func Restrict(Rules) (int, error) { return 0, nil }
