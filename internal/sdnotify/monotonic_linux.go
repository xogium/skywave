// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package sdnotify

import (
	"syscall"
	"unsafe"
)

// clockMonotonic is CLOCK_MONOTONIC's ID in clock_gettime(2).
const clockMonotonic = 1

// monotonicUsec reads CLOCK_MONOTONIC in microseconds, the clock systemd
// compares MONOTONIC_USEC with. The standard library does not expose it,
// so it is read with the system call itself.
func monotonicUsec() (uint64, bool) {
	var ts syscall.Timespec
	//nolint:gosec // clock_gettime writes the Timespec that the pointer names, and nothing else.
	if _, _, errno := syscall.Syscall(syscall.SYS_CLOCK_GETTIME, clockMonotonic, uintptr(unsafe.Pointer(&ts)), 0); errno != 0 {
		return 0, false
	}
	return uint64(ts.Sec)*1_000_000 + uint64(ts.Nsec)/1_000, true //nolint:gosec // The monotonic clock is never negative.
}
