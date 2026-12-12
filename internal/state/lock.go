// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package state

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/xogium/skywave/internal/filelock"
)

// LockName is the file in the state directory that a process locks
// while it reads, changes and writes the state file, so that the server
// and a command such as skywave reset-two-step never overwrite each
// other's changes. It is empty and stays in place.
const LockName = ".state.lock"

// Waiting for the lock.
const (
	// lockWait is how long an update waits for another process to
	// release the lock before it fails.
	lockWait = 10 * time.Second
	// lockRetry is how often it tries again meanwhile.
	lockRetry = 10 * time.Millisecond
)

// lock makes the state directory, with mode 0700, if it does not exist,
// and takes the lock on its lock file, waiting up to lockWait for
// another process to release it. It returns the function that releases
// it. The operating system releases it too when the process ends, so a
// crash never leaves it held.
func (s *Store) lock() (unlock func() error, err error) {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return nil, fmt.Errorf("the state directory %s could not be made: %w", s.dir, err)
	}
	path := filepath.Join(s.dir, LockName)
	deadline := time.Now().Add(lockWait)
	for {
		unlock, held, err := filelock.Try(path)
		if err != nil {
			return nil, fmt.Errorf("the state file's lock %s could not be taken: %w", path, err)
		}
		if !held {
			return unlock, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("the state file's lock %s was held by another process for more than %s", path, lockWait)
		}
		time.Sleep(lockRetry)
	}
}
