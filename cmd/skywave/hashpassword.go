// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/xogium/skywave/internal/auth"
)

// maxPasswordLen bounds the password read by hash-password, in bytes.
const maxPasswordLen = 1024

// runHashPassword implements "skywave hash-password": read a password
// from standard input and print its argon2id hash.
func runHashPassword(args []string, stdout, stderr io.Writer) int {
	return hashPassword(args, os.Stdin, isTerminal(os.Stdin), stdout, stderr)
}

// hashPassword reads one line from stdin as the password. When
// interactive is true, it first tells the user on stderr that the input
// will be visible.
func hashPassword(args []string, stdin io.Reader, interactive bool, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("hash-password", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "Usage: skywave hash-password\n\nReads a password from the first line of standard input and prints its argon2id hash.")
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "skywave hash-password takes no arguments; give the password on standard input, not on the command line.\n")
		return exitUsage
	}
	if interactive {
		_, _ = fmt.Fprintln(stderr, "Type the password and press Return. It will be visible as you type; see docs/security.md to avoid that.")
	}

	password, err := readPassword(stdin)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "skywave hash-password: %v.\n", err)
		return exitFailure
	}
	hash, err := auth.HashPassword(password, auth.DefaultParams(), rand.Reader)
	clear(password)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "skywave hash-password: %v.\n", err)
		return exitFailure
	}
	if _, err := fmt.Fprintln(stdout, hash); err != nil {
		return exitFailure
	}
	return exitOK
}

// readPassword returns the first line of r without its line ending.
func readPassword(r io.Reader) ([]byte, error) {
	line, err := bufio.NewReaderSize(io.LimitReader(r, maxPasswordLen+2), maxPasswordLen+2).ReadSlice('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		if errors.Is(err, bufio.ErrBufferFull) {
			return nil, fmt.Errorf("the password is longer than %d bytes", maxPasswordLen)
		}
		return nil, fmt.Errorf("could not read the password from standard input: %w", err)
	}
	if errors.Is(err, io.EOF) && len(line) == maxPasswordLen+2 {
		return nil, fmt.Errorf("the password is longer than %d bytes", maxPasswordLen)
	}
	line = bytes.TrimSuffix(line, []byte("\n"))
	line = bytes.TrimSuffix(line, []byte("\r"))
	if len(line) == 0 {
		return nil, errors.New("standard input held no password; give it on the first line")
	}
	if len(line) > maxPasswordLen {
		return nil, fmt.Errorf("the password is longer than %d bytes", maxPasswordLen)
	}
	return bytes.Clone(line), nil
}

// isTerminal reports whether f is a character device such as a terminal.
func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
