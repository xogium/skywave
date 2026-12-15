// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package setup asks the questions of skywave config and makes a first
// configuration file from the answers.
//
// Each question is one line of plain text and takes one line as its
// answer, so it works with a screen reader, over a serial line, and with
// answers piped in. Nothing is written to disk here.
package setup

import (
	"bufio"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxAnswer is the longest answer accepted, in bytes; it is also the
// longest password skywave hash-password takes.
const maxAnswer = 1024

var (
	// ErrDeclined is returned when the last question, whether to write
	// the configuration, is answered with no.
	ErrDeclined = errors.New("the configuration was not confirmed")
	// ErrInputEnded is returned when the input ends before the last
	// question is answered.
	ErrInputEnded = errors.New("the input ended before the last question was answered")
)

// Options is what Run needs from its caller.
type Options struct {
	// Path is the file the configuration is for, as questions name it.
	Path string
	// StateDir is the default answer for server.state_dir; empty makes
	// keeping no state the default.
	StateDir string
	// Check returns, as complete sentences, every problem that would
	// stop Skywave from starting with the given configuration document.
	// It is called after each answer.
	Check func(document []byte) []string
	// Hash returns the hash to store for a password.
	Hash func(password string) (string, error)
}

// Password is a password that Run made up, to be shown once.
type Password struct {
	// For says who uses the password, such as "The source password".
	For string
	// Value is the password itself.
	Value string
}

// Result is a finished configuration.
type Result struct {
	// TOML is the configuration document.
	TOML []byte
	// Passwords are the passwords made up for empty answers, which the
	// document holds only as hashes.
	Passwords []Password
	// AdminURL is an address of the web admin, or empty when the
	// configuration has no administrator.
	AdminURL string
}

// wizard is one run of the questions.
type wizard struct {
	in   *bufio.Reader
	out  io.Writer
	opts Options
	a    answers
	made []Password
	// err is the first error met; once it is set, every question
	// returns at once.
	err error
}

// Run asks its questions on out, reads the answers from in, and returns
// the configuration they make.
func Run(in io.Reader, out io.Writer, opts Options) (*Result, error) {
	w := &wizard{in: bufio.NewReaderSize(in, maxAnswer+2), out: out, opts: opts}
	// Every document checked on the way needs a source password, so it
	// starts with one that nobody knows.
	w.a.sourceHash = w.hash(rand.Text())

	w.say("This makes a new Skywave configuration, %s, from your answers.", opts.Path)
	w.say("The answer in square brackets is used when you press Return alone.")
	w.say("Nothing is written before the last question; press Control-C to stop at any time.")
	w.network()
	w.admin()
	w.sources()
	w.mounts()
	w.confirm()
	if w.err != nil {
		return nil, w.err
	}
	return &Result{TOML: w.a.render(), Passwords: w.made, AdminURL: w.a.adminURL()}, nil
}

// network asks where Skywave listens and how it is reached.
func (w *wizard) network() {
	w.say("")
	w.say("Who can connect: type all for every address of this machine, local for programs on this machine only, or one IP address.")
	w.set("Address to listen on", "all", func(a *answers, v string) string {
		switch strings.ToLower(v) {
		case "all":
			a.hosts = []string{"0.0.0.0", "::"}
		case "local":
			a.hosts = []string{"127.0.0.1", "::1"}
		default:
			ip, err := netip.ParseAddr(v)
			if err != nil {
				return fmt.Sprintf("%q is not all, local or an IP address such as 192.0.2.1.", v)
			}
			a.hosts = []string{ip.String()}
		}
		a.local = strings.EqualFold(v, "local")
		return ""
	})
	w.set("Port for HTTP", "8000", func(a *answers, v string) string { return setPort(&a.port, v) })
	w.warnLowPort(w.a.port)

	if w.a.local && w.yes("Do listeners reach Skywave through a reverse proxy on this machine", true) {
		w.a.proxied = true
	}
	if !w.a.proxied && w.yes("Accept HTTPS as well, with a certificate you already have", false) {
		w.https()
	}

	w.say("")
	w.say("The public URL is the address listeners type, such as https://radio.example.com. It is used in links to cover art, and passkeys need it to start with https.")
	w.set("Public URL, or empty for none", "", func(a *answers, v string) string { a.publicURL = v; return "" })
}

// https asks for the certificate and the port to use it on.
func (w *wizard) https() {
	w.say("")
	w.say("File names are relative to the directory of the configuration file.")
	for w.err == nil {
		cert := w.line("Certificate file in PEM format, or empty to go on without HTTPS", "")
		if cert == "" {
			return
		}
		key := w.line("Private key file in PEM format", "")
		if key == "" {
			w.say("A certificate cannot be used without its private key.")
			continue
		}
		if w.try(func(a *answers) { a.certFile, a.keyFile = cert, key }) {
			break
		}
	}
	w.set("Port for HTTPS", "8443", func(a *answers, v string) string { return setPort(&a.tlsPort, v) })
	w.warnLowPort(w.a.tlsPort)
}

// admin asks for the administrator's login.
func (w *wizard) admin() {
	w.say("")
	w.say("An administrator can use the web admin at /admin/, the JSON API and skywave ctl.")
	if !w.yes("Set up an administrator", true) {
		return
	}
	w.set("Administrator's user name", "admin", func(a *answers, v string) string { a.adminUser = v; return "" })
	hash := w.password("The administrator's password")
	w.a.adminHash = hash

	w.say("")
	w.say("Two-step sign-in and passkeys for the web admin are kept in a directory that Skywave must be able to write to.")
	question, def := "Directory for them, or none", w.opts.StateDir
	if def == "" {
		def = "none"
	}
	w.set(question, def, func(a *answers, v string) string {
		if strings.EqualFold(v, "none") {
			v = ""
		}
		a.stateDir = v
		return ""
	})
}

// sources asks for the login that sources use.
func (w *wizard) sources() {
	w.say("")
	w.say("Sources are the programs that send audio to Skywave. They log in with a user name and password, the same for every mount.")
	w.set("User name for sources", "source", func(a *answers, v string) string { a.sourceUser = v; return "" })
	hash := w.password("The source password")
	if w.err == nil {
		w.a.sourceHash = hash
	}
}

// mounts asks for the mounts to list, one after the other.
func (w *wizard) mounts() {
	w.say("")
	w.say("A mount is the path of one stream, such as /live. Sources can also make mounts that the configuration does not list.")
	question, def := "Describe a mount now", true
	for w.yes(question, def) {
		w.mount()
		question, def = "Describe another mount", false
	}
}

// mount asks about one mount.
func (w *wizard) mount() {
	path := ""
	if len(w.a.mounts) == 0 {
		path = "/live"
	}
	w.set("Path of the mount", path, func(a *answers, v string) string {
		if v == "" {
			return "A mount needs a path, such as /live."
		}
		a.mounts = append(a.mounts, mount{path: v})
		return ""
	})
	last := func(a *answers) *mount { return &a.mounts[len(a.mounts)-1] }
	w.set("Name of the station, or empty to use what the source sends", "", func(a *answers, v string) string { last(a).name = v; return "" })
	w.set("Description, or empty to use what the source sends", "", func(a *answers, v string) string { last(a).description = v; return "" })
	w.set("Genre, or empty to use what the source sends", "", func(a *answers, v string) string { last(a).genre = v; return "" })

	w.say("While the mount has no source, its listeners can hear another mount or an audio file played in a loop. Either must be in the same format as the mount.")
	for w.err == nil {
		switch kind := strings.ToLower(w.line("Type none, mount or file", "none")); kind {
		case "none":
			return
		case "mount":
			w.set("Path of the other mount, or empty for none", "", func(a *answers, v string) string { last(a).fallback = v; return "" })
			return
		case "file":
			w.set("Name of the audio file, or empty for none", "", func(a *answers, v string) string { last(a).fallbackFile = v; return "" })
			return
		default:
			w.say("%q is not none, mount or file.", kind)
		}
	}
}

// confirm sums up the answers and asks whether to write them.
func (w *wizard) confirm() {
	w.say("")
	w.say("The configuration:")
	for _, line := range w.a.summary() {
		w.say("- %s", line)
	}
	if !w.yes("Write it to "+w.opts.Path, true) && w.err == nil {
		w.err = ErrDeclined
	}
}

// say writes one line.
func (w *wizard) say(format string, args ...any) {
	w.write(fmt.Sprintf(format, args...) + "\n")
}

// write writes text to the output.
func (w *wizard) write(text string) {
	if w.err != nil {
		return
	}
	if _, err := io.WriteString(w.out, text); err != nil {
		w.err = fmt.Errorf("could not write a question: %w", err)
	}
}

// raw asks question and returns the line given as its answer, without
// its line ending. It asks again for a line that cannot be an answer.
func (w *wizard) raw(question, def string) string {
	for w.err == nil {
		if def != "" {
			question, def = fmt.Sprintf("%s [%s]", question, def), ""
		}
		w.write(question + ": ")
		if w.err != nil {
			break
		}
		line, err := w.in.ReadSlice('\n')
		tooLong := false
		for errors.Is(err, bufio.ErrBufferFull) {
			tooLong = true
			_, err = w.in.ReadSlice('\n')
		}
		if err != nil && !errors.Is(err, io.EOF) {
			w.err = fmt.Errorf("could not read an answer: %w", err)
			break
		}
		if err != nil && len(line) == 0 {
			w.say("")
			w.err = ErrInputEnded
			break
		}
		if tooLong {
			w.say("That answer is longer than %d bytes.", maxAnswer)
			continue
		}
		text := strings.TrimSuffix(strings.TrimSuffix(string(line), "\n"), "\r")
		switch {
		case len(text) > maxAnswer:
			w.say("That answer is longer than %d bytes.", maxAnswer)
		case !utf8.ValidString(text) || strings.ContainsFunc(text, unicode.IsControl):
			w.say("That answer holds a character that is not text, as an arrow key can add. Type it again.")
		default:
			return text
		}
	}
	return ""
}

// line asks question and returns the answer without spaces around it, or
// def when it is empty.
func (w *wizard) line(question, def string) string {
	if v := strings.TrimSpace(w.raw(question, def)); v != "" {
		return v
	}
	return def
}

// yes asks a question that takes yes or no. It returns false once the
// run has failed.
func (w *wizard) yes(question string, def bool) bool {
	text := "no"
	if def {
		text = "yes"
	}
	for w.err == nil {
		v := w.line(question+"? Type yes or no", text)
		if w.err != nil {
			break
		}
		switch strings.ToLower(v) {
		case "y", "yes":
			return true
		case "n", "no":
			return false
		}
		w.say("%q is not yes or no.", v)
	}
	return false
}

// set asks question until apply takes the answer, returning no problem,
// and the configuration with it passes Options.Check.
func (w *wizard) set(question, def string, apply func(a *answers, v string) string) {
	for w.err == nil {
		v := w.line(question, def)
		if w.err != nil {
			return
		}
		problem := ""
		ok := w.try(func(a *answers) { problem = apply(a, v) })
		if problem != "" {
			w.say("%s", problem)
			continue
		}
		if ok {
			return
		}
	}
}

// try applies change to a copy of the answers and keeps it if the
// configuration it makes passes Options.Check; otherwise it says why not.
func (w *wizard) try(change func(*answers)) bool {
	if w.err != nil {
		return false
	}
	next := w.a
	next.mounts = slices.Clone(w.a.mounts)
	change(&next)
	problems := w.opts.Check(next.render())
	for _, p := range problems {
		w.say("%s", p)
	}
	if len(problems) > 0 {
		return false
	}
	w.a = next
	return true
}

// password asks for a password, described by who, and returns its hash.
// It makes one up when the answer is empty. A typed one is asked for a
// second time, and both are asked again when the two differ, so that a
// typing mistake does not become a password nobody knows.
func (w *wizard) password(who string) string {
	var v string
	for {
		v = w.raw(who+", visible as you type, or empty to have a random one made", "")
		if w.err != nil {
			return ""
		}
		if v == "" {
			break
		}
		again := w.raw("Type it again", "")
		if w.err != nil {
			return ""
		}
		if again == v {
			break
		}
		w.say("The two passwords differ.")
	}
	if v == "" {
		v = rand.Text()
		w.made = append(w.made, Password{For: who, Value: v})
		w.say("A random password will be shown once the configuration is written.")
	}
	return w.hash(v)
}

// hash returns the hash of password.
func (w *wizard) hash(password string) string {
	if w.err != nil {
		return ""
	}
	h, err := w.opts.Hash(password)
	if err != nil {
		w.err = fmt.Errorf("could not hash a password: %w", err)
	}
	return h
}

// setPort stores the port number written in v, or returns why it cannot.
func setPort(port *int, v string) string {
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > 65535 {
		return fmt.Sprintf("%q is not a port number between 1 and 65535.", v)
	}
	*port = n
	return ""
}

// warnLowPort says what a port below 1024 needs.
func (w *wizard) warnLowPort(port int) {
	if port > 0 && port < 1024 {
		w.say("Most systems let only privileged programs use a port below 1024; docs/installation.md says how to allow it for the systemd service.")
	}
}
