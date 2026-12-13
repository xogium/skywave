// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build unix

package configfile

import (
	"fmt"
	"os"
	"syscall"
)

// keepOwner gives f the group of the file old describes, and its owner
// if this process may. The group matters most: the service reads its
// configuration through it, and keeping the mode with another group
// would let the wrong users read the file.
func keepOwner(f *os.File, old os.FileInfo) error {
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("could not read the new configuration file's owner: %w", err)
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
	if got.Uid != want.Uid && os.Geteuid() == 0 {
		if err := f.Chown(int(want.Uid), -1); err != nil {
			return fmt.Errorf("could not give the new configuration file the old one's owner: %w", err)
		}
	}
	return nil
}
