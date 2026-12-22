// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/sandbox"
)

// runGenerateKey implements "skywave generate-key": write a new random
// key that signs listener URLs to a file that does not exist yet. The
// key itself is never printed.
func runGenerateKey(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("generate-key", flag.ContinueOnError)
	fs.SetOutput(stderr)
	keyFile := fs.String("key-file", "", "the file to create, which must not exist (required)")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "Usage: skywave generate-key -key-file file\n\nWrites a new random key to file, readable only by the user who runs the command.\nName the file in a mount's listener_url_key_file, and give it to skywave sign-url\nto make links that let listeners in. See docs/mounts-and-fallback.md.\n\nFlags:")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintln(stderr, "skywave generate-key takes no arguments; name the file to create with -key-file.")
		return exitUsage
	}
	if *keyFile == "" {
		_, _ = fmt.Fprintln(stderr, "skywave generate-key needs -key-file, the file to create.")
		return exitUsage
	}
	if err := restrictCommand("generate-key", sandbox.Command(sandboxEnv(), nil, []string{filepath.Dir(*keyFile)})); err != nil {
		_, _ = fmt.Fprintln(stderr, err.Error()+".")
		return exitFailure
	}
	if err := writeExclusive(*keyFile, []byte(auth.NewURLKey()+"\n")); err != nil {
		_, _ = fmt.Fprintf(stderr, "skywave generate-key: %v.\n", err)
		return exitFailure
	}
	if _, err := fmt.Fprintf(stdout, "Wrote a new key to %s.\n", *keyFile); err != nil {
		return exitFailure
	}
	return exitOK
}
