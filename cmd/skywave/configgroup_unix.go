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

// shareWithDirectoryGroup lets the group of f's directory read f, when
// root makes it in a directory of another group, as /etc/skywave
// is: the service reads its configuration through that group. Anyone
// else's file stays readable to them alone.
func shareWithDirectoryGroup(f *os.File) error {
	if os.Getuid() != 0 {
		return nil
	}
	info, err := os.Stat(filepath.Dir(f.Name()))
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Gid == 0 {
		return nil
	}
	return giveGroupRead(f, int(st.Gid))
}

// giveGroupRead gives f the group gid, and that group leave to read it.
func giveGroupRead(f *os.File, gid int) error {
	if err := f.Chown(-1, gid); err != nil {
		return fmt.Errorf("could not change its group: %w", err)
	}
	if err := f.Chmod(0o640); err != nil {
		return fmt.Errorf("could not change its mode: %w", err)
	}
	return nil
}
