// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build unix

package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

// checkStateOwner refuses to change a state directory that belongs to
// another user than the one running the command, since the state file
// it wrote, with mode 0600, would then be unreadable to the server.
func checkStateOwner(dir string) error {
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("the state directory %s does not exist, so there is no second step to turn off", dir)
	}
	if err != nil {
		return fmt.Errorf("the state directory %s could not be read: %w", dir, err)
	}
	// A link could lead to a directory of the user running the command
	// and pass the check below, and be replaced afterwards.
	if !info.IsDir() {
		return fmt.Errorf("the state directory %s is not a directory but a link or another kind of file; name the directory itself in server.state_dir", dir)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	if uid := os.Getuid(); int(st.Uid) != uid {
		return fmt.Errorf("the state directory %s belongs to user ID %d, but this command runs as user ID %d; run it as the user Skywave runs as, for example with sudo -u skywave, so that the server can still read the state file", dir, st.Uid, uid)
	}
	return nil
}
