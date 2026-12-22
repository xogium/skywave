// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Command skywave is an Icecast-compatible audio streaming server.
//
// The first argument names a subcommand; run "skywave help" for the list.
package main

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"github.com/xogium/skywave/internal/observe"
)

// Exit statuses shared by every subcommand.
const (
	exitOK      = 0 // The command succeeded.
	exitFailure = 1 // The command ran and failed.
	exitUsage   = 2 // The command line was invalid.
)

// command is one skywave subcommand.
type command struct {
	name    string
	summary string
	run     func(args []string, stdout, stderr io.Writer) int
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run dispatches args to a subcommand and returns the process exit status.
func run(args []string, stdout, stderr io.Writer) int {
	if refuseRoot(observe.NewSwitch(stderr, observe.Options{Level: slog.LevelInfo}).Logger(), effectiveUID()) {
		return exitFailure
	}
	cmds := commands()
	if len(args) == 0 {
		// Nothing useful can be done if writing to stderr fails.
		_ = printUsage(stderr, "skywave needs a subcommand.\n", cmds)
		return exitUsage
	}
	name := args[0]
	if name == "help" || name == "-h" || name == "-help" || name == "--help" {
		if err := printUsage(stdout, "", cmds); err != nil {
			_, _ = fmt.Fprintf(stderr, "skywave could not write its usage text to standard output: %v.\n", err)
			return exitFailure
		}
		return exitOK
	}
	for _, c := range cmds {
		if c.name == name {
			return c.run(args[1:], stdout, stderr)
		}
	}
	_ = printUsage(stderr, fmt.Sprintf("skywave has no subcommand named %q.\n", name), cmds)
	return exitUsage
}

// commands returns every subcommand in the order the usage text lists them.
func commands() []command {
	return []command{
		{name: "serve", summary: "run the server until SIGINT or SIGTERM.", run: runServe},
		{name: "config", summary: "ask a few questions and write a first configuration file from the answers.", run: runConfig},
		{name: "check", summary: "validate a configuration file and report every problem in it.", run: runCheck},
		{name: "hash-password", summary: "read a password from standard input and print its argon2id hash.", run: runHashPassword},
		{name: "set-admin-password", summary: "set the administrator's password in a configuration file, adding the administrator if there is none.", run: runSetAdminPassword},
		{name: "reset-two-step", summary: "turn off the web admin's TOTP and security keys for the administrator or a mount's source user.", run: runResetTwoStep},
		{name: "import-icecast", summary: "convert an Icecast configuration file, icecast.xml, into a Skywave configuration.", run: runImportIcecast},
		{name: "generate-key", summary: "write a new random key for signed links to a file.", run: runGenerateKey},
		{name: "sign-url", summary: "print a URL that lets a listener play a mount until a given time.", run: runSignURL},
		{name: "ctl", summary: "send an administration request to a running server.", run: runCtl},
		{name: "version", summary: "print the version of this binary and the commit it was built from.", run: runVersion},
	}
}

// printUsage writes prefix followed by the list of subcommands to w.
func printUsage(w io.Writer, prefix string, cmds []command) error {
	var b strings.Builder
	b.WriteString(prefix)
	b.WriteString("Usage: skywave <subcommand> [flags]\n\nSubcommands:\n  help: print this list.\n")
	for _, c := range cmds {
		fmt.Fprintf(&b, "  %s: %s\n", c.name, c.summary)
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// refuseRoot logs why skywave does not run with the effective user ID
// euid and returns true when that user is root, for every command and
// whatever the configuration and whoever owns it. None of them needs
// root: the user skywave owns the configuration and the state, a port
// below 1024 needs only CAP_NET_BIND_SERVICE, and a file only root may
// read, such as an icecast.xml, can come on standard input. Root, on the
// other hand, could be led by a link in a directory of that user, or by
// what the configuration names, to read or change any file, and a
// server that parses what network clients send should hold none of its
// rights. Where processes have no user ID, nothing is refused.
func refuseRoot(log *slog.Logger, euid uint32) bool {
	if !userIDs || euid != 0 {
		return false
	}
	log.Error("Skywave will not run as root: run skywave and its commands as the user skywave, for example with the systemd unit for skywave serve or with sudo -u skywave, and to listen on a port below 1024, give skywave serve CAP_NET_BIND_SERVICE or put a reverse proxy in front of it.", observe.ID("SW-ROOT-REFUSED"))
	return true
}
