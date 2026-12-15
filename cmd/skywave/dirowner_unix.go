// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build unix

package main

import (
	"fmt"
	"os"
	"os/user"
	"strconv"
	"syscall"
)

// checkDirOwner refuses to write in dir, the directory of a
// configuration, unless this command runs as the user it belongs to.
// Root is no exception: another user who can change the directory
// could lead root's writes elsewhere through a link, so whoever runs
// Skywave owns its configuration's directory, and commands that write
// there run as that user.
func checkDirOwner(dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("the directory %s could not be read: %w", dir, err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	uid := os.Geteuid()
	if int(st.Uid) == uid {
		return nil
	}
	owner := strconv.FormatUint(uint64(st.Uid), 10)
	if u, err := user.LookupId(owner); err == nil {
		return fmt.Errorf("the directory %s belongs to the user %s, but this command runs as %s; run it as %s, for example with sudo -u %s, so that only the directory's owner writes in it", dir, u.Username, userName(uid), u.Username, u.Username)
	}
	return fmt.Errorf("the directory %s belongs to user ID %s, but this command runs as %s; run it as the directory's owner, so that only that user writes in it", dir, owner, userName(uid))
}

// userName names the user with ID uid.
func userName(uid int) string {
	id := strconv.Itoa(uid)
	if u, err := user.LookupId(id); err == nil {
		return "the user " + u.Username
	}
	return "user ID " + id
}
