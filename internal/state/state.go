// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package state keeps what Skywave must remember across restarts, such
// as the web admin's TOTP secrets, in one JSON file, state.json, in the
// directory server.state_dir names. The file is written atomically with
// mode 0600 and read again whenever another process, such as skywave
// reset-two-step, replaces it.
package state

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/xogium/skywave/internal/auth"
)

// FileName is the name of the state file in the state directory.
const FileName = "state.json"

// fileVersion is the format version this package writes and reads.
const fileVersion = 1

// maxFileBytes is the largest state file read.
const maxFileBytes = 4 << 20

// maxRoleLen is the longest role: the administrator or a mount path.
const maxRoleLen = 1024

// AdminRole is the role of the administrator. A source user's role is
// its mount's path, which always starts with a slash.
const AdminRole = "admin"

// TOTP is one role's TOTP setup.
type TOTP struct {
	// Secret is the shared secret in base32, as authenticator apps
	// take it.
	Secret string `json:"secret"`
	// LastStep is the 30-second step of the last code accepted, so that
	// no code is accepted twice.
	LastStep int64 `json:"last_step"`
	// Recovery holds the SHA-256 hashes, in hex, of the recovery codes
	// not used yet.
	Recovery []string `json:"recovery"`
	// Since is when TOTP was turned on.
	Since time.Time `json:"since"`
}

// clone returns a copy of t that shares no memory with it.
func (t *TOTP) clone() *TOTP {
	if t == nil {
		return nil
	}
	c := *t
	c.Recovery = append([]string(nil), t.Recovery...)
	return &c
}

// file is the state file's content.
type file struct {
	Version int              `json:"version"`
	TOTP    map[string]*TOTP `json:"totp,omitempty"`
}

// Store is the state file of one directory. Its methods may be called
// from any goroutine.
type Store struct {
	dir  string
	path string

	mu   sync.Mutex
	data file
	// info describes the file as last read or written, or is nil when
	// there was none, so that a file another process wrote is noticed.
	info fs.FileInfo
}

// Open returns the store of dir, creating dir with mode 0700 if it does
// not exist, and reads its state file if there is one. It returns an
// error when the directory cannot be made or the file cannot be read or
// is not valid.
func Open(dir string) (*Store, error) {
	if dir == "" {
		return nil, errors.New("no state directory was given")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("the state directory %s could not be made: %w", dir, err)
	}
	s := &Store{dir: dir, path: filepath.Join(dir, FileName), data: file{Version: fileVersion}}
	if err := s.refresh(); err != nil {
		return nil, err
	}
	return s, nil
}

// Dir returns the store's directory.
func (s *Store) Dir() string { return s.dir }

// Path returns the state file's name.
func (s *Store) Path() string { return s.path }

// TOTP returns a copy of role's TOTP setup, or nil when role has none.
func (s *Store) TOTP(role string) (*TOTP, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.refresh(); err != nil {
		return nil, err
	}
	return s.data.TOTP[role].clone(), nil
}

// UpdateTOTP calls fn with a copy of role's TOTP setup, or nil, and,
// when fn reports write, stores what fn returns in its place, nil
// removing it, and writes the file. No other update runs between the
// read and the write, so fn may check and then change.
func (s *Store) UpdateTOTP(role string, fn func(cur *TOTP) (next *TOTP, write bool, err error)) error {
	if err := checkRole(role); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.refresh(); err != nil {
		return err
	}
	next, write, err := fn(s.data.TOTP[role].clone())
	if err != nil || !write {
		return err
	}
	if next != nil {
		if err := checkTOTP(role, next); err != nil {
			return err
		}
	}
	data := file{Version: fileVersion, TOTP: make(map[string]*TOTP, len(s.data.TOTP)+1)}
	for k, v := range s.data.TOTP {
		data.TOTP[k] = v
	}
	if next == nil {
		delete(data.TOTP, role)
	} else {
		data.TOTP[role] = next.clone()
	}
	if err := s.write(data); err != nil {
		return err
	}
	s.data = data
	return nil
}

// refresh reads the file again when it is not the one last read or
// written. s.mu must be held, except in Open.
func (s *Store) refresh() error {
	info, err := os.Stat(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		s.data, s.info = file{Version: fileVersion}, nil
		return nil
	}
	if err != nil {
		return fmt.Errorf("the state file %s could not be read: %w", s.path, err)
	}
	if s.info != nil && os.SameFile(s.info, info) && s.info.ModTime().Equal(info.ModTime()) && s.info.Size() == info.Size() {
		return nil
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("the state file %s can be read or written by other users than its owner (mode %04o); it holds secrets, so make it mode 0600", s.path, info.Mode().Perm())
	}
	f, err := os.Open(s.path)
	if err != nil {
		return fmt.Errorf("the state file %s could not be read: %w", s.path, err)
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
	if cerr := f.Close(); err == nil && cerr != nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("the state file %s could not be read: %w", s.path, err)
	}
	if len(raw) > maxFileBytes {
		return fmt.Errorf("the state file %s is larger than %d bytes", s.path, maxFileBytes)
	}
	data, err := parse(raw)
	if err != nil {
		return fmt.Errorf("the state file %s is not valid: %w", s.path, err)
	}
	s.data, s.info = data, info
	return nil
}

// parse reads and checks the content of a state file.
func parse(raw []byte) (file, error) {
	var data file
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&data); err != nil {
		return file{}, err
	}
	if dec.More() {
		return file{}, errors.New("it holds more than one JSON value")
	}
	if data.Version != fileVersion {
		return file{}, fmt.Errorf("its version is %d, but this Skywave reads version %d", data.Version, fileVersion)
	}
	for role, t := range data.TOTP {
		if err := checkRole(role); err != nil {
			return file{}, err
		}
		if t == nil {
			return file{}, fmt.Errorf("the TOTP entry of %q is null", role)
		}
		if err := checkTOTP(role, t); err != nil {
			return file{}, err
		}
	}
	return data, nil
}

// checkRole reports whether role names the administrator or a mount.
func checkRole(role string) error {
	if role == AdminRole {
		return nil
	}
	if !strings.HasPrefix(role, "/") || len(role) > maxRoleLen || !utf8.ValidString(role) || strings.ContainsFunc(role, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return fmt.Errorf("%q is neither %q nor a mount path", role, AdminRole)
	}
	return nil
}

// checkTOTP reports whether t is a valid setup for role.
func checkTOTP(role string, t *TOTP) error {
	if _, err := auth.DecodeTOTPSecret(t.Secret); err != nil {
		return fmt.Errorf("the TOTP entry of %q: %w", role, err)
	}
	if t.LastStep < 0 {
		return fmt.Errorf("the TOTP entry of %q has a negative last_step", role)
	}
	if len(t.Recovery) > auth.RecoveryCodes {
		return fmt.Errorf("the TOTP entry of %q has %d recovery codes, more than %d", role, len(t.Recovery), auth.RecoveryCodes)
	}
	for _, h := range t.Recovery {
		if b, err := hex.DecodeString(h); err != nil || len(b) != 32 || strings.ToLower(h) != h {
			return fmt.Errorf("the TOTP entry of %q has a recovery code hash that is not 64 lowercase hex digits", role)
		}
	}
	return nil
}

// write replaces the file with data: it writes a temporary file in the
// same directory with mode 0600, flushes it to disk and renames it over
// the old one, so that a crash leaves either the old file or the new.
// s.mu must be held.
func (s *Store) write(data file) (err error) {
	raw, err := json.MarshalIndent(data, "", "\t")
	if err != nil {
		return fmt.Errorf("the state could not be encoded: %w", err)
	}
	raw = append(raw, '\n')
	tmp, err := os.CreateTemp(s.dir, ".state-*.json")
	if err != nil {
		return fmt.Errorf("the state file could not be written in %s: %w", s.dir, err)
	}
	defer func() {
		if err != nil {
			if rerr := os.Remove(tmp.Name()); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
				err = errors.Join(err, rerr)
			}
		}
	}()
	if _, err := tmp.Write(raw); err != nil {
		return errors.Join(fmt.Errorf("the state file %s could not be written: %w", tmp.Name(), err), tmp.Close())
	}
	if err := tmp.Chmod(0o600); err != nil && runtime.GOOS != "windows" {
		return errors.Join(fmt.Errorf("the state file %s could not be made private: %w", tmp.Name(), err), tmp.Close())
	}
	if err := tmp.Sync(); err != nil {
		return errors.Join(fmt.Errorf("the state file %s could not be flushed to disk: %w", tmp.Name(), err), tmp.Close())
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("the state file %s could not be written: %w", tmp.Name(), err)
	}
	if err := os.Rename(tmp.Name(), s.path); err != nil {
		return fmt.Errorf("the state file %s could not be replaced: %w", s.path, err)
	}
	if err := syncDir(s.dir); err != nil {
		return err
	}
	info, err := os.Stat(s.path)
	if err != nil {
		return fmt.Errorf("the state file %s could not be read after writing it: %w", s.path, err)
	}
	s.info = info
	return nil
}

// syncDir flushes dir's entries to disk, so that a rename in it
// survives a crash. Windows cannot open a directory for this and does
// not need it.
func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(dir) //nolint:gosec // dir is the configured state directory.
	if err != nil {
		return fmt.Errorf("the state directory %s could not be opened to flush it: %w", dir, err)
	}
	if err := d.Sync(); err != nil {
		return errors.Join(fmt.Errorf("the state directory %s could not be flushed to disk: %w", dir, err), d.Close())
	}
	if err := d.Close(); err != nil {
		return fmt.Errorf("the state directory %s could not be closed: %w", dir, err)
	}
	return nil
}
