// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package auth

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"strings"
)

// Limits of a users file.
const (
	// MaxUsersFile is the largest users file read, in bytes.
	MaxUsersFile = 16 << 20
	// maxUserName is the longest user name, as for source users.
	maxUserName = 128
)

// Users maps listener user names to the hashes of their passwords.
type Users map[string]*Hash

// ParseUsers reads a users file: one account per line, written as the
// user name, a colon and the argon2id hash that skywave hash-password
// prints. Blank lines and lines starting with # are skipped. A problem
// is reported with its line number.
func ParseUsers(data []byte) (Users, error) {
	users := make(Users)
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(nil, len(data)+1)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSuffix(sc.Text(), "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		name, hash, ok := strings.Cut(line, ":")
		switch {
		case !ok:
			return nil, fmt.Errorf("line %d has no colon between a user name and a hash", n)
		case name == "":
			return nil, fmt.Errorf("line %d has an empty user name", n)
		case len(name) > maxUserName:
			return nil, fmt.Errorf("line %d has a user name longer than %d bytes", n, maxUserName)
		case users[name] != nil:
			return nil, fmt.Errorf("line %d names the user %q again", n, name)
		}
		h, err := ParseHash(strings.TrimSpace(hash))
		if err != nil {
			return nil, fmt.Errorf("line %d has an invalid hash for the user %q: %w", n, name, err)
		}
		users[name] = h
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("the file could not be split into lines: %w", err)
	}
	return users, nil
}

// LoadUsers reads and parses the users file at path.
func LoadUsers(path string) (Users, error) {
	f, err := os.Open(path) //nolint:gosec // The path comes from the administrator's configuration.
	if err != nil {
		return nil, fmt.Errorf("the users file %s could not be opened: %w", path, err)
	}
	defer func() { _ = f.Close() }() // Read only; a close error changes nothing.
	data, err := io.ReadAll(io.LimitReader(f, MaxUsersFile+1))
	if err != nil {
		return nil, fmt.Errorf("the users file %s could not be read: %w", path, err)
	}
	if len(data) > MaxUsersFile {
		return nil, fmt.Errorf("the users file %s is larger than %d bytes", path, MaxUsersFile)
	}
	users, err := ParseUsers(data)
	if err != nil {
		return nil, fmt.Errorf("the users file %s is invalid: %w", path, err)
	}
	return users, nil
}
