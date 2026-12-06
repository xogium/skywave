// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/xogium/skywave/internal/config"
)

// defaultConfigPath is the configuration file used when -config is not given.
const defaultConfigPath = "skywave.toml"

// runCheck implements "skywave check": validate a configuration file and
// report every problem in it.
func runCheck(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("config", defaultConfigPath, "path to the configuration `file`")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "Usage: skywave check [-config file]\n\nValidates a configuration file and reports every problem in it.\n\nFlags:")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "skywave check takes no arguments besides flags, but was given %q.\n", fs.Args())
		return exitUsage
	}
	if _, err := config.Load(*path); err != nil {
		_, _ = fmt.Fprintf(stderr, "skywave check: %s: %v\n", *path, err)
		return exitFailure
	}
	if _, err := fmt.Fprintf(stdout, "The configuration in %s is valid.\n", *path); err != nil {
		return exitFailure
	}
	return exitOK
}
