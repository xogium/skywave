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
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/xogium/skywave/internal/config"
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
}

// mountOut is one [[mount]] table of the output.
type mountOut struct {
	path string
	// own holds the keys of [[mount]] that [mount_defaults] lacks;
	// settings the mount settings its <mount> block sets.
	own, settings table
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
		opt: opt, hashes: make(map[string]string), byPath: make(map[string]*mountOut),
		server: table{header: "[server]"}, log: table{header: "[log]"}, admin: table{header: "[admin]"},
		base: table{header: "[mount_defaults]"}, dynamic: table{header: "[mount_defaults]"},
	}
	// relays-on-demand is read first, since each <relay> defaults to it.
	for _, e := range root.children {
		if e.name == "relays-on-demand" {
			c.relaysOnDemand = e.value() == "1"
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
	out := c.render()
	valid := c.check(out)
	sortWarnings(c.warnings)
	return &Result{TOML: out, Warnings: c.warnings, Files: c.files, Invalid: !valid}, nil
}

// certificates adds the [[tls.certificate]] table that the listen-sockets
// using TLS need, from <paths>.
func (c *converter) certificates() {
	if c.sslSockets == 0 {
		if c.certificate != "" {
			c.warn(&c.server, c.certificateLine, "<ssl-certificate> was left out, since no listen-socket uses ssl or tls.")
		}
		if c.privateKey != "" {
			c.warn(&c.server, c.privateKeyLine, "<ssl-private-key> was left out, since no listen-socket uses ssl or tls.")
		}
		return
	}
	if c.certificate == "" {
		c.warn(&c.server, 0, "A listen-socket uses ssl or tls, but <paths> has no <ssl-certificate>; add a [[tls.certificate]] table with the certificate and key files.")
		if c.privateKey != "" {
			c.warn(&c.server, c.privateKeyLine, "<ssl-private-key> was left out, since <paths> has no <ssl-certificate> to go with it.")
		}
		return
	}
	// Icecast's file holds both the certificate and the key, and Skywave
	// reads each from a file that may hold both; RSAS may name the key's
	// file apart.
	key := c.certificate
	if c.privateKey != "" {
		key = c.privateKey
	}
	t := &table{header: "[[tls.certificate]]"}
	t.set("certificate_file", c.certificate)
	t.set("key_file", key)
	c.tls = append(c.tls, t)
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

// number returns the whole number e holds, or warns and reports false.
func (c *converter) number(t *table, e *element) (int, bool) {
	n, err := strconv.Atoi(e.value())
	if err != nil {
		c.warn(t, e.line, fmt.Sprintf("<%s> holds %q, which is not a whole number, so it was left out.", e.name, e.value()))
		return 0, false
	}
	return n, true
}

// seconds returns the positive number of seconds e holds as a duration.
func (c *converter) seconds(t *table, e *element) (time.Duration, bool) {
	n, ok := c.number(t, e)
	if !ok {
		return 0, false
	}
	if n <= 0 {
		c.warn(t, e.line, fmt.Sprintf("<%s> is %d, but Skywave needs a time greater than zero, so it was left out.", e.name, n))
		return 0, false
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

// top translates one child of <icecast>.
func (c *converter) top(e *element) {
	switch e.name {
	case "limits":
		c.limits(e)
	case "authentication":
		c.authentication(e)
	case "listen-socket":
		c.listenSocket(e)
	case "mount":
		c.mount(e)
	case "relay":
		c.relay(e)
	case "paths":
		c.paths(e)
	case "logging":
		c.logging(e)
	case "shoutcast-mount", "relays-on-demand":
		// Read before the rest.
	case "base-url":
		c.baseURL(e)
	case "real-ip-header":
		c.realIPHeader(e)
	case "hls":
		c.untranslated(&c.server, e, hlsReason)
	case "emulation":
		c.untranslated(&c.server, e, emulationReason)
	case "hostname":
		if v := e.value(); v != "" && v != "localhost" {
			c.untranslated(&c.server, e, fmt.Sprintf("Skywave builds no playlists; if listeners reach it at %s, set server.public_url to that address, such as https://%s.", v, v))
		}
	case "location", "admin":
		c.untranslated(&c.server, e, "Skywave's pages do not show it.")
	case "fileserve":
		if e.value() != "0" {
			c.untranslated(&c.server, e, "Skywave serves no static files.")
		}
	case "server-id":
		c.untranslated(&c.server, e, "Skywave always names itself Skywave.")
	case "directory":
		c.untranslated(&c.server, e, "Skywave lists no stations in directories.")
	case "http-headers":
		c.untranslated(&c.server, e, "Skywave adds no headers of the configuration's to its responses.")
	case "security":
		c.untranslated(&c.server, e, "Skywave neither changes its root directory nor its user; run it as an unprivileged user from the start, as docs/installation.md describes.")
	case "master-server", "master-server-port", "master-update-interval", "master-username", "master-password":
		if !c.masterWarned {
			c.masterWarned = true
			c.untranslated(&c.server, e, "Skywave does not relay every mount of another server; give each mount to relay a [[mount]] table with relay_url.")
		}
	default:
		c.untranslated(&c.server, e, "it is not part of Icecast's documented configuration.")
	}
}

// hlsReason and emulationReason say why RSAS's <hls> and <emulation>
// blocks are not translated.
const (
	hlsReason       = "it is RSAS's HLS block, which Skywave does not read. Skywave serves HLS for a mount whose hls is true, with hls_segment, hls_window and hls_part, set in [mount_defaults] or a [[mount]] table; see docs/hls.md."
	emulationReason = "it is an RSAS setting, and Skywave has none like it."
)

// baseURL translates RSAS's <base-url> into server.public_url, when it
// is a URL Skywave accepts there.
func (c *converter) baseURL(e *element) {
	v := e.value()
	u, err := url.Parse(v)
	switch {
	case err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "":
		c.untranslated(&c.server, e, fmt.Sprintf("%q is not an absolute http or https URL, which server.public_url needs.", v))
	case u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "":
		c.untranslated(&c.server, e, fmt.Sprintf("%q holds a user name, a query or a fragment, which server.public_url may not.", v))
	case len(v) > maxPublicURLLen:
		c.untranslated(&c.server, e, fmt.Sprintf("it is longer than the %d bytes server.public_url may hold.", maxPublicURLLen))
	default:
		c.server.setAt("public_url", v, e.line)
	}
}

// maxPublicURLLen is the longest server.public_url Skywave accepts.
const maxPublicURLLen = 512

// realIPHeader reports RSAS's <real-ip-header>, which Skywave has no
// equivalent of.
func (c *converter) realIPHeader(e *element) {
	v := e.value()
	if strings.EqualFold(v, "X-Forwarded-For") {
		c.untranslated(&c.server, e, "Skywave believes X-Forwarded-For only from the addresses and ranges listed in server.trusted_proxies; list your proxy's addresses there.")
		return
	}
	c.untranslated(&c.server, e, fmt.Sprintf("Skywave reads a client's address only from X-Forwarded-For, never from %q, and only from the addresses and ranges listed in server.trusted_proxies; make the proxy send X-Forwarded-For and list its addresses there.", v))
}

// limits translates <limits>.
func (c *converter) limits(e *element) {
	burstOff := false
	for _, x := range e.children {
		switch x.name {
		case "clients":
			if n, ok := c.number(&c.server, x); ok {
				if n < 1 {
					c.warn(&c.server, x.line, fmt.Sprintf("<clients> is %d, but Skywave's server.max_listeners must be at least 1, so it was left out.", n))
					continue
				}
				c.server.set("max_listeners", n)
			}
		case "header-timeout":
			if d, ok := c.seconds(&c.server, x); ok {
				c.server.set("read_header_timeout", d)
			}
		case "source-timeout":
			if d, ok := c.seconds(&c.base, x); ok {
				c.base.set("source_timeout", d)
			}
		case "queue-size":
			if n, ok := c.number(&c.base, x); ok {
				c.base.setAt("buffer_size", c.within(&c.base, x, "buffer_size", n, minBufferSize, maxBufferSize), x.line)
			}
		case "burst-size":
			if n, ok := c.number(&c.base, x); ok {
				c.base.setAt("burst_size", c.within(&c.base, x, "burst_size", n, 0, maxBufferSize), x.line)
			}
		case "burst-on-connect":
			burstOff = x.value() == "0"
		case "sources":
			c.untranslated(&c.server, x, "Skywave limits the mounts sources create with server.max_mounts, and takes a source on every listed mount.")
		case "client-timeout":
			c.untranslated(&c.server, x, "Icecast does not use it.")
		default:
			c.untranslated(&c.server, x, "it is not part of Icecast's documented configuration.")
		}
	}
	if _, set := c.base.get("burst_size"); burstOff && !set {
		c.base.set("burst_size", 0)
	}
}

// authentication translates the global <authentication>.
func (c *converter) authentication(e *element) {
	for _, x := range e.children {
		switch x.name {
		case "source-password":
			if h, ok := c.hash(x); ok {
				c.base.set("source_password_hash", h)
			}
		case "admin-user":
			c.admin.set("user", x.value())
		case "admin-password":
			if h, ok := c.hash(x); ok {
				c.admin.set("password_hash", h)
			}
		case "relay-user", "relay-password":
			c.untranslated(&c.admin, x, "Skywave does not give other servers its list of mounts to relay.")
		default:
			c.untranslated(&c.admin, x, "it is not part of Icecast's documented configuration.")
		}
	}
}

// listenSocket translates one <listen-socket>.
func (c *converter) listenSocket(e *element) {
	c.listenSeen = true
	var port int
	var bind, shoutcastMount string
	var ssl, compat bool
	for _, x := range e.children {
		switch x.name {
		case "port":
			n, ok := c.number(&c.server, x)
			if !ok {
				return
			}
			port = n
		case "bind-address":
			bind = x.value()
		case "ssl", "tls":
			// <tls> is RSAS's name for Icecast's <ssl>.
			if x.value() == "1" {
				ssl = true
			}
		case "shoutcast-compat":
			compat = x.value() == "1"
		case "shoutcast-mount":
			shoutcastMount = x.value()
		default:
			c.untranslated(&c.server, x, "it is not part of Icecast's documented listen-socket.")
		}
	}
	if port < 1 || port > 65535 {
		c.warn(&c.server, e.line, "A listen-socket without a port between 1 and 65535 was left out.")
		return
	}
	addrs := func(p int) []string {
		if bind == "" {
			return []string{net.JoinHostPort("0.0.0.0", strconv.Itoa(p)), net.JoinHostPort("::", strconv.Itoa(p))}
		}
		return []string{net.JoinHostPort(bind, strconv.Itoa(p))}
	}
	switch {
	case compat:
		mount := c.shoutcastMount
		if mount == "" {
			mount = "/stream"
		}
		if ssl {
			c.warn(&c.server, e.line, "A listen-socket with both ssl and shoutcast-compat was translated without TLS, since Shoutcast sources do not use it.")
		}
		c.shoutcast(e, addrs(port), mount)
	case ssl:
		c.sslSockets++
		for _, a := range addrs(port) {
			t := &table{header: "[[server.listener]]"}
			t.set("address", a)
			t.set("tls", true)
			c.listeners = append(c.listeners, t)
		}
	default:
		c.listen = append(c.listen, addrs(port)...)
	}
	if shoutcastMount != "" && !compat {
		if port == 65535 {
			c.warn(&c.server, e.line, "The shoutcast-mount of the listen-socket on port 65535 was left out, since Shoutcast sources would need port 65536.")
			return
		}
		// Icecast takes Shoutcast sources on the next port up.
		c.shoutcast(e, addrs(port+1), shoutcastMount)
	}
}

// shoutcast adds an address taking Shoutcast sources for mount.
func (c *converter) shoutcast(e *element, addrs []string, mount string) {
	if problem := config.CheckMountPath(mount); problem != "" {
		c.warn(&c.server, e.line, fmt.Sprintf("The Shoutcast mount %q was left out, since a Skywave mount path %s.", mount, problem))
		return
	}
	for _, a := range addrs {
		t := &table{header: "[[server.listener]]"}
		t.set("address", a)
		t.set("shoutcast_mount", mount)
		c.listeners = append(c.listeners, t)
	}
}

// paths translates <paths>.
func (c *converter) paths(e *element) {
	for _, x := range e.children {
		switch x.name {
		case "ssl-certificate":
			c.certificate, c.certificateLine = x.value(), x.line
		case "ssl-private-key":
			// RSAS keeps the key in a file of its own.
			c.privateKey, c.privateKeyLine = x.value(), x.line
		case "logdir":
			c.untranslated(&c.log, x, "Skywave writes its log to standard error; see docs/monitoring.md.")
		case "pidfile":
			c.untranslated(&c.server, x, "Skywave writes no PID file; a service manager tracks it, as docs/installation.md describes.")
		case "basedir":
			c.untranslated(&c.server, x, "Skywave does not change its root directory.")
		case "webroot", "adminroot":
			c.untranslated(&c.server, x, "Skywave serves no files from disk; its web admin and public pages are built in.")
		case "allow-ip", "deny-ip":
			c.untranslated(&c.base, x, "list the addresses in listener_allow_from or listener_deny_from instead, which apply to listeners.")
		case "alias":
			c.untranslated(&c.server, x, "Skywave gives each mount one path.")
		case "ssl-allowed-ciphers":
			c.untranslated(&c.server, x, "Skywave uses Go's TLS cipher choices.")
		default:
			c.untranslated(&c.server, x, "it is not part of Icecast's documented paths.")
		}
	}
}

// logging translates <logging>.
func (c *converter) logging(e *element) {
	for _, x := range e.children {
		switch x.name {
		case "loglevel":
			levels := map[string]string{"1": "error", "2": "warn", "3": "info", "4": "debug"}
			if l, ok := levels[x.value()]; ok {
				c.log.set("level", l)
			} else {
				c.warn(&c.log, x.line, fmt.Sprintf("<loglevel> holds %q, which is not 1 to 4, so it was left out.", x.value()))
			}
		case "accesslog", "errorlog", "playlistlog", "logsize", "logarchive":
			c.untranslated(&c.log, x, "Skywave writes one log, to standard error; see docs/monitoring.md.")
		default:
			c.untranslated(&c.log, x, "it is not part of Icecast's documented logging.")
		}
	}
}

// The range of buffer_size that Skywave accepts.
const (
	minBufferSize = 64 << 10
	maxBufferSize = 64 << 20
)

// mountFor returns the [[mount]] of path, made at first use.
func (c *converter) mountFor(path string) *mountOut {
	if m, ok := c.byPath[path]; ok {
		return m
	}
	m := &mountOut{path: path, own: table{header: "[[mount]]"}, settings: table{header: "[[mount]]"}}
	m.own.set("path", path)
	c.byPath[path] = m
	c.mounts = append(c.mounts, m)
	return m
}

// mount translates one <mount>.
func (c *converter) mount(e *element) {
	if e.attrs["type"] == "default" {
		own := &table{header: "[mount_defaults]"}
		c.mountBody(e, own, &c.dynamic, true)
		return
	}
	var name *element
	for _, x := range e.children {
		if x.name == "mount-name" {
			name = x
		}
	}
	if name == nil {
		c.warn(&c.server, e.line, "A <mount> without <mount-name> was left out.")
		return
	}
	if problem := config.CheckMountPath(name.value()); problem != "" {
		c.warn(&c.server, e.line, fmt.Sprintf("The mount %q was left out, since a Skywave mount path %s.", name.value(), problem))
		return
	}
	m := c.mountFor(name.value())
	c.mountBody(e, &m.own, &m.settings, false)
}

// mountBody translates the children of a <mount> into own, the keys only
// [[mount]] has, and settings, the mount settings. For the default
// mount, own's keys are reported instead, since [mount_defaults] lacks
// them.
func (c *converter) mountBody(e *element, own, settings *table, isDefault bool) {
	note := settings
	ownKey := func(x *element, key string, val any) {
		if isDefault {
			c.untranslated(note, x, fmt.Sprintf("Skywave sets %s only in a [[mount]] table, not for mounts that sources create.", key))
			return
		}
		own.set(key, val)
	}
	public := ""
	for _, x := range e.children {
		switch x.name {
		case "mount-name":
			if isDefault {
				c.untranslated(note, x, "a default mount has no name.")
			}
		case "username":
			settings.set("source_user", x.value())
		case "password":
			if h, ok := c.hash(x); ok {
				settings.set("source_password_hash", h)
			}
		case "max-listeners":
			if n, ok := c.number(note, x); ok {
				settings.set("max_listeners", max(n, 0))
				if n == 0 {
					c.warn(note, x.line, "<max-listeners> is 0, which in Skywave means no limit of the mount's own.")
				}
			}
		case "burst-size":
			if n, ok := c.number(note, x); ok {
				settings.setAt("burst_size", c.within(note, x, "burst_size", n, 0, maxBufferSize), x.line)
			}
		case "queue-size":
			if n, ok := c.number(note, x); ok {
				settings.setAt("buffer_size", c.within(note, x, "buffer_size", n, minBufferSize, maxBufferSize), x.line)
			}
		case "hls":
			c.untranslated(note, x, hlsReason)
		case "emulation":
			c.untranslated(note, x, emulationReason)
		case "mp3-metadata-interval":
			if n, ok := c.number(note, x); ok {
				settings.set("icy_metaint", c.within(note, x, "icy_metaint", n, 1024, 65536))
			}
		case "hidden":
			if x.value() == "1" {
				settings.set("public_page", false)
				c.warn(note, x.line, "<hidden> took the mount off the public pages; it still appears in /status-json.xsl and the admin API.")
			}
		case "fallback-mount":
			if problem := config.CheckMountPath(x.value()); problem != "" {
				c.warn(note, x.line, fmt.Sprintf("<fallback-mount> %q was left out, since a Skywave mount path %s.", x.value(), problem))
				continue
			}
			ownKey(x, "fallback", x.value())
		case "fallback-override":
			if x.value() == "0" {
				c.untranslated(note, x, "Skywave always moves listeners back from the fallback when the mount's source returns.")
			}
		case "stream-name":
			ownKey(x, "stream_name", x.value())
		case "stream-description":
			ownKey(x, "stream_description", x.value())
		case "stream-url":
			ownKey(x, "stream_url", x.value())
		case "genre":
			ownKey(x, "stream_genre", x.value())
		case "bitrate":
			if n, ok := c.number(note, x); ok && n > 0 {
				ownKey(x, "stream_bitrate", n)
			}
		case "public":
			switch x.value() {
			case "1":
				public = config.PublicYes
			case "0":
				public = config.PublicNo
			}
		case "no-yp":
			if x.value() == "1" && public == "" {
				public = config.PublicNo
			}
		case "authentication":
			c.listenerAuth(x, settings, note, own)
		case "max-listener-duration":
			c.untranslated(note, x, "Skywave lets listeners stay as long as they play; a listener webhook cannot limit it either.")
		case "dump-file":
			c.untranslated(note, x, "Skywave does not record streams.")
		case "intro":
			c.untranslated(note, x, "Skywave plays no file to new listeners.")
		case "fallback-when-full":
			c.untranslated(note, x, "Skywave refuses listeners over max_listeners rather than moving them.")
		case "charset":
			c.untranslated(note, x, "Skywave reads titles sent to /admin/metadata as UTF-8, or as windows-1252 when they are not valid UTF-8, unless the request names its charset; see docs/admin.md.")
		case "type", "subtype":
			c.untranslated(note, x, "Skywave takes the stream's type from its source.")
		case "http-headers":
			c.untranslated(note, x, "Skywave adds no headers of the configuration's to its responses.")
		case "on-connect", "on-disconnect":
			c.untranslated(note, x, "Skywave runs no programs; an [[event_webhook]] table can report the source connecting and dropping.")
		default:
			c.untranslated(note, x, "it is not part of Icecast's documented mount settings.")
		}
	}
	if public != "" {
		if isDefault {
			c.warn(note, e.line, "The default mount's <public> was left out, since Skywave sets stream_public only in a [[mount]] table.")
		} else {
			own.set("stream_public", public)
		}
	}
}

// listenerAuth translates a mount's <authentication>.
func (c *converter) listenerAuth(e *element, settings, note, own *table) {
	options := make(map[string]*element)
	var order []*element
	for _, x := range e.children {
		if x.name != "option" {
			c.untranslated(note, x, "a mount's authentication holds only <option> elements.")
			continue
		}
		// An option's name and value are attributes; give the element
		// the option's name so warnings name it.
		o := &element{name: x.attrs["name"], text: []byte(x.attrs["value"]), line: x.line}
		options[o.name] = o
		order = append(order, o)
	}
	path := ""
	if p, ok := own.get("path"); ok {
		path, _ = p.(string)
	}
	switch e.attrs["type"] {
	case "htpasswd":
		name := usersFile(path)
		settings.set("listener_users_file", name)
		c.warn(note, e.line, fmt.Sprintf(
			"The mount's listener accounts were not carried over: Skywave cannot read Icecast's password file. listener_users_file names %s, which skywave serve needs before it starts: write one line per account, the user name, a colon and the hash skywave hash-password prints.", name))
		for _, o := range order {
			switch o.name {
			case "filename":
			case "allow_duplicate_users":
				if o.value() == "0" {
					c.untranslated(note, o, "Skywave lets one account play the mount several times at once.")
				}
			default:
				c.untranslated(note, o, "it is not a documented option of htpasswd authentication.")
			}
		}
	case "url":
		c.urlAuth(options, order, settings, note)
	default:
		c.warn(note, e.line, fmt.Sprintf("The mount's authentication of type %q was not translated, so listeners can play the mount without logging in; Skywave offers listener_users_file, listener_url_key_file and listener_webhook_url.", e.attrs["type"]))
	}
}

// urlAuth translates the options of URL authentication.
func (c *converter) urlAuth(options map[string]*element, order []*element, settings, note *table) {
	add := options["listener_add"]
	for _, o := range order {
		switch o.name {
		case "listener_add":
			u, err := url.Parse(o.value())
			switch {
			case err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "":
				c.warn(note, o.line, fmt.Sprintf("listener_add %q is not an http or https URL, so listeners can play the mount without logging in.", o.value()))
				add = nil
			case u.User != nil || u.Fragment != "":
				c.warn(note, o.line, "listener_add holds a user name or a fragment, which listener_webhook_url may not, so listeners can play the mount without logging in; move any token into the URL's query.")
				add = nil
			default:
				settings.set("listener_webhook_url", o.value())
			}
		case "listener_remove":
			if add == nil || o.value() != add.value() {
				c.untranslated(note, o, "Skywave tells the listener_add URL, with action listener_remove, when a listener leaves.")
			}
		case "auth_header":
			v := strings.ToLower(strings.Join(strings.Fields(o.value()), " "))
			if v != "icecast-auth-user: 1" {
				c.untranslated(note, o, "Skywave admits a listener only when the answer has the header icecast-auth-user: 1.")
			}
		case "mount_add", "mount_remove", "stream_auth":
			c.untranslated(note, o, "Skywave asks the webhook about listeners only; an [[event_webhook]] table can report sources connecting and dropping.")
		case "timelimit_header":
			c.untranslated(note, o, "Skywave lets listeners stay as long as they play.")
		case "headers", "header_prefix":
			c.untranslated(note, o, "Skywave sends no request headers of the listener's to the webhook.")
		case "username", "password":
			c.untranslated(note, o, "Skywave sends the webhook no credentials; a token in the URL's query can take their place.")
		default:
			c.untranslated(note, o, "it is not a documented option of URL authentication.")
		}
	}
	if add == nil && options["listener_add"] == nil {
		c.warn(note, 0, "The mount's URL authentication has no listener_add, so listeners can play the mount without asking it.")
	}
}

// relay translates one <relay> into a [[mount]] with relay_url.
func (c *converter) relay(e *element) {
	v := make(map[string]*element)
	for _, x := range e.children {
		v[x.name] = x
	}
	text := func(name string) string {
		if x, ok := v[name]; ok {
			return x.value()
		}
		return ""
	}
	path := text("local-mount")
	if path == "" {
		path = text("mount")
	}
	if problem := config.CheckMountPath(path); problem != "" {
		c.warn(&c.server, e.line, fmt.Sprintf("The relay to %q was left out, since a Skywave mount path %s.", path, problem))
		return
	}
	port := text("port")
	if port == "" {
		port = "80"
	}
	if text("server") == "" {
		c.warn(&c.server, e.line, fmt.Sprintf("The relay to %s was left out, since it has no <server>.", path))
		return
	}
	remote := text("mount")
	if remote == "" {
		remote = "/"
	}
	u := url.URL{Scheme: "http", Host: net.JoinHostPort(text("server"), port), Path: remote}
	if user := text("username"); user != "" {
		u.User = url.User(user)
	}
	m := c.mountFor(path)
	m.own.set("relay_url", u.String())
	note := &m.settings
	if pw, ok := v["password"]; ok && pw.value() != "" {
		c.warnings = append(c.warnings, Warning{Line: pw.line, Password: true, Text: fmt.Sprintf(
			"The relay to %s has its password in plain text in %s; Skywave keeps it in a file of its own, but %s still holds it.", path, c.opt.Name, c.opt.Name)})
		if c.opt.FilePrefix == "" {
			c.warn(note, pw.line, fmt.Sprintf("The relay to %s needs a password, which was left out: write it to a file of its own, readable only by Skywave's user, and name that file in relay_password_file.", path))
		} else {
			name := c.opt.FilePrefix + "-relay" + slug(path) + ".password"
			c.files = append(c.files, File{Name: name, Data: []byte(pw.value() + "\n")})
			m.own.set("relay_password_file", name)
		}
	}
	for _, x := range e.children {
		switch x.name {
		case "server", "port", "mount", "local-mount", "username", "password":
		case "on-demand":
			if x.value() == "1" {
				c.untranslated(note, x, "Skywave relays the stream at all times, not only while it has listeners.")
			}
		case "relay-shoutcast-metadata":
			if x.value() == "0" {
				c.untranslated(note, x, "Skywave always keeps the titles of the stream it relays.")
			}
		default:
			c.untranslated(note, x, "it is not part of Icecast's documented relay settings.")
		}
	}
	if _, set := v["on-demand"]; !set && c.relaysOnDemand {
		c.warn(note, e.line, "<relays-on-demand> was not translated for this relay: Skywave relays the stream at all times, not only while it has listeners.")
	}
}

// usersFile returns the name of the listener accounts file of path.
func usersFile(path string) string { return "listeners" + slug(path) + ".users" }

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
