// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/sandbox"
	"github.com/xogium/skywave/internal/server"
	"github.com/xogium/skywave/internal/setup"
)

const (
	// serviceConfigDir is where the systemd unit's configuration is, and
	// serviceStateDir the directory the unit lets Skywave keep state in.
	serviceConfigDir = "/etc/skywave"
	serviceStateDir  = "/var/lib/skywave"
)

// runConfig implements "skywave config": ask for the settings of a first
// configuration and write it.
func runConfig(args []string, stdout, stderr io.Writer) int {
	return configure(args, os.Stdin, stdout, stderr, auth.DefaultParams())
}

// configure reads the answers from stdin and hashes passwords with
// params.
func configure(args []string, stdin io.Reader, stdout, stderr io.Writer, params auth.Params) int {
	flags := flag.NewFlagSet("config", flag.ContinueOnError)
	flags.SetOutput(stderr)
	path := flags.String("config", defaultConfigPath, "path to the configuration `file` to make, which must not exist")
	flags.Usage = func() {
		_, _ = fmt.Fprintln(flags.Output(), "Usage: skywave config [-config file]\n\nAsks a few questions and writes a first configuration file from the answers.\nIt never changes a file that exists. See docs/configuration.md.\n\nFlags:")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	if flags.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "skywave config takes no arguments besides flags, but was given %q.\n", flags.Args())
		return exitUsage
	}
	if err := checkNewFile(*path); err != nil {
		_, _ = fmt.Fprintf(stderr, "skywave config: %v.\n", err)
		return exitFailure
	}
	if err := checkDirOwner(filepath.Dir(*path)); err != nil {
		_, _ = fmt.Fprintf(stderr, "skywave config wrote nothing: %v.\n", err)
		return exitFailure
	}
	// The answers may name any file to check, so the command may read
	// everything, but write only where it makes the file.
	rules := sandbox.Command(sandboxEnv(), nil, []string{filepath.Dir(*path)})
	rules.ReadAll = true
	if err := restrictCommand("config", rules, true); err != nil {
		_, _ = fmt.Fprintln(stderr, err.Error()+".")
		return exitFailure
	}

	opts := setup.Options{
		Path:  *path,
		Check: func(document []byte) []string { return documentProblems(*path, document) },
		Hash: func(password string) (string, error) {
			return auth.HashPassword([]byte(password), params, rand.Reader)
		},
	}
	inService := false
	if abs, err := filepath.Abs(*path); err == nil && filepath.Dir(abs) == serviceConfigDir {
		inService = true
		opts.StateDir = serviceStateDir
	}
	res, err := setup.Run(stdin, stdout, opts)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "skywave config wrote nothing: %v.\n", err)
		return exitFailure
	}
	var shareErr error
	if err := writeExclusiveThen(*path, res.TOML, func(f *os.File) { shareErr = shareWithDirectoryGroup(f) }); err != nil {
		_, _ = fmt.Fprintf(stderr, "skywave config: %v.\n", err)
		return exitFailure
	}

	// The file is written, so the passwords must be shown whatever
	// happens next.
	var b strings.Builder
	fmt.Fprintf(&b, "\nThe configuration is in %s.\n", *path)
	for _, p := range res.Passwords {
		fmt.Fprintf(&b, "%s is: %s\n", p.For, p.Value)
	}
	if len(res.Passwords) > 0 {
		b.WriteString("Keep a copy now: the file holds only a hash, so it cannot be shown again.\n")
	}
	if inService {
		b.WriteString("Start the systemd service with: sudo systemctl enable --now skywave\n")
	} else {
		fmt.Fprintf(&b, "Start Skywave with: skywave serve -config %s\n", *path)
	}
	if res.AdminURL != "" {
		fmt.Fprintf(&b, "Once it runs, the web admin is at %s\n", res.AdminURL)
	}
	status := exitOK
	if _, err := io.WriteString(stdout, b.String()); err != nil {
		_, _ = fmt.Fprintf(stderr, "skywave config wrote %s, but could not write to standard output: %v.\n", *path, err)
		status = exitFailure
	}
	if shareErr != nil {
		_, _ = fmt.Fprintf(stderr, "skywave config wrote %s, but could not let the group of its directory read it: %v. If Skywave runs as another user, give the file that user's group and mode 0640.\n", *path, shareErr)
		status = exitFailure
	}
	return status
}

// checkNewFile returns why no file can be made at path: one exists, or
// its directory does not.
func checkNewFile(path string) error {
	if _, err := os.Lstat(path); err == nil {
		return fmt.Errorf("%s already exists, and this command only makes new configurations; choose another -config, or edit the file", path)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("could not check whether %s exists: %w", path, err)
	}
	dir := filepath.Dir(path)
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("could not find the directory for %s: %w", path, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory, so %s cannot be made in it", dir, path)
	}
	return nil
}

// documentProblems returns what skywave check would report about
// document if it were the file at path.
func documentProblems(path string, document []byte) []string {
	cfg, err := config.ParseFile(path, document)
	var invalid *config.Error
	if errors.As(err, &invalid) {
		problems := make([]string, len(invalid.Problems))
		for i, p := range invalid.Problems {
			problems[i] = p.Message
		}
		return problems
	}
	if err != nil {
		return []string{fmt.Sprintf("The configuration cannot be used: %v.", err)}
	}
	var problems []string
	for _, err := range server.CheckFiles(cfg) {
		problems = append(problems, fmt.Sprintf("That cannot be used: %v.", err))
	}
	return problems
}
