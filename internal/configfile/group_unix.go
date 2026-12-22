// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build unix

package configfile

import (
	"fmt"
	"os"
	"syscall"
)

// keepGroup gives f the group of the file old describes: keeping the mode
// with another group would let the wrong users read the file.
func keepGroup(f *os.File, old os.FileInfo) error {
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("could not read the new configuration file's group: %w", err)
	}
	want, ok := old.Sys().(*syscall.Stat_t)
	got, ok2 := info.Sys().(*syscall.Stat_t)
	if !ok || !ok2 {
		return nil
	}
	if got.Gid != want.Gid {
		if err := f.Chown(-1, int(want.Gid)); err != nil {
			return fmt.Errorf("could not give the new configuration file the old one's group: %w", err)
		}
	}
	return nil
}
