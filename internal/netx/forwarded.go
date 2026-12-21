// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package netx

import (
	"net/netip"
	"strings"
)

// ForwardedClient returns the client's address for a request that came
// from peer with the X-Forwarded-For header values xff, given the
// trusted proxies. When peer is not trusted, the header could have been
// written by anyone and peer is the client. Otherwise the addresses in
// the header, which each proxy extends on the right, are read from the
// right: trusted proxies are skipped, and the first address that is not
// one is the client. An entry that is not an address stops the walk at
// the last trusted address, since what comes before it cannot be
// believed; so does reaching the left end with every address trusted.
func ForwardedClient(peer netip.Addr, xff []string, trusted []netip.Prefix) netip.Addr {
	peer = peer.Unmap()
	if !Contains(trusted, peer) {
		return peer
	}
	client := peer
	for i := len(xff) - 1; i >= 0; i-- {
		rest := xff[i]
		for rest != "" {
			var entry string
			if j := strings.LastIndexByte(rest, ','); j >= 0 {
				entry, rest = rest[j+1:], rest[:j]
			} else {
				entry, rest = rest, ""
			}
			a, ok := parseForwarded(strings.TrimSpace(entry))
			if !ok {
				return client
			}
			if !Contains(trusted, a) {
				return a
			}
			client = a
		}
	}
	return client
}

// parseForwarded parses one X-Forwarded-For entry: an IP address,
// optionally with a port, an IPv6 address in brackets, with or without
// a port.
func parseForwarded(s string) (netip.Addr, bool) {
	if a, err := netip.ParseAddr(s); err == nil && a.Zone() == "" {
		return a.Unmap(), true
	}
	if ap, err := netip.ParseAddrPort(s); err == nil && ap.Addr().Zone() == "" {
		return ap.Addr().Unmap(), true
	}
	if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		if a, err := netip.ParseAddr(s[1 : len(s)-1]); err == nil && a.Is6() && a.Zone() == "" {
			return a.Unmap(), true
		}
	}
	return netip.Addr{}, false
}

// Contains reports whether a is in one of prefixes. An IPv4 address
// written in IPv6 is the address it maps to, and the zone of a
// link-local one, such as %eth0 in fe80::1%eth0, plays no part: a range
// has none, and netip.Prefix contains no address that has one.
func Contains(prefixes []netip.Prefix, a netip.Addr) bool {
	a = a.Unmap().WithZone("")
	for _, p := range prefixes {
		if p.Contains(a) {
			return true
		}
	}
	return false
}
