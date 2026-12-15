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
	"github.com/xogium/skywave/internal/sandbox"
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
	defaults := auth.DefaultParams()
	fs := flag.NewFlagSet("hash-password", flag.ContinueOnError)
	fs.SetOutput(stderr)
	memory := fs.Uint("memory", uint(defaults.Memory/1024), "memory cost in MiB, used by every check of the password")
	passes := fs.Uint("time", uint(defaults.Time), "number of passes over the memory")
	threads := fs.Uint("threads", uint(defaults.Threads), "number of lanes")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "Usage: skywave hash-password [-memory MiB] [-time passes] [-threads lanes]\n\nReads a password from the first line of standard input and prints its argon2id hash.\nSee docs/security.md before raising the costs.\n\nFlags:")
		fs.PrintDefaults()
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
	if err := restrictCommand("hash-password", sandbox.Command(sandboxEnv(), nil, nil)); err != nil {
		_, _ = fmt.Fprintln(stderr, err.Error()+".")
		return exitFailure
	}
	params, err := hashParams(*memory, *passes, *threads)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "skywave hash-password: %v.\n", err)
		return exitUsage
	}
	if interactive {
		_, _ = fmt.Fprintln(stderr, "Type the password and press Return. It will be visible as you type; see docs/security.md to avoid that.")
	}

	password, err := readNewPassword(stdin, interactive, stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "skywave hash-password: %v.\n", err)
		return exitFailure
	}
	hash, err := auth.HashPassword(password, params, rand.Reader)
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

// hashParams returns the default hash parameters with the costs given
// on the command line, or an error naming the flag that is out of the
// bounds auth accepts.
func hashParams(memoryMiB, passes, threads uint) (auth.Params, error) {
	const maxThreads = 255 // Lanes are stored in a byte.
	maxMiB := uint(auth.MaxMemory / 1024)
	switch {
	case threads < 1 || threads > maxThreads:
		return auth.Params{}, fmt.Errorf("-threads must be between 1 and %d, but it is %d", maxThreads, threads)
	case passes < 1 || passes > auth.MaxTime:
		return auth.Params{}, fmt.Errorf("-time must be between 1 and %d, but it is %d", auth.MaxTime, passes)
	case memoryMiB < 1 || memoryMiB > maxMiB:
		return auth.Params{}, fmt.Errorf("-memory must be between 1 and %d MiB, but it is %d", maxMiB, memoryMiB)
	case memoryMiB*1024 < auth.MinMemoryPerThread*threads:
		return auth.Params{}, fmt.Errorf("-memory must be at least %d KiB per lane, so with -threads %d it must be at least %d MiB, but it is %d",
			auth.MinMemoryPerThread, threads, (auth.MinMemoryPerThread*threads+1023)/1024, memoryMiB)
	}
	p := auth.DefaultParams()
	p.Memory = uint32(memoryMiB * 1024)
	p.Time = uint32(passes)
	p.Threads = uint8(threads)
	return p, nil
}

// readPassword returns the first line of r without its line ending.
func readPassword(r io.Reader) ([]byte, error) {
	return readLine(bufio.NewReaderSize(r, maxPasswordLen+2))
}

// readNewPassword reads a new password from stdin. When interactive is
// true, someone is typing it, so it asks on stderr for it a second time
// and returns an error when the two differ, so that a typing mistake
// does not become a password nobody knows.
func readNewPassword(stdin io.Reader, interactive bool, stderr io.Writer) ([]byte, error) {
	if !interactive {
		return readPassword(stdin)
	}
	br := bufio.NewReaderSize(stdin, maxPasswordLen+2)
	first, err := readLine(br)
	if err != nil {
		return nil, err
	}
	_, _ = fmt.Fprintln(stderr, "Type it again and press Return.")
	second, err := readLine(br)
	if err != nil {
		clear(first)
		return nil, err
	}
	same := bytes.Equal(first, second)
	clear(second)
	if !same {
		clear(first)
		return nil, errors.New("the two passwords typed differ, so nothing was done; run the command again")
	}
	return first, nil
}

// readLine returns the next line of br, whose buffer holds
// maxPasswordLen+2 bytes, without its line ending.
func readLine(br *bufio.Reader) ([]byte, error) {
	line, err := br.ReadSlice('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		if errors.Is(err, bufio.ErrBufferFull) {
			return nil, fmt.Errorf("the password is longer than %d bytes", maxPasswordLen)
		}
		return nil, fmt.Errorf("could not read the password from standard input: %w", err)
	}
	if errors.Is(err, io.EOF) && len(line) >= maxPasswordLen+2 {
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
