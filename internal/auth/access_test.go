// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package auth

import (
	"net/netip"
	"testing"
)

func TestAccessAllowsAddr(t *testing.T) {
	p := func(ss ...string) []netip.Prefix {
		out := make([]netip.Prefix, 0, len(ss))
		for _, s := range ss {
			out = append(out, netip.MustParsePrefix(s))
		}
		return out
	}
	cases := []struct {
		name        string
		allow, deny []netip.Prefix
		addr        string
		want        bool
	}{
		{"no lists", nil, nil, "192.0.2.1", true},
		{"no lists, unknown address", nil, nil, "", true},
		{"in the allow list", p("192.0.2.0/24"), nil, "192.0.2.1", true},
		{"outside the allow list", p("192.0.2.0/24"), nil, "198.51.100.1", false},
		{"denied", nil, p("192.0.2.0/24"), "192.0.2.1", false},
		{"not denied", nil, p("192.0.2.0/24"), "198.51.100.1", true},
		{"denied wins over allowed", p("192.0.2.0/24"), p("192.0.2.128/25"), "192.0.2.200", false},
		{"allowed and not denied", p("192.0.2.0/24"), p("192.0.2.128/25"), "192.0.2.5", true},
		{"IPv4-mapped address", p("192.0.2.0/24"), nil, "::ffff:192.0.2.1", true},
		{"IPv6", p("2001:db8::/32"), nil, "2001:db8::1", true},
		{"link-local address with a zone, denied", nil, p("fe80::/10"), "fe80::1%eth0", false},
		{"link-local address with a zone, all denied", nil, p("::/0"), "fe80::1%eth0", false},
		{"link-local address with a zone, allowed", p("fe80::/10"), nil, "fe80::1%eth0", true},
		{"unknown address with a list", nil, p("192.0.2.0/24"), "", false},
	}
	for _, c := range cases {
		var addr netip.Addr
		if c.addr != "" {
			addr = netip.MustParseAddr(c.addr)
		}
		if got := NewAccess(c.allow, c.deny, Methods{}).AllowsAddr(addr); got != c.want {
			t.Errorf("%s: AllowsAddr(%q) = %v, want %v", c.name, c.addr, got, c.want)
		}
	}
	var zero Access
	if !zero.AllowsAddr(netip.MustParseAddr("192.0.2.1")) {
		t.Error("the zero Access refused an address")
	}
}
