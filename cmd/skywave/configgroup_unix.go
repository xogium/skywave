// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build unix

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// shareWithDirectoryGroup lets the group of path's directory read path,
// when root makes it in a directory of another group, as /etc/skywave
// is: the service reads its configuration through that group. Anyone
// else's file stays readable to them alone.
func shareWithDirectoryGroup(path string) error {
	if os.Getuid() != 0 {
		return nil
	}
	info, err := os.Stat(filepath.Dir(path))
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Gid == 0 {
		return nil
	}
	return giveGroupRead(path, int(st.Gid))
}

// giveGroupRead gives path the group gid, and that group leave to read it.
func giveGroupRead(path string, gid int) error {
	if err := os.Chown(path, -1, gid); err != nil {
		return fmt.Errorf("could not change its group: %w", err)
	}
	if err := os.Chmod(path, 0o640); err != nil { //nolint:gosec // The group is the service's own, which has to read the file.
		return fmt.Errorf("could not change its mode: %w", err)
	}
	return nil
}
