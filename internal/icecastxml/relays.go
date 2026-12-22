// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package icecastxml

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strings"

	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/netx"
)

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
	u := url.URL{Scheme: "http", Host: net.JoinHostPort(text("server"), port)}
	u.Path, u.RawQuery, _ = strings.Cut(remote, "?")
	if user := text("username"); user != "" {
		u.User = url.User(user)
	}
	m := c.mountFor(path)
	m.own.set("relay_url", u.String())
	note := &m.settings
	if ownNetwork(text("server")) {
		c.warn(note, e.line, fmt.Sprintf("The relay to %s receives its stream from %s, an address of this machine or of a private network, which Skywave does not connect to by default: set allow_private_destinations = true in the [server] table, or the relay gets no stream.", path, text("server")))
	}
	if pw, ok := v["password"]; ok && pw.value() != "" {
		c.warnings = append(c.warnings, Warning{Line: pw.line, Password: true, Text: fmt.Sprintf(
			"The relay to %s has its password in plain text in %s; Skywave keeps it in a file of its own, but %s still holds it.", path, c.opt.Name, c.opt.Name)})
		if c.opt.FilePrefix == "" {
			c.warn(note, pw.line, fmt.Sprintf("The relay to %s needs a password, which was left out: write it to a file of its own, readable only by Skywave's user, and name that file in relay_password_file.", path))
		} else {
			name := c.fileName(c.opt.FilePrefix+"-relay", path, ".password")
			c.files = append(c.files, File{Name: name, Data: []byte(pw.value() + "\n")})
			m.own.set("relay_password_file", name)
		}
	}
	for _, x := range e.children {
		switch x.name {
		case "server", "port", "mount", "local-mount", "username", "password":
		case "on-demand":
			if c.flag(note, x) {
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

// ownNetwork reports whether host is an address that Skywave connects to
// only with server.allow_private_destinations, or localhost. What any
// other name leads to is known only when the relay connects.
func ownNetwork(host string) bool {
	if strings.EqualFold(strings.TrimSuffix(host, "."), "localhost") {
		return true
	}
	a, err := netip.ParseAddr(strings.Trim(host, "[]"))
	if err != nil {
		return false
	}
	_, private := netx.PrivateKind(a)
	return private
}
