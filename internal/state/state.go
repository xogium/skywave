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
	"encoding/base64"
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
	Keys    map[string]*Keys `json:"keys,omitempty"`
}

// hasSecondStep reports whether f holds a TOTP setup or a key.
func (f file) hasSecondStep() bool {
	if len(f.TOTP) > 0 {
		return true
	}
	for _, k := range f.Keys {
		if k != nil && len(k.Keys) > 0 {
			return true
		}
	}
	return false
}

// shallow returns a copy of f whose maps can be changed without
// changing f's; the entries are shared, and are replaced, never changed
// in place.
func (f file) shallow() file {
	c := file{Version: fileVersion, TOTP: make(map[string]*TOTP, len(f.TOTP)+1), Keys: make(map[string]*Keys, len(f.Keys)+1)}
	for k, v := range f.TOTP {
		c.TOTP[k] = v
	}
	for k, v := range f.Keys {
		c.Keys[k] = v
	}
	return c
}

// MaxKeys is how many security keys and passkeys one role may have.
const MaxKeys = 20

// MaxKeyName is the longest name of a key, in bytes.
const MaxKeyName = 64

// Keys are one role's WebAuthn security keys and passkeys.
type Keys struct {
	// UserID is the role's WebAuthn user handle, base64url without
	// padding: random bytes that name the role to authenticators and
	// come back with a passkey sign-in. The role keeps it when its last
	// key is removed: an authenticator holds one passkey for each user
	// handle, so a passkey added later replaces the removed one there,
	// rather than being offered beside it under the same name.
	UserID string `json:"user_id"`
	Keys   []Key  `json:"keys"`
}

// Key is one registered security key or passkey.
type Key struct {
	// ID is the credential ID and PublicKey the COSE public key, both
	// base64url without padding.
	ID        string `json:"id"`
	PublicKey string `json:"public_key"`
	// Name is the name its user gave it.
	Name string `json:"name"`
	// Passkey is set for a discoverable credential that verifies its
	// user, which signs in without a password.
	Passkey bool `json:"passkey"`
	// SignCount is the authenticator's signature counter as last seen.
	SignCount uint32 `json:"sign_count"`
	// UserVerified, BackupEligible and BackupState are the flags the
	// authenticator gave when it was registered or last used.
	UserVerified   bool `json:"user_verified"`
	BackupEligible bool `json:"backup_eligible"`
	BackupState    bool `json:"backup_state"`
	// Transports are the ways the browser said it can reach the key,
	// such as usb or internal.
	Transports []string `json:"transports,omitempty"`
	// AAGUID names the authenticator's model, in hex, when it gave one.
	AAGUID string `json:"aaguid,omitempty"`
	// AttestationFormat is the format the authenticator attested in.
	AttestationFormat string    `json:"attestation_format,omitempty"`
	Added             time.Time `json:"added"`
	LastUsed          time.Time `json:"last_used,omitzero"`
}

// clone returns a copy of k that shares no memory with it.
func (k *Keys) clone() *Keys {
	if k == nil {
		return nil
	}
	c := &Keys{UserID: k.UserID, Keys: make([]Key, len(k.Keys))}
	for i, key := range k.Keys {
		key.Transports = append([]string(nil), key.Transports...)
		c.Keys[i] = key
	}
	return c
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
	// missing, when set, is called with s.mu held when a file that held
	// a second step is found gone.
	missing func(path string)
}

// OnMissing sets f to be called when the state file, once read or
// written with a TOTP setup or a key in it, is found gone: every second
// step it held is then off, so the users it protected sign in with
// their password alone. f must not call the Store.
func (s *Store) OnMissing(f func(path string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.missing = f
}

// Open returns the store of dir and reads its state file if there is
// one. It returns an error when the file cannot be read or is not
// valid. It makes nothing: the first update makes dir, with mode 0700,
// so that a reload that is rejected, or a command run as another user,
// never leaves a directory behind.
func Open(dir string) (*Store, error) {
	if dir == "" {
		return nil, errors.New("no state directory was given")
	}
	s := &Store{dir: dir, path: filepath.Join(dir, FileName), data: file{Version: fileVersion}}
	if err := checkDir(dir); err != nil {
		return nil, err
	}
	if err := s.refresh(); err != nil {
		return nil, err
	}
	return s, nil
}

// checkDir returns an error when dir exists and other users than its
// owner may write to it: they could then replace the state file, whose
// own mode does not stop a rename over it, and turn off or set every
// second step.
func checkDir(dir string) error {
	info, err := os.Stat(dir)
	if errors.Is(err, fs.ErrNotExist) || runtime.GOOS == "windows" {
		return nil
	}
	if err != nil {
		return fmt.Errorf("the state directory %s could not be read: %w", dir, err)
	}
	if info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("the state directory %s can be written by other users than its owner (mode %04o); they could replace the state file, so make it mode 0700", dir, info.Mode().Perm())
	}
	return nil
}

// Check reads dir's state file, if there is one, and returns the error
// Open would return for it, without making dir or keeping the state.
func Check(dir string) error {
	if dir == "" {
		return errors.New("no state directory was given")
	}
	if err := checkDir(dir); err != nil {
		return err
	}
	s := &Store{dir: dir, path: filepath.Join(dir, FileName), data: file{Version: fileVersion}}
	return s.refresh()
}

// Dir returns the store's directory.
func (s *Store) Dir() string { return s.dir }

// Path returns the state file's name.
func (s *Store) Path() string { return s.path }

// Check reads the state file again if it changed, so that a file that is
// gone is reported to OnMissing's function now rather than at the next
// use. A file that cannot be read is left for that use to report.
func (s *Store) Check() {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.refresh() // Reported by the next call that needs the file.
}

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
func (s *Store) UpdateTOTP(role string, fn func(cur *TOTP) (next *TOTP, write bool, err error)) (err error) {
	return s.UpdateTOTPSeeingKeys(role, func(cur *TOTP, _ *Keys) (*TOTP, bool, error) { return fn(cur) })
}

// UpdateTOTPSeeingKeys is UpdateTOTP whose fn is also given a copy of
// role's keys, or nil, as they are when the TOTP setup is changed, so
// that it may refuse a change that would leave role without a second
// step.
func (s *Store) UpdateTOTPSeeingKeys(role string, fn func(cur *TOTP, keys *Keys) (next *TOTP, write bool, err error)) (err error) {
	if err := checkRole(role); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, unlock()) }()
	if err := s.refresh(); err != nil {
		return err
	}
	next, write, err := fn(s.data.TOTP[role].clone(), s.data.Keys[role].clone())
	if err != nil || !write {
		return err
	}
	if next != nil {
		if err := checkTOTP(role, next); err != nil {
			return err
		}
	}
	data := s.data.shallow()
	if next == nil {
		delete(data.TOTP, role)
	} else {
		data.TOTP[role] = next.clone()
	}
	return s.commit(data)
}

// Keys returns a copy of role's keys, or nil when role has none.
func (s *Store) Keys(role string) (*Keys, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.refresh(); err != nil {
		return nil, err
	}
	k := s.data.Keys[role]
	if k == nil || len(k.Keys) == 0 {
		return nil, nil
	}
	return k.clone(), nil
}

// KeyCount is how many keys a role has: passkeys, which sign in alone,
// and security keys, which only follow the password.
type KeyCount struct {
	Passkeys, SecurityKeys int
}

// KeyCounts returns how many keys each role that has any has.
func (s *Store) KeyCounts() (map[string]KeyCount, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.refresh(); err != nil {
		return nil, err
	}
	counts := make(map[string]KeyCount)
	for role, k := range s.data.Keys {
		if k == nil || len(k.Keys) == 0 {
			continue
		}
		var n KeyCount
		for _, key := range k.Keys {
			if key.Passkey {
				n.Passkeys++
			} else {
				n.SecurityKeys++
			}
		}
		counts[role] = n
	}
	return counts, nil
}

// KeysForAdding returns a copy of role's keys, to add one to, with no
// keys but a UserID when it has none. The first time, it stores the user
// handle newUserID makes, so that every registration gives
// authenticators the same one, even after one that was never finished.
func (s *Store) KeysForAdding(role string, newUserID func() (string, error)) (*Keys, error) {
	var out *Keys
	err := s.UpdateKeys(role, func(cur *Keys) (*Keys, bool, error) {
		if cur != nil {
			out = cur
			return nil, false, nil
		}
		id, err := newUserID()
		if err != nil {
			return nil, false, err
		}
		out = &Keys{UserID: id}
		return out, true, nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// KeysByUserID returns the role whose WebAuthn user handle is userID,
// base64url without padding, and a copy of its keys, or reports false.
func (s *Store) KeysByUserID(userID string) (string, *Keys, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.refresh(); err != nil {
		return "", nil, false, err
	}
	for role, k := range s.data.Keys {
		if k.UserID == userID {
			return role, k.clone(), true, nil
		}
	}
	return "", nil, false, nil
}

// UpdateKeys calls fn with a copy of role's keys, which may be a UserID
// without keys, or nil, and, when fn reports write, stores what fn
// returns in their place, nil removing the UserID as well, and writes the
// file, as UpdateTOTP does.
func (s *Store) UpdateKeys(role string, fn func(cur *Keys) (next *Keys, write bool, err error)) (err error) {
	return s.UpdateKeysSeeingTOTP(role, func(cur *Keys, _ *TOTP) (*Keys, bool, error) { return fn(cur) })
}

// UpdateKeysSeeingTOTP is UpdateKeys whose fn is also given a copy of
// role's TOTP setup, or nil, as it is when the keys are changed, so that
// it may refuse a change that would leave role without a second step.
func (s *Store) UpdateKeysSeeingTOTP(role string, fn func(cur *Keys, totp *TOTP) (next *Keys, write bool, err error)) (err error) {
	if err := checkRole(role); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, unlock()) }()
	if err := s.refresh(); err != nil {
		return err
	}
	next, write, err := fn(s.data.Keys[role].clone(), s.data.TOTP[role].clone())
	if err != nil || !write {
		return err
	}
	data := s.data.shallow()
	if next == nil {
		delete(data.Keys, role)
	} else {
		data.Keys[role] = next.clone()
	}
	if err := checkKeysAll(data.Keys); err != nil {
		return err
	}
	return s.commit(data)
}

// ResetTwoStep turns off role's TOTP and removes its keys, in one
// write, and reports which it had.
func (s *Store) ResetTwoStep(role string) (hadTOTP, hadKeys bool, err error) {
	if err := checkRole(role); err != nil {
		return false, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Without the directory there is nothing to reset, and making it
	// here, perhaps as root, could leave one the server cannot use.
	if _, err := os.Stat(s.dir); errors.Is(err, fs.ErrNotExist) {
		return false, false, nil
	}
	unlock, err := s.lock()
	if err != nil {
		return false, false, err
	}
	defer func() { err = errors.Join(err, unlock()) }()
	if err := s.refresh(); err != nil {
		return false, false, err
	}
	k := s.data.Keys[role]
	hadTOTP, hadKeys = s.data.TOTP[role] != nil, k != nil && len(k.Keys) > 0
	if !hadTOTP && !hadKeys {
		return false, false, nil
	}
	data := s.data.shallow()
	delete(data.TOTP, role)
	if k != nil {
		data.Keys[role] = &Keys{UserID: k.UserID}
	}
	return hadTOTP, hadKeys, s.commit(data)
}

// commit writes data and makes it the store's. s.mu must be held.
func (s *Store) commit(data file) error {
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
		if s.info != nil && s.data.hasSecondStep() && s.missing != nil {
			s.missing(s.path)
		}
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
	if err := checkKeysAll(data.Keys); err != nil {
		return file{}, err
	}
	return data, nil
}

// checkKeysAll reports whether every role's keys are valid, and that no
// user handle or credential ID appears twice.
func checkKeysAll(all map[string]*Keys) error {
	users := make(map[string]bool, len(all))
	ids := make(map[string]bool)
	for role, k := range all {
		if err := checkRole(role); err != nil {
			return err
		}
		if k == nil {
			return fmt.Errorf("the keys entry of %q is null", role)
		}
		if err := checkKeys(role, k); err != nil {
			return err
		}
		if users[k.UserID] {
			return fmt.Errorf("the keys of %q have the same user_id as another role's", role)
		}
		users[k.UserID] = true
		for _, key := range k.Keys {
			if ids[key.ID] {
				return fmt.Errorf("the key %q of %q is registered twice", key.ID, role)
			}
			ids[key.ID] = true
		}
	}
	return nil
}

// checkKeys reports whether k is a valid set of keys for role.
func checkKeys(role string, k *Keys) error {
	if b, err := base64.RawURLEncoding.DecodeString(k.UserID); err != nil || len(b) < 16 || len(b) > 64 {
		return fmt.Errorf("the keys of %q have a user_id that is not 16 to 64 bytes in base64url", role)
	}
	if len(k.Keys) > MaxKeys {
		return fmt.Errorf("%q has %d keys, more than %d", role, len(k.Keys), MaxKeys)
	}
	for i, key := range k.Keys {
		if b, err := base64.RawURLEncoding.DecodeString(key.ID); err != nil || len(b) == 0 || len(b) > 1023 {
			return fmt.Errorf("key %d of %q has an id that is not 1 to 1023 bytes in base64url", i+1, role)
		}
		if b, err := base64.RawURLEncoding.DecodeString(key.PublicKey); err != nil || len(b) == 0 || len(b) > 2048 {
			return fmt.Errorf("key %d of %q has a public_key that is not 1 to 2048 bytes in base64url", i+1, role)
		}
		if err := CheckKeyName(key.Name); err != nil {
			return fmt.Errorf("key %d of %q: %w", i+1, role, err)
		}
		if key.AAGUID != "" {
			if b, err := hex.DecodeString(key.AAGUID); err != nil || len(b) != 16 {
				return fmt.Errorf("key %d of %q has an aaguid that is not 16 bytes in hex", i+1, role)
			}
		}
		if len(key.Transports) > 8 || len(key.AttestationFormat) > 64 {
			return fmt.Errorf("key %d of %q has too many transports or too long an attestation_format", i+1, role)
		}
		for _, t := range key.Transports {
			if len(t) == 0 || len(t) > 32 || !utf8.ValidString(t) {
				return fmt.Errorf("key %d of %q has a transport that is not a short name", i+1, role)
			}
		}
	}
	return nil
}

// CheckKeyName reports whether name may name a key: 1 to MaxKeyName
// bytes of UTF-8 text without control characters.
func CheckKeyName(name string) error {
	if strings.TrimSpace(name) == "" || len(name) > MaxKeyName || !utf8.ValidString(name) || strings.ContainsFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return fmt.Errorf("a key's name must be 1 to %d bytes of text without line breaks", MaxKeyName)
	}
	return nil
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
	if len(raw) > maxFileBytes {
		return fmt.Errorf("the state file %s would grow to %d bytes, more than the %d that Skywave reads, so the change was not saved", s.path, len(raw), maxFileBytes)
	}
	if err := s.removeLeftovers(); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.dir, tempPattern)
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
	// The file's own description, taken before the rename: a stat of
	// the path after it could describe a file another process put there
	// meanwhile, which would then never be read.
	info, err := tmp.Stat()
	if err != nil {
		return errors.Join(fmt.Errorf("the state file %s could not be described: %w", tmp.Name(), err), tmp.Close())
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
	s.info = info
	return nil
}

// tempPattern names the temporary files of write, for os.CreateTemp and
// filepath.Match.
const tempPattern = ".state-*.json"

// removeLeftovers removes the temporary files that a write cut short by a
// crash left, since they hold the same secrets as the state file. s.mu
// and the directory's lock must be held, so that no write is under way.
func (s *Store) removeLeftovers() error {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return fmt.Errorf("the state directory %s could not be read: %w", s.dir, err)
	}
	for _, e := range entries {
		if ok, _ := filepath.Match(tempPattern, e.Name()); !ok || !e.Type().IsRegular() {
			continue
		}
		if err := os.Remove(filepath.Join(s.dir, e.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("a state file that a crash left could not be removed: %w", err)
		}
	}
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
