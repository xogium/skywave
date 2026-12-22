// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package setup

import (
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"

	"github.com/xogium/skywave/internal/config"
)

// answers holds what has been answered so far. Its zero value, with a
// source hash, renders as a valid configuration.
type answers struct {
	// hosts are the IP addresses to listen on, and local says that they
	// are this machine's loopback addresses.
	hosts []string
	local bool
	port  int
	// proxied says that a reverse proxy on this machine stands between
	// Skywave and its clients.
	proxied   bool
	certFile  string
	keyFile   string
	tlsPort   int
	publicURL string

	adminUser string
	adminHash string
	stateDir  string

	sourceUser string
	sourceHash string

	mounts []mount
}

// mount is one [[mount]] table.
type mount struct {
	path, name, description, genre string
	fallback, fallbackFile         string
}

// addresses returns hosts with port, in host:port form.
func (a *answers) addresses(port int) []string {
	out := make([]string, len(a.hosts))
	for i, h := range a.hosts {
		out[i] = net.JoinHostPort(h, strconv.Itoa(port))
	}
	return out
}

// document writes a configuration file.
type document struct{ b strings.Builder }

// table starts a table, after comment lines that say what it is for.
func (d *document) table(header string, comments ...string) {
	d.b.WriteString("\n")
	for _, c := range comments {
		d.b.WriteString("# " + c + "\n")
	}
	d.b.WriteString(header + "\n")
}

// key writes one key.
func (d *document) key(name string, v any) {
	d.b.WriteString(name + " = " + config.TOMLValue(v) + "\n")
}

// text writes one key, unless v is empty.
func (d *document) text(name, v string) {
	if v != "" {
		d.key(name, v)
	}
}

// render returns the configuration document that the answers make.
func (a *answers) render() []byte {
	var d document
	d.b.WriteString("# Skywave configuration, made by skywave config.\n" +
		"# docs/configuration.md describes every key. After a change, run\n" +
		"# skywave check, then reload or restart Skywave.\n")

	d.table("[server]")
	if a.port != 0 {
		d.key("listen", a.addresses(a.port))
	}
	d.text("public_url", a.publicURL)
	if a.proxied {
		d.b.WriteString("# The reverse proxy on this machine, whose X-Forwarded-For header gives\n# the address of each client.\n")
		d.key("trusted_proxies", []string{"127.0.0.1", "::1"})
	}
	d.text("state_dir", a.stateDir)

	if a.tlsPort != 0 {
		for _, addr := range a.addresses(a.tlsPort) {
			d.table("[[server.listener]]")
			d.key("address", addr)
			d.key("tls", true)
		}
	}
	if a.certFile != "" {
		d.table("[[tls.certificate]]")
		d.key("certificate_file", a.certFile)
		d.key("key_file", a.keyFile)
	}

	if a.adminUser != "" {
		d.table("[admin]", "The login of the web admin, the JSON API and skywave ctl.")
		d.key("user", a.adminUser)
		d.text("password_hash", a.adminHash)
	}

	d.table("[mount_defaults]", "Settings of every mount, starting with the login that sources use.",
		"To change a password, replace its hash with one that skywave", "hash-password prints.")
	d.text("source_user", a.sourceUser)
	d.key("source_password_hash", a.sourceHash)

	for _, m := range a.mounts {
		d.table("[[mount]]")
		d.key("path", m.path)
		d.text("stream_name", m.name)
		d.text("stream_description", m.description)
		d.text("stream_genre", m.genre)
		d.text("fallback", m.fallback)
		d.text("fallback_file", m.fallbackFile)
	}
	return []byte(d.b.String())
}

// summary describes the answers, one sentence for each line.
func (a *answers) summary() []string {
	lines := []string{"Skywave accepts HTTP on " + strings.Join(a.addresses(a.port), " and ") + "."}
	if a.proxied {
		lines = append(lines, "Listeners reach it through a reverse proxy on this machine.")
	}
	if a.tlsPort != 0 {
		lines = append(lines, fmt.Sprintf("It accepts HTTPS on %s, with the certificate in %s.", strings.Join(a.addresses(a.tlsPort), " and "), a.certFile))
	}
	if a.publicURL != "" {
		lines = append(lines, "Its public URL is "+a.publicURL+".")
	}
	if a.adminUser == "" {
		lines = append(lines, "It has no administrator.")
	} else {
		lines = append(lines, "The administrator's user name is "+a.adminUser+".")
		if a.stateDir == "" {
			lines = append(lines, "Two-step sign-in and passkeys are off.")
		} else {
			lines = append(lines, "Two-step sign-in and passkeys are kept in "+a.stateDir+".")
		}
	}
	lines = append(lines, "Sources log in as "+a.sourceUser+".")
	for _, m := range a.mounts {
		line := "The mount " + m.path
		if m.name != "" {
			line += " is called " + m.name
		} else {
			line += " takes its name from its source"
		}
		switch {
		case m.fallback != "":
			line += ", and plays " + m.fallback + " while it has no source"
		case m.fallbackFile != "":
			line += ", and plays the file " + m.fallbackFile + " while it has no source"
		}
		lines = append(lines, line+".")
	}
	return lines
}

// loopback reports whether host is an address of this machine alone.
func loopback(host string) bool {
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

// adminURL returns an address of the web admin, or an empty string when
// there is no administrator.
func (a *answers) adminURL() string {
	if a.adminUser == "" {
		return ""
	}
	if a.publicURL != "" {
		return strings.TrimRight(a.publicURL, "/") + "/admin/"
	}
	host := "localhost"
	if ip, err := netip.ParseAddr(a.hosts[0]); err == nil && len(a.hosts) == 1 && !ip.IsUnspecified() {
		host = a.hosts[0]
	}
	// The administrator's password should not cross a network in the
	// clear when there is HTTPS. On this machine it crosses none, and the
	// certificate is not for localhost.
	if a.tlsPort != 0 && host != "localhost" && !loopback(host) {
		return "https://" + net.JoinHostPort(host, strconv.Itoa(a.tlsPort)) + "/admin/"
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(a.port)) + "/admin/"
}
