// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"fmt"
	"io/fs"
	"path/filepath"

	"github.com/xogium/skywave/internal/config"
)

// entryInfo is what the check of who can change a file needs to know of
// a file or directory: its owner, group and mode.
type entryInfo struct {
	uid, gid uint32
	mode     fs.FileMode
}

// othersMayChange reports whether a user other than root and owner may
// add, remove or rename the entries of a directory with info d.
func othersMayChange(d entryInfo, owner uint32) bool {
	return (d.uid != 0 && d.uid != owner) || d.mode&0o002 != 0 || (d.mode&0o020 != 0 && d.gid != 0)
}

// exposedAt returns the first directory on the way to path, an absolute
// name without links, in which a user other than root and owner could
// replace what leads to path, or "" when there is none or it cannot be
// told. In a sticky directory, only the owner of an entry may replace
// it, so one that belongs to root or owner is safe there.
func exposedAt(path string, owner uint32, lstat func(string) (entryInfo, error)) string {
	for child, dir := path, filepath.Dir(path); ; child, dir = dir, filepath.Dir(dir) {
		d, err := lstat(dir)
		if err != nil {
			return ""
		}
		if othersMayChange(d, owner) {
			c, err := lstat(child)
			if d.mode&fs.ModeSticky == 0 || err != nil || (c.uid != 0 && c.uid != owner) {
				return dir
			}
		}
		if dir == filepath.Dir(dir) {
			return ""
		}
	}
}

// fileWarnings returns a warning for each file that cfg, loaded from
// configPath, names, the configuration file included, that a user other
// than root and owner, the owner of the configuration's directory, could
// replace by a link: a command that root or owner runs on it, such as
// chmod or an editor, would then change the file the link leads to. The
// configuration file's own directory is left out when admin.edit_config
// is true, since Skywave must be able to write there.
func fileWarnings(cfg *config.Config, configPath string, owner uint32, lstat func(string) (entryInfo, error)) []string {
	files := append([]config.NamedFile{{Key: "the configuration file", Path: configPath}}, cfg.Files()...)
	var warnings []string
	seen := map[string]bool{}
	for i, f := range files {
		for _, p := range locations(f.Path) {
			if seen[p] {
				continue
			}
			seen[p] = true
			at := exposedAt(p, owner, lstat)
			if i == 0 && cfg.Admin.EditConfig && at == filepath.Dir(p) {
				at = exposedAt(filepath.Dir(p), owner, lstat)
			}
			if at != "" {
				warnings = append(warnings, fmt.Sprintf("%s, %s, is in %s, a directory that other users than root and the configuration directory's owner can change: someone acting as one of them could put a link to another file in its place, and a command run on it by root or that owner, such as chmod or an editor, would change that file. Keep it in a directory that only they can write to.", f.Key, p, at))
			}
		}
	}
	return warnings
}

// ownerNote returns what skywave check says when it runs as me, a user
// ID, and the configuration's directory dir belongs to the user ID
// owner, named name, or "" when they are the same.
func ownerNote(dir string, owner, me uint32, name string) string {
	if owner == me {
		return ""
	}
	return fmt.Sprintf("the configuration's directory %s belongs to %s, and this check ran as another user, so it could not show that Skywave, running as that user, can read every file. Run it as that user too, for example with sudo -u, and change files there only as that user.", dir, name)
}

// locations returns where the file at path is named from: its own entry,
// in its directory with any links resolved, and, when that entry is a
// link, the file it leads to. It returns nothing for a file it cannot
// find, which the rest of the check reports.
func locations(path string) []string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return nil
	}
	entry := filepath.Join(dir, filepath.Base(abs))
	target, err := filepath.EvalSymlinks(entry)
	switch {
	case err != nil:
		return nil
	case target == entry:
		return []string{entry}
	}
	return []string{entry, target}
}

// rootProblem returns why a command that runs as root, euid 0, refuses
// the configuration file at path, in the directory dir, when a user
// other than root can change it, as lstat tells: the file itself, the
// file a link at path leads to, dir, or a directory on the way to dir.
// It returns nil otherwise. That user would write the configuration, so
// it could lead root to read files and send them to a relay, or to
// create files where links lead. A command that does not run as root is
// never refused here.
func rootProblem(path, dir string, euid uint32, lstat func(string) (entryInfo, error)) error {
	if euid != 0 {
		return nil
	}
	const run = "and this command runs as root, which that user could lead through the configuration to read or create other files; run it as the user Skywave runs as, for example with sudo -u skywave"
	if d, err := lstat(dir); err == nil && othersMayChange(d, 0) {
		return fmt.Errorf("the configuration's directory %s can be changed by a user other than root, %s", dir, run)
	}
	if above := exposedAt(dir, 0, lstat); above != "" {
		return fmt.Errorf("the directory %s, on the way to the configuration's directory %s, can be changed by a user other than root, %s", above, dir, run)
	}
	file := path
	if target, err := filepath.EvalSymlinks(path); err == nil {
		file = target
	}
	if f, err := lstat(file); err == nil && othersMayChange(f, 0) {
		return fmt.Errorf("the configuration file %s can be changed by a user other than root, %s", file, run)
	}
	return nil
}
