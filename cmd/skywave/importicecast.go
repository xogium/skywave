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
	"github.com/xogium/skywave/internal/icecastxml"
	"github.com/xogium/skywave/internal/sandbox"
)

// importHashParams are the costs of the hashes import-icecast makes;
// tests lower them.
var importHashParams = auth.DefaultParams()

// runImportIcecast implements "skywave import-icecast": convert an
// icecast.xml into a Skywave configuration.
func runImportIcecast(args []string, stdout, stderr io.Writer) int {
	return importIcecast(args, os.Stdin, stdout, stderr)
}

// importIcecast converts the icecast.xml that args name, or stdin when
// they name -, as runImportIcecast describes.
func importIcecast(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("import-icecast", flag.ContinueOnError)
	flags.SetOutput(stderr)
	output := flags.String("output", "", "write the configuration to this new `file`, and relay passwords to files beside it, instead of standard output")
	flags.Usage = func() {
		_, _ = fmt.Fprintln(flags.Output(), "Usage: skywave import-icecast [-output file] icecast.xml\n\n"+
			"Converts an Icecast configuration file, or standard input when it is -,\n"+
			"into a Skywave configuration, and\n"+
			"reports on standard error everything it could not translate and every\n"+
			"password the file holds in plain text. See docs/migrating.md.\n\nFlags:")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	if flags.NArg() != 1 {
		_, _ = fmt.Fprintln(stderr, "skywave import-icecast needs one argument, the icecast.xml file to convert.")
		flags.Usage()
		return exitUsage
	}
	input, name, fromStdin := flags.Arg(0), filepath.Base(flags.Arg(0)), flags.Arg(0) == "-"
	// icecast.xml may come from elsewhere, so its parser runs restricted
	// to reading the file itself, or no file when it comes on standard
	// input, which is open already, and the system files every command
	// reads, and to writing in the directory of -output; the network is
	// not restricted.
	var read, write []string
	if fromStdin {
		input, name = "standard input", "icecast.xml"
	} else {
		read = []string{input}
	}
	if *output != "" {
		write = []string{filepath.Dir(*output)}
	}
	if err := restrictCommand("import-icecast", sandbox.Command(sandboxEnv(), read, write)); err != nil {
		_, _ = fmt.Fprintln(stderr, err.Error()+".")
		return exitFailure
	}
	var data []byte
	var err error
	if fromStdin {
		data, err = readAllLimited(stdin, input, icecastxml.MaxSize)
	} else {
		data, err = readLimited(input, icecastxml.MaxSize)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "skywave import-icecast: %v.\n", err)
		return exitFailure
	}
	prefix := ""
	if *output != "" {
		prefix = strings.TrimSuffix(filepath.Base(*output), filepath.Ext(*output))
	}
	params := importHashParams
	res, err := icecastxml.Convert(data, icecastxml.Options{
		Name:       name,
		FilePrefix: prefix,
		Hash: func(password string) (string, error) {
			return auth.HashPassword([]byte(password), params, rand.Reader)
		},
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "skywave import-icecast could not convert %s: %v.\n", input, err)
		return exitFailure
	}
	for _, w := range res.Warnings {
		where := input
		if w.Line > 0 {
			where = fmt.Sprintf("%s:%d", input, w.Line)
		}
		label := ""
		if w.Password {
			label = "Plain-text password: "
		}
		_, _ = fmt.Fprintf(stderr, "%s: %s%s\n", where, label, w.Text)
	}

	if *output == "" {
		if _, err := stdout.Write(res.TOML); err != nil {
			_, _ = fmt.Fprintf(stderr, "skywave import-icecast could not write to standard output: %v.\n", err)
			return exitFailure
		}
	} else if err := checkDirOwner(filepath.Dir(*output)); err != nil {
		_, _ = fmt.Fprintf(stderr, "skywave import-icecast wrote nothing: %v.\n", err)
		return exitFailure
	} else if err := writeNew(*output, res); err != nil {
		_, _ = fmt.Fprintf(stderr, "skywave import-icecast: %v.\n", err)
		return exitFailure
	}
	summarize(stderr, input, *output, res)
	if res.Invalid {
		return exitFailure
	}
	return exitOK
}

// summarize tells on w what the conversion left to do.
func summarize(w io.Writer, input, output string, res *icecastxml.Result) {
	passwords := 0
	for _, x := range res.Warnings {
		if x.Password {
			passwords++
		}
	}
	others := len(res.Warnings) - passwords
	var b strings.Builder
	fmt.Fprintf(&b, "skywave import-icecast converted %s", input)
	if output != "" {
		fmt.Fprintf(&b, " into %s", output)
		for _, f := range res.Files {
			fmt.Fprintf(&b, " and %s", filepath.Join(filepath.Dir(output), f.Name))
		}
	}
	fmt.Fprintf(&b, ", with %d %s", others, plural(others, "warning", "warnings"))
	if passwords > 0 {
		fmt.Fprintf(&b, " about what it translated, and %d about %s that %s holds in plain text",
			passwords, plural(passwords, "a password", "passwords"), input)
	}
	b.WriteString(".")
	if res.Invalid {
		b.WriteString(" Skywave refuses the result as it is: change what the warnings without a line number describe, then run skywave check.")
	} else {
		b.WriteString(" Read the warnings, then run skywave check on the result.")
	}
	_, _ = fmt.Fprintln(w, b.String())
}

// plural returns one for n == 1 and many otherwise.
func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// readLimited reads the file at path, refusing one larger than limit.
func readLimited(path string, limit int) ([]byte, error) {
	f, err := os.Open(path) //nolint:gosec // The path is chosen by the operator on the command line.
	if err != nil {
		return nil, fmt.Errorf("could not open %s: %w", path, err)
	}
	defer f.Close() //nolint:errcheck // Read-only file; a close error cannot lose data.
	return readAllLimited(f, path, limit)
}

// readAllLimited reads r, called name in errors, to its end, and refuses
// more than limit bytes.
func readAllLimited(r io.Reader, name string, limit int) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, int64(limit)+1))
	if err != nil {
		return nil, fmt.Errorf("could not read %s: %w", name, err)
	}
	if len(data) > limit {
		return nil, fmt.Errorf("%s is larger than the %d byte limit", name, limit)
	}
	return data, nil
}

// writeNew writes the configuration to output and its secret files
// beside it, each new and of mode 0600. It writes nothing when any of
// them exists, and removes what it wrote when one fails.
func writeNew(output string, res *icecastxml.Result) error {
	type file struct {
		path string
		data []byte
	}
	files := []file{{output, res.TOML}}
	for _, f := range res.Files {
		files = append(files, file{filepath.Join(filepath.Dir(output), f.Name), f.Data})
	}
	for _, f := range files {
		if _, err := os.Lstat(f.path); err == nil {
			return fmt.Errorf("%s already exists; choose another -output, or move the file away", f.path)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("could not check whether %s exists: %w", f.path, err)
		}
	}
	var written []string
	for _, f := range files {
		if err := writeExclusive(f.path, f.data); err != nil {
			for _, p := range written {
				if rerr := os.Remove(p); rerr != nil {
					err = fmt.Errorf("%w; %s, written before, could not be removed either: %w", err, p, rerr)
				}
			}
			return err
		}
		written = append(written, f.path)
	}
	return nil
}

// writeExclusive creates path, which must not exist, with mode 0600 and
// writes data to it, removing it again when that fails.
func writeExclusive(path string, data []byte) error {
	return writeExclusiveThen(path, data, func(*os.File) {})
}

// writeExclusiveThen does what writeExclusive does, and calls then with
// the file before closing it. What is left to do to the file is done
// there, since another file may be at path afterwards when someone else
// can write to its directory.
func writeExclusiveThen(path string, data []byte, then func(*os.File)) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // The path is chosen by the operator on the command line.
	if err != nil {
		return fmt.Errorf("could not create %s: %w", path, err)
	}
	_, werr := f.Write(data)
	if werr == nil {
		then(f)
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		return nil
	}
	err = fmt.Errorf("could not write %s: %w", path, werr)
	if rerr := os.Remove(path); rerr != nil {
		err = fmt.Errorf("%w; the partly written file could not be removed either: %w", err, rerr)
	}
	return err
}
