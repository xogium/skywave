// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package netx

import (
	"errors"
	"net/netip"
	"strings"
	"testing"
)

// FuzzParseProxyHeader checks that ParseProxyHeader never panics, that a
// header it accepts lies within the data and the size limit and parses
// the same on its own, and that it calls data incomplete only when it is
// short enough to be the start of a header.
func FuzzParseProxyHeader(f *testing.F) {
	f.Add([]byte("PROXY TCP4 192.0.2.1 198.51.100.2 51000 443\r\nGET /"))
	f.Add([]byte("PROXY TCP6 2001:db8::1 2001:db8::2 51000 8443\r\n"))
	f.Add([]byte("PROXY UNKNOWN\r\n"))
	f.Add([]byte("PROXY TCP4 192.0.2.01 198.51.100.2 1 2\r\n"))
	f.Add(v2(1, 0x11, v4Block))
	f.Add(v2(1, 0x21, v6Block))
	f.Add(v2(0, 0x00, nil))
	f.Add(v2(1, 0x31, make([]byte, 216)))
	f.Add(v2(1, 0x11, append(append([]byte(nil), v4Block...), 0x04, 0x00, 0x01, 0)))
	f.Add([]byte("GET / HTTP/1.1\r\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		h, n, err := ParseProxyHeader(data)
		if errors.Is(err, ErrProxyIncomplete) {
			if len(data) >= MaxProxyHeader {
				t.Fatalf("%d bytes called incomplete, more than the %d-byte limit", len(data), MaxProxyHeader)
			}
			return
		}
		if err != nil {
			return
		}
		if n <= 0 || n > len(data) || n > MaxProxyHeader {
			t.Fatalf("accepted a header of %d bytes from %d bytes of data", n, len(data))
		}
		if h.Version != 1 && h.Version != 2 {
			t.Fatalf("accepted version %d", h.Version)
		}
		if h.Source.IsValid() != h.Destination.IsValid() {
			t.Fatalf("source %v and destination %v disagree", h.Source, h.Destination)
		}
		h2, n2, err := ParseProxyHeader(data[:n])
		if err != nil || h2 != h || n2 != n {
			t.Fatalf("the header alone parsed as %+v, %d, %v; with what follows as %+v, %d", h2, n2, err, h, n)
		}
	})
}

// FuzzForwardedClient checks that ForwardedClient never panics, returns
// the peer when the peer is not trusted, and otherwise returns the peer
// or an address written in the header.
func FuzzForwardedClient(f *testing.F) {
	f.Add("198.51.100.7, 10.0.0.2", true)
	f.Add("[2001:db8::7]:5000, 10.0.0.2:80", true)
	f.Add("unknown, , 10.0.0.2", true)
	f.Add("198.51.100.7", false)
	trusted := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	f.Fuzz(func(t *testing.T, header string, fromProxy bool) {
		peer := netip.MustParseAddr("192.0.2.1")
		if fromProxy {
			peer = netip.MustParseAddr("10.0.0.1")
		}
		got := ForwardedClient(peer, strings.Split(header, "\n"), trusted)
		if !fromProxy && got != peer {
			t.Fatalf("an untrusted peer's header gave %v", got)
		}
		if got != peer && !strings.Contains(header, strings.TrimPrefix(got.String(), "::ffff:")) {
			// The address must come from the header, in some written form.
			if _, ok := parseForwarded(got.String()); !ok {
				t.Fatalf("returned %v, which is neither the peer nor an address", got)
			}
		}
	})
}
