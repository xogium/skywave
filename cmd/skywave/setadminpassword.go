// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/configfile"
	"github.com/xogium/skywave/internal/sandbox"
)

// runSetAdminPassword implements "skywave set-admin-password": set up
// the administrator in an existing configuration, or change its
// password.
func runSetAdminPassword(args []string, stdout, stderr io.Writer) int {
	return setAdminPassword(args, os.Stdin, isTerminal(os.Stdin), stdout, stderr, auth.DefaultParams())
}

// setAdminPassword reads the password from stdin, saying first that it
// will be visible when interactive is true, and hashes it with params.
func setAdminPassword(args []string, stdin io.Reader, interactive bool, stdout, stderr io.Writer, params auth.Params) int {
	fs := flag.NewFlagSet("set-admin-password", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("config", defaultConfigPath, "path to the configuration `file`")
	user := fs.String("user", "", "also change the administrator's user `name`, which is otherwise kept, or admin when there is none")
	random := fs.Bool("random", false, "make a random password and print it, instead of reading one")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "Usage: skywave set-admin-password [-config file] [-user name] [-random]\n\n"+
			"Sets the administrator's password in a configuration file, adding the administrator\n"+
			"if there is none, and leaves the rest of the file as it is. The password is read from\n"+
			"the first line of standard input. Reload or restart Skywave afterwards.\n\nFlags:")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintln(stderr, "skywave set-admin-password takes no arguments besides flags; give the password on standard input, not on the command line.")
		return exitUsage
	}
	fail := func(err error) int {
		_, _ = fmt.Fprintf(stderr, "skywave set-admin-password changed nothing: %v\n", err)
		return exitFailure
	}
	// The command writes only in the directory that holds the name it
	// was given. A link there that leads elsewhere is refused, and
	// Landlock refuses to follow it too, so that someone who can change
	// that directory cannot lead the command to another file.
	env := sandboxEnv()
	home := sandbox.ConfigHome(*path, env)
	if target, out := sandbox.ConfigLeavesHome(*path, env); out {
		return fail(fmt.Errorf("%s is a link to %s, outside %s, and the command writes only in the directory that holds the name it is given; give the file's own path with -config instead", *path, target, home))
	}
	if err := checkDirOwner(home); err != nil {
		return fail(err)
	}
	// A file that cannot be changed is reported before a password is
	// asked for. It is read again afterwards, so that a change made to it
	// while someone typed is not undone.
	if _, _, _, err := loadDocument(*path); err != nil {
		return fail(err)
	}
	// From here on, the command reads only the configuration's directory
	// and writes only in it.
	if err := restrictCommand("set-admin-password", sandbox.Command(env, sandbox.ConfigDirs(*path, env), []string{home})); err != nil {
		_, _ = fmt.Fprintln(stderr, err.Error()+".")
		return exitFailure
	}
	var password []byte
	var err error
	if *random {
		password = []byte(rand.Text())
	} else {
		if interactive {
			_, _ = fmt.Fprintln(stderr, "Type the administrator's new password and press Return. It will be visible as you type.")
		}
		if password, err = readNewPassword(stdin, interactive, stderr); err != nil {
			return fail(err)
		}
	}
	hash, err := auth.HashPassword(password, params, rand.Reader)
	if err != nil {
		return fail(err)
	}
	doc, read, _, err := loadDocument(*path)
	if err != nil {
		return fail(err)
	}
	cfg, err := writeAdmin(*path, doc, read, *user, hash)
	if err != nil {
		return fail(err)
	}
	msg := fmt.Sprintf("The password of the administrator, %s, is set in %s.\n", cfg.Admin.User, *path)
	if *random {
		msg += fmt.Sprintf("It is: %s\nKeep a copy now: the file holds only a hash, so it cannot be shown again.\n", password)
	}
	msg += "Reload or restart Skywave to use it.\n"
	if cfg.Server.StateDir != "" {
		msg += "Security keys and passkeys that the administrator added to the web admin before still work, and a passkey signs in without the password.\n" +
			"Remove those you do not know on its Security keys page, or all of them, with TOTP, with skywave reset-two-step -admin.\n"
	}
	if _, err := io.WriteString(stdout, msg); err != nil {
		_, _ = fmt.Fprintf(stderr, "skywave set-admin-password set the password, but could not write to standard output: %v.\n", err)
		return exitFailure
	}
	return exitOK
}

// loadDocument reads the configuration at path for editing, refusing one
// that Skywave would not accept as it is, and returns the text it read
// and the configuration it holds as well.
func loadDocument(path string) (*configfile.Document, []byte, *config.Config, error) {
	data, err := configfile.Read(path)
	if err != nil {
		return nil, nil, nil, err
	}
	cfg, err := config.ParseFile(path, data)
	if err != nil {
		return nil, nil, nil, err
	}
	doc, err := configfile.Parse(data)
	return doc, data, cfg, err
}

// writeAdmin puts the administrator's password hash, and the user name
// unless it is empty, into doc and doc into the file at path, which must
// still hold read. It returns the configuration the file then holds.
func writeAdmin(path string, doc *configfile.Document, read []byte, user, hash string) (*config.Config, error) {
	admin := configfile.Table{Name: "admin"}
	if user != "" {
		if err := doc.Set(admin, "user", user); err != nil {
			return nil, err
		}
	}
	if err := doc.Set(admin, "password_hash", hash); err != nil {
		return nil, err
	}
	cfg, err := config.ParseFile(path, doc.Bytes())
	if err != nil {
		return nil, err
	}
	if err := configfile.Replace(path, read, doc.Bytes()); err != nil {
		return nil, err
	}
	return cfg, nil
}
