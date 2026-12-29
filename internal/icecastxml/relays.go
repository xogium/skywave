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
	v := byName(e)
	text := func(name string) string { return v[name].textOf() }
	up, problem := upstreamOf(v)
	path := text("local-mount")
	if problem != "" {
		c.warn(&c.server, e.line, fmt.Sprintf("The relay to %q was left out, since %s.", path, problem))
		return
	}
	u := up.url
	if path == "" {
		path = u.Path
	}
	if bad := config.CheckMountPath(path); bad != "" {
		c.warn(&c.server, e.line, fmt.Sprintf("The relay to %q was left out, since a Skywave mount path %s.", path, bad))
		return
	}
	password, passwordLine := "", e.line
	if u.User != nil {
		password, _ = u.User.Password()
		passwordLine = v["url"].line
		u.User = url.User(u.User.Username())
	}
	if user := text("username"); user != "" {
		u.User = url.User(user)
	}
	if pw := text("password"); pw != "" {
		password, passwordLine = pw, v["password"].line
	}
	m := c.mountFor(path)
	m.own.set("relay_url", u.String())
	note := &m.settings
	if ownNetwork(u.Hostname()) {
		c.warn(note, e.line, fmt.Sprintf("The relay to %s receives its stream from %s, an address of this machine or of a private network, which Skywave does not connect to by default: set allow_private_destinations = true in the [server] table, or the relay gets no stream.", path, u.Hostname()))
	}
	if password != "" {
		c.warnings = append(c.warnings, Warning{Line: passwordLine, Password: true, Text: fmt.Sprintf(
			"The relay to %s has its password in plain text in %s; Skywave keeps it in a file of its own, but %s still holds it.", path, c.opt.Name, c.opt.Name)})
		if c.opt.FilePrefix == "" {
			c.warn(note, passwordLine, fmt.Sprintf("The relay to %s needs a password, which was left out: write it to a file of its own, readable only by Skywave's user, and name that file in relay_password_file.", path))
		} else {
			name := c.fileName(c.opt.FilePrefix+"-relay", path, ".password")
			c.files = append(c.files, File{Name: name, Data: []byte(password + "\n")})
			m.own.set("relay_password_file", name)
		}
	}
	for _, x := range up.unused {
		c.untranslated(note, x, fmt.Sprintf("the relay's stream comes from its <%s>.", up.from))
	}
	for _, x := range e.children {
		switch x.name {
		case "url", "master", "server", "port", "mount", "local-mount", "username", "password":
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

// upstream is where a relay gets its stream: its URL, the element that
// gives it, and the elements that say otherwise and are not used.
type upstream struct {
	url    *url.URL
	from   string
	unused []*element
}

// upstreamOf returns where the relay whose children are v gets its stream,
// or why that cannot be told. Icecast names the server, port and mount in
// elements of their own, which RSAS also takes inside a <master>; RSAS
// prefers a <url>, which may be https. The first of <url>, <master> and
// the separate elements counts.
func upstreamOf(v map[string]*element) (up upstream, problem string) {
	flat := []*element{v["server"], v["port"], v["mount"]}
	unused := func(elements ...*element) {
		for _, x := range elements {
			if x != nil {
				up.unused = append(up.unused, x)
			}
		}
	}
	switch {
	case v["url"].textOf() != "":
		up.from = "url"
		unused(append([]*element{v["master"]}, flat...)...)
		u, err := url.Parse(v["url"].value())
		if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" {
			return up, "its <url> is not an absolute http or https URL"
		}
		u.Fragment, u.RawFragment = "", "" // Never part of a request.
		up.url = u
		return up, ""
	case v["master"] != nil:
		up.from = "master"
		unused(flat...)
		for _, x := range v["master"].children {
			if x.name != "server" && x.name != "port" && x.name != "mount" {
				unused(x)
			}
		}
		v = byName(v["master"])
	default:
		up.from = "server"
	}
	server, port, mount := v["server"].textOf(), v["port"].textOf(), v["mount"].textOf()
	if server == "" {
		return up, "it has neither a <url> nor a <server>"
	}
	if port == "" {
		port = "80"
	}
	if mount == "" {
		mount = "/"
	}
	up.url = &url.URL{Scheme: "http", Host: net.JoinHostPort(server, port)}
	up.url.Path, up.url.RawQuery, _ = strings.Cut(mount, "?")
	return up, ""
}

// byName returns the children of e by name, the last of each.
func byName(e *element) map[string]*element {
	v := make(map[string]*element, len(e.children))
	for _, x := range e.children {
		v[x.name] = x
	}
	return v
}

// textOf returns what e holds, or an empty string when there is no e.
func (e *element) textOf() string {
	if e == nil {
		return ""
	}
	return e.value()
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
