// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build unix

package main

import (
	"errors"
	"os"
	"syscall"
)

// configOwner returns the owner of the configuration's directory dir and
// that user's name, and false when it cannot be told.
func configOwner(dir string) (uint32, string, bool) {
	e, err := lstatEntry(dir)
	if err != nil {
		return 0, "", false
	}
	return e.uid, userName(int(e.uid)), true
}

// userIDs is true where processes run as a user ID, so that euid 0 is
// root.
const userIDs = true

// effectiveUID returns the user ID the command runs as.
func effectiveUID() uint32 { return uint32(os.Geteuid()) } //nolint:gosec // A user ID is never negative.

// lstatEntry returns the owner, group and mode of the file or directory
// at path, without following a link.
func lstatEntry(path string) (entryInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return entryInfo{}, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return entryInfo{}, errors.New("no owner is known for " + path)
	}
	return entryInfo{uid: st.Uid, gid: st.Gid, mode: info.Mode()}, nil
}
