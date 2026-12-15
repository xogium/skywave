// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/sandbox"
)

// maxSignedValidity bounds how long a signed URL may stay valid.
const maxSignedValidity = 100 * 365 * 24 * time.Hour

// runSignURL implements "skywave sign-url": print a URL that lets a
// listener play a mount until a time, signed with the mount's key.
func runSignURL(args []string, stdout, stderr io.Writer) int {
	return signURL(args, time.Now(), stdout, stderr)
}

// signURL is runSignURL with the current time given as now.
func signURL(args []string, now time.Time, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("sign-url", flag.ContinueOnError)
	fs.SetOutput(stderr)
	keyFile := fs.String("key-file", "", "the file named by the mount's listener_url_key_file (required)")
	valid := fs.Duration("valid", 24*time.Hour, "how long the URL lets listeners in, such as 30m or 168h")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "Usage: skywave sign-url -key-file file [-valid duration] url\n\nPrints url with the expires and sig parameters that let a listener play its mount\nuntil the time given by -valid. url is the mount's URL, such as\nhttps://example.com/live, or only its path. See docs/mounts-and-fallback.md.\n\nFlags:")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	if fs.NArg() != 1 {
		_, _ = fmt.Fprintln(stderr, "skywave sign-url needs exactly one argument, the URL to sign.")
		return exitUsage
	}
	if *keyFile == "" {
		_, _ = fmt.Fprintln(stderr, "skywave sign-url needs -key-file, the file named by the mount's listener_url_key_file.")
		return exitUsage
	}
	if *valid <= 0 || *valid > maxSignedValidity {
		_, _ = fmt.Fprintf(stderr, "skywave sign-url: -valid must be greater than 0s and at most %s, but it is %s.\n", maxSignedValidity, *valid)
		return exitUsage
	}
	u, err := url.Parse(fs.Arg(0))
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "skywave sign-url: %q is not a URL: %v.\n", fs.Arg(0), err)
		return exitUsage
	}
	if msg := config.CheckMountPath(u.Path); msg != "" {
		_, _ = fmt.Fprintf(stderr, "skywave sign-url: the URL's path %q is not a mount path: it %s.\n", u.Path, msg)
		return exitUsage
	}
	if err := restrictCommand("sign-url", sandbox.Command(sandboxEnv(), []string{*keyFile}, nil), true); err != nil {
		_, _ = fmt.Fprintln(stderr, err.Error()+".")
		return exitFailure
	}
	key, err := auth.LoadURLKey(*keyFile)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "skywave sign-url: %v.\n", err)
		return exitFailure
	}
	q := u.Query()
	for k, v := range auth.SignURL(key, u.Path, now.Add(*valid)) {
		q[k] = v
	}
	u.RawQuery = q.Encode()
	if _, err := fmt.Fprintln(stdout, u.String()); err != nil {
		return exitFailure
	}
	return exitOK
}
