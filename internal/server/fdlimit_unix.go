// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build darwin || linux || freebsd

package server

import (
	"fmt"
	"syscall"
)

// openFileLimit returns the process's soft limit on open files. The Go
// runtime has already raised it to the hard limit at startup.
func openFileLimit() (limit uint64, ok bool, err error) {
	var rl syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &rl); err != nil {
		return 0, false, fmt.Errorf("could not read the open-file limit: %w", err)
	}
	return uint64(rl.Cur), true, nil //nolint:unconvert // Rlimit.Cur is int64 on FreeBSD and uint64 elsewhere.
}
