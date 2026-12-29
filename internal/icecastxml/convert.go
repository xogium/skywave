// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package icecastxml converts an Icecast configuration file,
// icecast.xml, into a Skywave configuration in TOML. It works from
// Icecast's published description of the file only. Every setting it
// cannot translate is reported as a warning and noted in a comment of
// the output, and every password the file holds in plain text is hashed
// with argon2id and reported too.
package icecastxml

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Options controls a conversion.
type Options struct {
	// Name is the file's name, used in warnings and in the output's
	// first comment.
	Name string
	// Hash returns the argon2id hash of a password.
	Hash func(password string) (string, error)
	// FilePrefix, when not empty, lets the conversion write secrets
	// that Skywave keeps in files of their own, such as relay
	// passwords: each becomes a File whose name starts with
	// FilePrefix. Empty leaves such keys out with a warning.
	FilePrefix string
}

// Warning is one thing the conversion could not carry over, or one
// password it found in plain text.
type Warning struct {
	// Line is the line of the input it concerns, or 0 for none.
	Line int
	// Text is a complete sentence.
	Text string
	// Password marks a warning about a password held in plain text.
	Password bool
}

// File is a secret the output's configuration names, to be written
// beside it with mode 0600.
type File struct {
	// Name is the file's name, relative to the output's directory.
	Name string
	// Data is its content.
	Data []byte
}

// Result is a converted configuration.
type Result struct {
	// TOML is the Skywave configuration.
	TOML []byte
	// Warnings lists, in order of line, what needs the reader's
	// attention.
	Warnings []Warning
	// Files lists the secret files TOML names.
	Files []File
	// Invalid is set when Skywave would refuse TOML as it is; the
	// warnings without a line say why.
	Invalid bool
}

// converter holds the state of one conversion.
type converter struct {
	opt      Options
	warnings []Warning
	files    []File
	hashes   map[string]string
	// names holds the file names given out, in lower case.
	names map[string]bool

	server    table
	listeners []*table
	log       table
	admin     table
	tls       []*table
	// base holds the mount settings that Icecast's global settings give
	// every mount; dynamic those of mounts created on the fly, from the
	// <mount type="default"> block.
	base, dynamic table
	mounts        []*mountOut
	byPath        map[string]*mountOut

	listenSeen      bool
	listen          []string
	sslSockets      int
	shoutcastMount  string
	relaysOnDemand  bool
	certificate     string
	certificateLine int
	privateKey      string
	privateKeyLine  int
	masterWarned    bool
	// webroot is the directory that the mounts' audio files are in.
	webroot string
}

// Convert reads data as an icecast.xml and returns the Skywave
// configuration that does what it does, as far as Skywave can. It
// fails only when data is not an Icecast configuration at all.
func Convert(data []byte, opt Options) (*Result, error) {
	if opt.Name == "" {
		opt.Name = "icecast.xml"
	}
	if opt.Hash == nil {
		return nil, errors.New("icecastxml: Options.Hash is required")
	}
	root, err := parse(data)
	if err != nil {
		return nil, err
	}
	if root.name != "icecast" {
		return nil, fmt.Errorf("the root element is <%s>, not <icecast>, so the file is not an Icecast configuration", root.name)
	}
	c := &converter{
		opt: opt, hashes: make(map[string]string), names: make(map[string]bool), byPath: make(map[string]*mountOut),
		server: table{header: "[server]"}, log: table{header: "[log]"}, admin: table{header: "[admin]"},
		base: table{header: "[mount_defaults]"}, dynamic: table{header: "[mount_defaults]"},
	}
	// relays-on-demand is read first, since each <relay> defaults to it,
	// and so is webroot, which the files that mounts name are in.
	for _, e := range root.children {
		switch e.name {
		case "relays-on-demand":
			c.relaysOnDemand = c.flag(&c.server, e)
		case "paths":
			for _, x := range e.children {
				if x.name == "webroot" {
					c.webroot = x.value()
				}
			}
		}
	}
	for _, e := range root.children {
		if e.name == "shoutcast-mount" {
			c.shoutcastMount = e.value()
		}
	}
	for _, e := range root.children {
		c.top(e)
	}
	if c.listenSeen {
		c.server.set("listen", c.listen)
	}
	c.certificates()
	c.fallbackFiles()
	out := c.render()
	valid := c.check(out)
	sortWarnings(c.warnings)
	return &Result{TOML: out, Warnings: c.warnings, Files: c.files, Invalid: !valid}, nil
}

// warn records a warning about line and notes it above t.
func (c *converter) warn(t *table, line int, text string) {
	c.warnings = append(c.warnings, Warning{Line: line, Text: text})
	if t != nil {
		if line > 0 {
			t.note(fmt.Sprintf("From line %d of %s: %s", line, c.opt.Name, text))
		} else {
			t.note(text)
		}
	}
}

// untranslated warns that e has no equivalent, for the reason given.
func (c *converter) untranslated(t *table, e *element, reason string) {
	c.warn(t, e.line, fmt.Sprintf("<%s> was not translated: %s", e.name, reason))
}

// hash returns the hash of the password e holds, and warns that e held
// it in plain text.
func (c *converter) hash(e *element) (string, bool) {
	pw := e.value()
	if pw == "" {
		return "", false
	}
	c.warnings = append(c.warnings, Warning{Line: e.line, Password: true, Text: fmt.Sprintf(
		"<%s> holds a password in plain text. The new configuration holds only its hash, but %s still holds the password: change it, or keep %s where no one else can read it.",
		e.name, c.opt.Name, c.opt.Name)})
	if h, ok := c.hashes[pw]; ok {
		return h, true
	}
	h, err := c.opt.Hash(pw)
	if err != nil {
		c.warn(nil, e.line, fmt.Sprintf("The password of <%s> could not be hashed, so it was left out: %v.", e.name, err))
		return "", false
	}
	c.hashes[pw] = h
	return h, true
}

// flag reports whether e, which holds 1 or 0, holds 1, and warns when it
// holds neither.
func (c *converter) flag(t *table, e *element) bool {
	switch e.value() {
	case "1":
		return true
	case "0", "":
		return false
	}
	c.warn(t, e.line, fmt.Sprintf("<%s> holds %q, which is neither 0 nor 1, so it was taken as 0.", e.name, e.value()))
	return false
}

// number returns the whole number e holds, or warns and reports false.
func (c *converter) number(t *table, e *element) (int, bool) {
	n, err := strconv.Atoi(e.value())
	if err != nil {
		c.warn(t, e.line, fmt.Sprintf("<%s> holds %q, which is not a whole number, so it was left out.", e.name, e.value()))
		return 0, false
	}
	return n, true
}

// maxSeconds is the longest time seconds returns, a year. Icecast takes
// any number, and one too large for a duration would wrap around to a
// short time.
const maxSeconds = 365 * 24 * 60 * 60

// seconds returns the positive number of seconds e holds as a duration,
// at most maxSeconds.
//
// The number is read as 64 bits whatever the size of int, so that a
// large one is not refused on a 32-bit system; one too large even for
// that also becomes a year.
func (c *converter) seconds(t *table, e *element) (time.Duration, bool) {
	n, err := strconv.ParseInt(e.value(), 10, 64)
	if err != nil && (!errors.Is(err, strconv.ErrRange) || n <= 0) {
		c.warn(t, e.line, fmt.Sprintf("<%s> holds %q, which is not a whole number, so it was left out.", e.name, e.value()))
		return 0, false
	}
	if n <= 0 {
		c.warn(t, e.line, fmt.Sprintf("<%s> is %d, but Skywave needs a time greater than zero, so it was left out.", e.name, n))
		return 0, false
	}
	if n > maxSeconds {
		c.warn(t, e.line, fmt.Sprintf("<%s> is %s seconds, longer than a year, so it became a year.", e.name, e.value()))
		n = maxSeconds
	}
	return time.Duration(n) * time.Second, true
}

// within returns n held between lo and hi, warning when it is not.
func (c *converter) within(t *table, e *element, key string, n, lo, hi int) int {
	switch {
	case n < lo:
		c.warn(t, e.line, fmt.Sprintf("<%s> is %d, below the %d that Skywave's %s allows, so it became %d.", e.name, n, lo, key, lo))
		return lo
	case n > hi:
		c.warn(t, e.line, fmt.Sprintf("<%s> is %d, above the %d that Skywave's %s allows, so it became %d.", e.name, n, hi, key, hi))
		return hi
	}
	return n
}

// fileName returns the name of a file about the mount at path, which no
// other file has: paths such as /a/b and /a-b have the same slug, and two
// that differ in case name one file on some systems.
func (c *converter) fileName(prefix, path, suffix string) string {
	base := prefix + slug(path)
	name := base + suffix
	for n := 2; c.names[strings.ToLower(name)]; n++ {
		name = fmt.Sprintf("%s-%d%s", base, n, suffix)
	}
	c.names[strings.ToLower(name)] = true
	return name
}

// slug turns a mount path into a part of a file name, as -live for
// /live.
func slug(path string) string {
	var b strings.Builder
	for _, r := range path {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	return b.String()
}
