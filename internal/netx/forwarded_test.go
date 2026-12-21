// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package netx

import (
	"net/netip"
	"testing"
)

func TestForwardedClient(t *testing.T) {
	trusted := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("2001:db8:ffff::/48"), netip.MustParsePrefix("fe80::/64")}
	tests := []struct {
		name, peer string
		xff        []string
		want       string
	}{
		{"untrusted peer ignores the header", "192.0.2.1", []string{"198.51.100.7"}, "192.0.2.1"},
		{"trusted peer, one client", "10.0.0.1", []string{"198.51.100.7"}, "198.51.100.7"},
		{"forged entries left of the client", "10.0.0.1", []string{"203.0.113.9, 198.51.100.7"}, "198.51.100.7"},
		{"a chain of trusted proxies", "10.0.0.1", []string{"198.51.100.7, 10.1.2.3, 10.0.0.2"}, "198.51.100.7"},
		{"several header lines", "10.0.0.1", []string{"203.0.113.9", "198.51.100.7, 10.0.0.2"}, "198.51.100.7"},
		{"client in an earlier line", "10.0.0.1", []string{"198.51.100.7", "10.0.0.2"}, "198.51.100.7"},
		{"no header", "10.0.0.1", nil, "10.0.0.1"},
		{"empty header", "10.0.0.1", []string{""}, "10.0.0.1"},
		{"garbage stops at the last trusted hop", "10.0.0.1", []string{"198.51.100.7, unknown, 10.0.0.2"}, "10.0.0.2"},
		{"garbage right away", "10.0.0.1", []string{"not an address"}, "10.0.0.1"},
		{"every entry trusted", "10.0.0.1", []string{"10.0.0.3, 10.0.0.2"}, "10.0.0.3"},
		{"ports and brackets", "10.0.0.1", []string{"[2001:db8::7]:5000, 10.0.0.2:80"}, "2001:db8::7"},
		{"bracketed IPv6 without a port", "10.0.0.1", []string{"[2001:db8::7]"}, "2001:db8::7"},
		{"mapped IPv4", "::ffff:10.0.0.1", []string{"::ffff:198.51.100.7"}, "198.51.100.7"},
		{"IPv6 proxy", "2001:db8:ffff::1", []string{"198.51.100.7"}, "198.51.100.7"},
		{"zones are refused", "10.0.0.1", []string{"fe80::1%eth0"}, "10.0.0.1"},
		{"link-local proxy with a zone", "fe80::1%eth0", []string{"198.51.100.7"}, "198.51.100.7"},
		{"spaces around entries", "10.0.0.1", []string{"  198.51.100.7 ,10.0.0.2  "}, "198.51.100.7"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ForwardedClient(netip.MustParseAddr(tt.peer), tt.xff, trusted)
			if got != netip.MustParseAddr(tt.want) {
				t.Errorf("got %v, want %s", got, tt.want)
			}
		})
	}
}
