// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/state"
)

// runResetTwoStep implements "skywave reset-two-step": turn off the web admin
// TOTP of the administrator or of a mount's source user, for someone
// who lost both the app and the recovery codes.
func runResetTwoStep(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("reset-two-step", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("config", defaultConfigPath, "path to the configuration `file`")
	admin := fs.Bool("admin", false, "turn off the administrator's TOTP")
	mountPath := fs.String("mount", "", "turn off the TOTP of the source user of the mount at `path`, such as /live")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "Usage: skywave reset-two-step [-config file] (-admin | -mount path)\n\n"+
			"Turns off the web admin's TOTP for the administrator or a mount's source user, who then\n"+
			"signs in with the password alone and can set TOTP up again. Run it as the user Skywave\n"+
			"runs as. A running server notices the change at the next sign-in.\n\nFlags:")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "skywave reset-two-step takes no arguments besides flags, but was given %q.\n", fs.Args())
		return exitUsage
	}
	if *admin == (*mountPath != "") {
		_, _ = fmt.Fprintln(stderr, "skywave reset-two-step needs exactly one of -admin and -mount.")
		return exitUsage
	}
	role, who := state.AdminRole, "the administrator"
	if !*admin {
		role, who = *mountPath, "the source user of "+*mountPath
	}
	cfg, err := config.Load(*path)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "skywave reset-two-step: %s: %v\n", *path, err)
		return exitFailure
	}
	if cfg.Server.StateDir == "" {
		_, _ = fmt.Fprintf(stderr, "skywave reset-two-step: %s sets no server.state_dir, so there is no TOTP to turn off.\n", *path)
		return exitFailure
	}
	if err := checkStateOwner(cfg.Server.StateDir); err != nil {
		_, _ = fmt.Fprintf(stderr, "skywave reset-two-step: %v.\n", err)
		return exitFailure
	}
	store, err := state.Open(cfg.Server.StateDir)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "skywave reset-two-step: %v.\n", err)
		return exitFailure
	}
	var had bool
	err = store.UpdateTOTP(role, func(cur *state.TOTP) (*state.TOTP, bool, error) {
		had = cur != nil
		return nil, had, nil
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "skywave reset-two-step: %v.\n", err)
		return exitFailure
	}
	msg := fmt.Sprintf("TOTP is off for %s, who now signs in to the web admin with the password alone.\n", who)
	if !had {
		msg = fmt.Sprintf("%s had no TOTP to turn off.\n", capitalize(who))
	}
	if _, err := io.WriteString(stdout, msg); err != nil {
		return exitFailure
	}
	return exitOK
}

// capitalize returns s with its first letter in upper case.
func capitalize(s string) string {
	if s == "" || s[0] < 'a' || s[0] > 'z' {
		return s
	}
	return string(s[0]-'a'+'A') + s[1:]
}
