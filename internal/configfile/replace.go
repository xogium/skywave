// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package configfile

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/xogium/skywave/internal/config"
)

// Read returns the contents of the configuration file at path.
func Read(path string) ([]byte, error) {
	f, err := os.Open(path) //nolint:gosec // The operator chose the path of the configuration.
	if err != nil {
		return nil, fmt.Errorf("could not open the configuration file: %w", err)
	}
	data, err := io.ReadAll(io.LimitReader(f, config.MaxFileSize+1))
	if err = errors.Join(err, f.Close()); err != nil {
		return nil, fmt.Errorf("could not read the configuration file: %w", err)
	}
	if len(data) > config.MaxFileSize {
		return nil, fmt.Errorf("the configuration file %s is larger than the %d byte limit", path, config.MaxFileSize)
	}
	return data, nil
}

// Replace puts data in the file at path, which must exist and still hold
// old, what Read returned before; otherwise it returns ErrChanged and
// changes nothing. It does so in one step: a reader finds the old
// contents or the new, never a part, also after a crash. The file keeps
// its mode and group, and its owner when this process may set it. A
// symbolic link stays, and the file it leads to is replaced.
//
// Root may run this on a file whose directory another user can write
// to. The comparison is therefore made on the file that is replaced,
// and everything from there on through the directory opened before it,
// so that a link put in place meanwhile cannot lead elsewhere.
func Replace(path string, old, data []byte) (err error) {
	if len(data) > config.MaxFileSize {
		return fmt.Errorf("the configuration would be larger than the %d byte limit", config.MaxFileSize)
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return fmt.Errorf("could not find the configuration file: %w", err)
	}
	name := filepath.Base(path)
	dir, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return fmt.Errorf("could not open the configuration file's directory: %w", err)
	}
	defer func() { err = errors.Join(err, dir.Close()) }()
	info, err := unchanged(dir, name, path, old)
	if err != nil {
		return err
	}
	// The new file has mode 0600 until it is written, so that its hashes
	// are never open to more than the old file's were.
	tmpName := tempName()
	tmp, err := dir.OpenFile(tmpName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("could not make a new configuration file beside the old one: %w", err)
	}
	open := true
	defer func() {
		if err == nil {
			return
		}
		if open {
			err = errors.Join(err, tmp.Close())
		}
		err = errors.Join(err, dir.Remove(tmpName))
	}()
	if _, err = tmp.Write(data); err != nil {
		return fmt.Errorf("could not write the new configuration file: %w", err)
	}
	if err = keepOwner(tmp, info); err != nil {
		return err
	}
	if err = tmp.Chmod(info.Mode().Perm()); err != nil {
		return fmt.Errorf("could not give the new configuration file the old one's mode: %w", err)
	}
	if err = tmp.Sync(); err != nil {
		return fmt.Errorf("could not write the new configuration file to disk: %w", err)
	}
	open = false
	if err = tmp.Close(); err != nil {
		return fmt.Errorf("could not write the new configuration file: %w", err)
	}
	if err = dir.Rename(tmpName, name); err != nil {
		return fmt.Errorf("could not put the new configuration file in place: %w", err)
	}
	syncDir(dir)
	return nil
}

// syncDir flushes dir's entries to disk, so that a file renamed in it is
// still in place after a power cut. The file is replaced already, and not
// every system can do this, so a failure changes nothing for the caller.
func syncDir(dir *os.Root) {
	d, err := dir.Open(".")
	if err != nil {
		return
	}
	_ = d.Sync()
	_ = d.Close()
}

// tempName returns a new name for a file beside the configuration.
func tempName() string { return ".skywave-" + rand.Text() + ".tmp" }

// unchanged returns the information of the regular file called name in
// dir, whose whole path is path, or ErrChanged when it does not hold
// old. It follows no link: path was free of links a moment ago.
func unchanged(dir *os.Root, name, path string, old []byte) (os.FileInfo, error) {
	entry, err := dir.Lstat(name)
	if err != nil {
		return nil, fmt.Errorf("could not find the configuration file: %w", err)
	}
	if !entry.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file, so it cannot be replaced", path)
	}
	f, err := dir.Open(name)
	if err != nil {
		return nil, fmt.Errorf("could not open the configuration file: %w", err)
	}
	info, err := f.Stat()
	if err == nil && !os.SameFile(entry, info) {
		err = ErrChanged
	}
	var now []byte
	if err == nil {
		now, err = io.ReadAll(io.LimitReader(f, int64(len(old))+1))
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return nil, fmt.Errorf("could not read the configuration file again: %w", err)
	}
	if !bytes.Equal(now, old) {
		return nil, ErrChanged
	}
	return info, nil
}

// Writable returns why Replace could not make a new file beside the one
// at path, or nil when it could.
func Writable(path string) error {
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		return fmt.Errorf("could not find the configuration file: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".skywave-*.tmp")
	if err != nil {
		return fmt.Errorf("could not make a file in the configuration file's directory: %w", err)
	}
	if err := errors.Join(tmp.Close(), os.Remove(tmp.Name())); err != nil {
		return fmt.Errorf("could not remove a file made in the configuration file's directory: %w", err)
	}
	return nil
}
