// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"fmt"
	"syscall"
)

// prSetTHPDisable is the prctl operation PR_SET_THP_DISABLE, which the
// syscall package does not name.
const prSetTHPDisable = 41

// disableHugePages keeps Linux from backing this process's memory with
// transparent huge pages. By default the kernel may merge a range of
// which only a few small pages are in use into one huge page of 2 MiB,
// and so fill again what the Go runtime gave back; the runtime does not
// know, and gives it back only after using it once more. The memory of a
// server whose listeners come and go is full of such ranges.
//
// It changes only what the kernel does from now on, so it is called
// before the memory grows. The setting is the whole process's, whichever
// thread makes the call.
func disableHugePages() error {
	if _, _, errno := syscall.RawSyscall6(syscall.SYS_PRCTL, prSetTHPDisable, 1, 0, 0, 0, 0); errno != 0 {
		return fmt.Errorf("prctl PR_SET_THP_DISABLE failed: %w", errno)
	}
	return nil
}
