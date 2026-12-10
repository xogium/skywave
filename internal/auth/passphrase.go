// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package auth

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"unicode/utf8"
)

// The lengths SRT allows for a passphrase, in bytes.
const (
	MinPassphrase = 10
	MaxPassphrase = 79
)

// LoadPassphrase reads the SRT passphrase in the file at path: the file
// holds it alone, on one line, and a line break at its end is ignored.
// The passphrase must be MinPassphrase to MaxPassphrase bytes of
// printable text, since SRT encoders take it as a URL parameter or a
// form field.
func LoadPassphrase(path string) (string, error) {
	f, err := os.Open(path) //nolint:gosec // The path comes from the administrator's configuration.
	if err != nil {
		return "", fmt.Errorf("the passphrase file %s could not be opened: %w", path, err)
	}
	defer func() { _ = f.Close() }() // Read only; a close error changes nothing.
	data, err := io.ReadAll(io.LimitReader(f, MaxPassphrase+3))
	if err != nil {
		return "", fmt.Errorf("the passphrase file %s could not be read: %w", path, err)
	}
	data = bytes.TrimSuffix(data, []byte("\n"))
	data = bytes.TrimSuffix(data, []byte("\r"))
	switch {
	case len(data) < MinPassphrase || len(data) > MaxPassphrase:
		return "", fmt.Errorf("the passphrase file %s must hold a passphrase of %d to %d bytes on one line", path, MinPassphrase, MaxPassphrase)
	case !utf8.Valid(data) || bytes.ContainsFunc(data, func(r rune) bool { return r < 0x20 || r == 0x7f }):
		return "", fmt.Errorf("the passphrase file %s holds a control character, a second line or text that is not UTF-8", path)
	}
	return string(data), nil
}
