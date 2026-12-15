// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build linux

package sandbox

import (
	"errors"
	"fmt"
	"os"
	"syscall"

	"github.com/landlock-lsm/go-landlock/landlock"
	ll "github.com/landlock-lsm/go-landlock/landlock/syscall"
)

const (
	readFile  = ll.AccessFSReadFile
	writeFile = readFile | ll.AccessFSWriteFile | ll.AccessFSTruncate
	readDir   = readFile | ll.AccessFSReadDir
	// writeDir leaves out making links, devices, pipes and sockets, and
	// moving a file from one directory to another, which Skywave never
	// does: it renames a file only within its directory.
	writeDir = readDir | writeFile | ll.AccessFSRemoveDir | ll.AccessFSRemoveFile | ll.AccessFSMakeDir | ll.AccessFSMakeReg
)

// Restrict takes away from every thread of the process all access to
// files beyond r, or, with r.ReadAll, all but reading, and running any program, and keeps it from sending a
// signal to a process outside its Landlock domain. It uses the highest
// Landlock ABI that the kernel offers, and returns it; 0 means that the
// kernel offers none and that nothing was restricted. Entries that do
// not exist are left out. It returns ErrBlocked when a system call
// filter refuses Landlock, and restricts nothing then. The restriction cannot be undone, and is
// inherited by every program the process could start.
func Restrict(r Rules) (int, error) {
	abi, err := ll.LandlockGetABIVersion()
	if errors.Is(err, syscall.EPERM) {
		return 0, ErrBlocked
	}
	if err != nil || abi < 1 {
		return 0, nil
	}
	handled := landlock.V11.HandledAccessFS
	if r.ReadAll {
		handled &^= readDir
	}
	var rules []landlock.Rule
	add := func(paths []string, file, dir landlock.AccessFSSet) {
		for _, p := range paths {
			info, err := os.Stat(p)
			if err != nil || anonymous(p) {
				continue
			}
			access := file
			if info.IsDir() {
				access = dir
			}
			if access &= handled; access != 0 {
				rules = append(rules, landlock.PathAccess(access, p).IgnoreIfMissing())
			}
		}
	}
	if !r.ReadAll {
		add(r.Read, readFile, readDir)
	}
	add(r.Write, writeFile, writeDir)
	add(r.Sockets, ll.AccessFSResolveUnix, ll.AccessFSResolveUnix)
	cfg := landlock.Config{HandledAccessFS: handled, Scoped: ll.ScopeSignal}
	if err := cfg.BestEffort().Restrict(rules...); err != nil {
		return 0, fmt.Errorf("the process could not be restricted with Landlock: %w", err)
	}
	return min(abi, 11), nil
}

// Magic numbers of the kernel's internal file systems for pipes and
// sockets, from statfs(2).
const (
	pipefsMagic = 0x50495045
	sockfsMagic = 0x534f434b
)

// anonymous reports whether p leads to a pipe or socket with no name in
// any file system, as /dev/stdin does when standard input is a pipe.
// The kernel takes no Landlock rule for such a file, and Landlock does
// not restrict opening it, so it needs none.
func anonymous(p string) bool {
	var st syscall.Statfs_t
	if err := syscall.Statfs(p, &st); err != nil {
		return false
	}
	return st.Type == pipefsMagic || st.Type == sockfsMagic
}
