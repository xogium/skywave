// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/sandbox"
	"github.com/xogium/skywave/internal/server"
)

// defaultConfigPath is the configuration file used when -config is not given.
const defaultConfigPath = "skywave.toml"

// shortPassphrase is the length in characters under which skywave check says
// that an SRT passphrase is short: whoever records an SRT connection can
// try passphrases against the recording, at any rate their computers
// allow.
const shortPassphrase = 20

// runCheck implements "skywave check": validate a configuration file and
// report every problem in it.
func runCheck(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("config", defaultConfigPath, "path to the configuration `file`")
	noFiles := fs.Bool("no-files", false, "check only the configuration file, without reading the files it names")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "Usage: skywave check [-config file] [-no-files]\n\nValidates a configuration file and reports every problem in it, then reads\nthe files it names, such as certificates and users files, as starting or\nreloading Skywave would.\n\nFlags:")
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
	cfg, err := config.Load(*path)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "skywave check: %s: %v\n", *path, err)
		return exitFailure
	}
	if err := restrictCommand("check", sandbox.Check(cfg, *path, sandboxEnv(), !*noFiles)); err != nil {
		_, _ = fmt.Fprintln(stderr, err.Error()+".")
		return exitFailure
	}
	for _, note := range []string{srtNote(cfg), userNote(cfg), shoutcastNote(cfg)} {
		if note != "" {
			_, _ = fmt.Fprintf(stderr, "skywave check: note: %s\n", note)
		}
	}
	if *noFiles {
		if _, err := fmt.Fprintf(stdout, "The configuration in %s is valid; the files it names were not read.\n", *path); err != nil {
			return exitFailure
		}
		return exitOK
	}
	if errs := server.CheckFiles(cfg); len(errs) > 0 {
		for _, err := range errs {
			_, _ = fmt.Fprintf(stderr, "skywave check: %s: %v\n", *path, err)
		}
		return exitFailure
	}
	if note := passphraseNote(cfg); note != "" {
		_, _ = fmt.Fprintf(stderr, "skywave check: note: %s\n", note)
	}
	if real, err := filepath.EvalSymlinks(*path); err == nil {
		if owner, name, ok := configOwner(filepath.Dir(real)); ok {
			if note := ownerNote(filepath.Dir(real), owner, effectiveUID(), name); note != "" {
				_, _ = fmt.Fprintf(stderr, "skywave check: note: %s\n", note)
			}
			for _, w := range fileWarnings(cfg, *path, owner, lstatEntry) {
				_, _ = fmt.Fprintf(stderr, "skywave check: warning: %s\n", w)
			}
		}
	}
	if _, err := fmt.Fprintf(stdout, "The configuration in %s is valid, and the files it names can be used.\n", *path); err != nil {
		return exitFailure
	}
	return exitOK
}

// userNote returns what skywave check says of a source user with the
// administrator's name, or "". The administration endpoints take that name
// for the administrator's, so they refuse the source's password.
func userNote(cfg *config.Config) string {
	if cfg.Admin.PasswordHash == "" {
		return ""
	}
	who := ""
	if cfg.MountDefaults.SourceUser == cfg.Admin.User {
		who = "mount_defaults.source_user"
	} else if i := slices.IndexFunc(cfg.Mounts, func(m config.Mount) bool { return m.SourceUser == cfg.Admin.User }); i >= 0 {
		who = "The source_user of " + cfg.Mounts[i].Path
	}
	if who == "" {
		return ""
	}
	return who + " is also admin.user, so the title updates of a source that logs in with it are refused; give one of them another name."
}

// srtNote returns what skywave check says of a configuration that takes no
// SRT source although part of it is there for one, or "". It may be
// written in steps, so it is valid.
func srtNote(cfg *config.Config) string {
	i := slices.IndexFunc(cfg.Mounts, func(m config.Mount) bool { return m.SRTPassphraseFile != "" })
	switch {
	case i >= 0 && len(cfg.Server.SRT) == 0:
		return fmt.Sprintf("%s sets srt_passphrase_file, but there is no [[server.srt]] table, so no SRT source can connect.", cfg.Mounts[i].Path)
	case i < 0 && len(cfg.Server.SRT) > 0:
		return "The file has a [[server.srt]] table, but no mount sets srt_passphrase_file, so every SRT source is refused."
	}
	return ""
}

// shoutcastNote returns what skywave check says of the addresses that
// take Shoutcast sources from the network, or "". Neither the text login
// nor Ultravox, which sends its cipher key in clear, protects the
// password. An address on loopback is left out: nothing sent to it leaves
// the machine.
func shoutcastNote(cfg *config.Config) string {
	var addrs []string
	for _, ep := range cfg.Server.Endpoints() {
		if ep.ShoutcastMount == "" {
			continue
		}
		if host, _, err := net.SplitHostPort(ep.Address); err != nil || !loopback(host) {
			addrs = append(addrs, ep.Address)
		}
	}
	if len(addrs) == 0 {
		return ""
	}
	return fmt.Sprintf("Shoutcast sources send their password and stream unprotected, with Ultravox too, so whoever can watch the network can read what they send to %s; take them only over a trusted network or an encrypted tunnel, or use sources that support TLS.", strings.Join(addrs, ", "))
}

// passphraseNote returns what skywave check says of the mounts whose SRT
// passphrase is shorter than shortPassphrase, or "". It reads the
// passphrase files, and never says what they hold. A file that cannot be
// used is server.CheckFiles's to report.
func passphraseNote(cfg *config.Config) string {
	var mounts []string
	for _, m := range cfg.Mounts {
		if m.SRTPassphraseFile == "" {
			continue
		}
		if p, err := auth.LoadPassphrase(m.SRTPassphraseFile); err == nil && utf8.RuneCountInString(p) < shortPassphrase {
			mounts = append(mounts, m.Path)
		}
	}
	if len(mounts) == 0 {
		return ""
	}
	return fmt.Sprintf("The SRT passphrase of %s is shorter than %d characters, and whoever records an SRT connection can try passphrases against the recording without Skywave noticing; use a long random one.", strings.Join(mounts, ", "), shortPassphrase)
}
