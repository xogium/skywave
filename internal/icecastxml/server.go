// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package icecastxml

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/xogium/skywave/internal/config"
)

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
				if perAddress := config.Defaults().Server.MaxListenersPerAddress; n > perAddress {
					c.warn(&c.server, x.line, fmt.Sprintf("<clients> became max_listeners, but Skywave also takes at most %d listeners from one address by default. If listeners come through a reverse proxy, list its addresses in trusted_proxies, or they all count as one address; if many share an address otherwise, raise max_listeners_per_address and max_connections_per_address.", perAddress))
				}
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
			if c.flag(&c.server, x) {
				ssl = true
			}
		case "shoutcast-compat":
			compat = c.flag(&c.server, x)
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
			c.untranslated(&c.server, x, "Skywave serves no web pages from disk; its web admin and public pages are built in.")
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
