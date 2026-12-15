// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build unix

package filelock

import (
	"errors"
	"os"
	"syscall"
)

// Try opens path, creating it with mode 0600, and takes an
// exclusive flock on it without waiting. It reports held when another
// process holds the lock. It refuses a link in path's place, so that
// whoever can change the directory cannot make a process, root
// included, create a file where the link leads.
func Try(path string) (unlock func() error, held bool, err error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600) //nolint:gosec // The path is in a configured directory.
	if err != nil {
		return nil, false, err
	}
	fd := int(f.Fd())
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		cerr := f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, true, cerr
		}
		return nil, false, errors.Join(err, cerr)
	}
	// Closing the file releases the lock.
	return f.Close, false, nil
}
