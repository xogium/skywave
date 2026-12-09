// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build !(darwin || linux || freebsd)

package server

// openFiles reports that this platform does not list open files.
func openFiles() (int, bool) { return 0, false }

// cpuSeconds reports that this platform does not give the CPU time.
func cpuSeconds() (float64, bool) { return 0, false }
