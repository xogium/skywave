// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"runtime"
	"runtime/debug"

	"github.com/xogium/skywave/internal/sandbox"
)

// runVersion implements "skywave version": print the version the Go
// toolchain recorded in the binary, with its commit and Go version.
func runVersion(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("version", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "Usage: skywave version\n\nPrints the version of this binary, the commit it was built from and the Go version that built it.")
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "skywave version takes no arguments, but was given %q.\n", fs.Args())
		return exitUsage
	}
	if err := restrictCommand("version", sandbox.Command(sandboxEnv(), nil, nil), true); err != nil {
		_, _ = fmt.Fprintln(stderr, err.Error()+".")
		return exitFailure
	}
	info, _ := debug.ReadBuildInfo()
	if _, err := fmt.Fprintln(stdout, versionLine(info)); err != nil {
		return exitFailure
	}
	return exitOK
}

// versionLine describes the build that info records. The Go toolchain sets
// the main module's version from the git tag of the commit it builds, or a
// pseudo-version for an untagged commit, and "(devel)" when it has no
// version control information. info may be nil.
func versionLine(info *debug.BuildInfo) string {
	version := "(devel)"
	goVersion := runtime.Version()
	var revision string
	var modified bool
	if info != nil {
		if info.Main.Version != "" {
			version = info.Main.Version
		}
		if info.GoVersion != "" {
			goVersion = info.GoVersion
		}
		for _, s := range info.Settings {
			switch s.Key {
			case "vcs.revision":
				revision = s.Value
			case "vcs.modified":
				modified = s.Value == "true"
			}
		}
	}
	commit := "unknown commit"
	if revision != "" {
		if len(revision) > 12 {
			revision = revision[:12]
		}
		commit = "commit " + revision
		if modified {
			commit += " with uncommitted changes"
		}
	}
	return fmt.Sprintf("skywave %s, %s, built with %s for %s/%s", version, commit, goVersion, runtime.GOOS, runtime.GOARCH)
}
