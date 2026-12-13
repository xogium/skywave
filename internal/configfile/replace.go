// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package configfile

import (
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

// Replace puts data in the file at path, which must exist, in one step:
// a reader finds the old contents or the new, never a part, also after a
// crash. The file keeps its mode and group, and its owner when this
// process may set it. A symbolic link stays, and the file it leads to is
// replaced.
func Replace(path string, data []byte) (err error) {
	if len(data) > config.MaxFileSize {
		return fmt.Errorf("the configuration would be larger than the %d byte limit", config.MaxFileSize)
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return fmt.Errorf("could not find the configuration file: %w", err)
	}
	old, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("could not find the configuration file: %w", err)
	}
	if !old.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file, so it cannot be replaced", path)
	}
	dir := filepath.Dir(path)
	// CreateTemp makes the file with mode 0600, so that its hashes are
	// never open to more than the old file's were.
	tmp, err := os.CreateTemp(dir, ".skywave-*.tmp")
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
		err = errors.Join(err, os.Remove(tmp.Name()))
	}()
	if _, err = tmp.Write(data); err != nil {
		return fmt.Errorf("could not write the new configuration file: %w", err)
	}
	if err = keepOwner(tmp, old); err != nil {
		return err
	}
	if err = tmp.Chmod(old.Mode().Perm()); err != nil {
		return fmt.Errorf("could not give the new configuration file the old one's mode: %w", err)
	}
	if err = tmp.Sync(); err != nil {
		return fmt.Errorf("could not write the new configuration file to disk: %w", err)
	}
	open = false
	if err = tmp.Close(); err != nil {
		return fmt.Errorf("could not write the new configuration file: %w", err)
	}
	if err = os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("could not put the new configuration file in place: %w", err)
	}
	return nil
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
