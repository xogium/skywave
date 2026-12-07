// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package netx holds Skywave's connection-level networking: the PROXY
// protocol, TLS certificates and trusted proxies.
package netx

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
)

// The PROXY protocol is specified in HAProxy's proxy-protocol.txt. A
// proxy sends one header at the start of each connection, in version 1
// (a text line) or version 2 (binary), giving the addresses of the
// client's own connection to the proxy.

// MaxProxyHeader is the longest PROXY header Skywave accepts, in bytes.
// Version 1 lines are at most 107 bytes; a version 2 header may carry
// up to 64 KiB of extensions, which proxies use for small values such as
// TLS details, so longer ones are refused rather than buffered.
const MaxProxyHeader = 4096

// ErrProxyIncomplete reports that the data is the start of a PROXY
// header that may still be valid, and more is needed to decide.
var ErrProxyIncomplete = errors.New("the PROXY header is incomplete")

// maxV1 is the longest version 1 line, including its CRLF.
const maxV1 = 107

var (
	v1Prefix = []byte("PROXY ")
	v2Sig    = []byte("\r\n\r\n\x00\r\nQUIT\n")
)

// ProxyHeader is a parsed PROXY header.
type ProxyHeader struct {
	// Version is 1 or 2.
	Version int
	// Source and Destination are the addresses of the client's
	// connection to the proxy. They are the zero AddrPort when the
	// header gives none, as for a version 1 UNKNOWN line, a version 2
	// LOCAL command or an unspecified or UNIX family; the connection's
	// own addresses then apply.
	Source, Destination netip.AddrPort
}

// Proxied reports whether the header gives the client's addresses.
func (h ProxyHeader) Proxied() bool { return h.Source.IsValid() }

// ParseProxyHeader parses the PROXY header at the start of b and returns
// it with its length in bytes. It returns ErrProxyIncomplete when b is
// a valid start of a header but too short to hold all of it, and
// another error when b does not start with a valid header.
func ParseProxyHeader(b []byte) (ProxyHeader, int, error) {
	switch {
	case len(b) == 0:
		return ProxyHeader{}, 0, ErrProxyIncomplete
	case hasPrefix(b, v2Sig):
		if len(b) < len(v2Sig) {
			return ProxyHeader{}, 0, ErrProxyIncomplete
		}
		return parseV2(b)
	case hasPrefix(b, v1Prefix):
		if len(b) < len(v1Prefix) {
			return ProxyHeader{}, 0, ErrProxyIncomplete
		}
		return parseV1(b)
	}
	return ProxyHeader{}, 0, errors.New("the connection does not start with a PROXY header")
}

// hasPrefix reports whether b and prefix agree on their common length,
// so that b may still be the start of prefix.
func hasPrefix(b, prefix []byte) bool {
	n := min(len(b), len(prefix))
	return n > 0 && bytes.Equal(b[:n], prefix[:n])
}

// parseV1 parses a version 1 line at the start of b, which starts with
// v1Prefix.
func parseV1(b []byte) (ProxyHeader, int, error) {
	end := bytes.Index(b[:min(len(b), maxV1)], []byte("\r\n"))
	if end < 0 {
		if len(b) >= maxV1 {
			return ProxyHeader{}, 0, fmt.Errorf("the version 1 PROXY header has no CRLF within its first %d bytes", maxV1)
		}
		if bytes.IndexByte(b, '\n') >= 0 {
			return ProxyHeader{}, 0, errors.New("the version 1 PROXY header contains an LF without a CR before it")
		}
		return ProxyHeader{}, 0, ErrProxyIncomplete
	}
	line := string(b[len(v1Prefix):end])
	if strings.ContainsAny(line, "\r\n") {
		return ProxyHeader{}, 0, errors.New("the version 1 PROXY header contains a CR or LF before its CRLF")
	}
	h := ProxyHeader{Version: 1}
	n := end + 2
	if line == "UNKNOWN" || strings.HasPrefix(line, "UNKNOWN ") {
		// The rest of the line is ignored and the connection's own
		// addresses apply.
		return h, n, nil
	}
	f := strings.Split(line, " ")
	if len(f) != 5 {
		return ProxyHeader{}, 0, fmt.Errorf("the version 1 PROXY header has %d fields after PROXY, want 5", len(f))
	}
	var six bool
	switch f[0] {
	case "TCP4":
	case "TCP6":
		six = true
	default:
		return ProxyHeader{}, 0, fmt.Errorf("the version 1 PROXY header names the protocol %q, which is not TCP4, TCP6 or UNKNOWN", f[0])
	}
	src, err := v1Addr(f[1], six)
	if err != nil {
		return ProxyHeader{}, 0, fmt.Errorf("the version 1 PROXY header's source address %w", err)
	}
	dst, err := v1Addr(f[2], six)
	if err != nil {
		return ProxyHeader{}, 0, fmt.Errorf("the version 1 PROXY header's destination address %w", err)
	}
	sport, err := v1Port(f[3])
	if err != nil {
		return ProxyHeader{}, 0, fmt.Errorf("the version 1 PROXY header's source port %w", err)
	}
	dport, err := v1Port(f[4])
	if err != nil {
		return ProxyHeader{}, 0, fmt.Errorf("the version 1 PROXY header's destination port %w", err)
	}
	h.Source = netip.AddrPortFrom(src, sport)
	h.Destination = netip.AddrPortFrom(dst, dport)
	return h, n, nil
}

// v1Addr parses a version 1 address of the family the protocol names.
func v1Addr(s string, six bool) (netip.Addr, error) {
	if six && strings.ContainsAny(s, ".%") {
		return netip.Addr{}, fmt.Errorf("%q is not an IPv6 address in the form the protocol requires", s)
	}
	if !six && strings.Contains(s, ":") {
		return netip.Addr{}, fmt.Errorf("%q is not an IPv4 address", s)
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, fmt.Errorf("%q is not valid: %w", s, err)
	}
	return a, nil
}

// v1Port parses a version 1 port: decimal, without leading zeros.
func v1Port(s string) (uint16, error) {
	if s == "" || len(s) > 1 && s[0] == '0' || strings.TrimLeft(s, "0123456789") != "" {
		return 0, fmt.Errorf("%q is not a decimal number without leading zeros", s)
	}
	p, err := strconv.ParseUint(s, 10, 16)
	if err != nil {
		return 0, fmt.Errorf("%q is not between 0 and 65535", s)
	}
	return uint16(p), nil
}

// parseV2 parses a version 2 header at the start of b, which starts with
// v2Sig.
func parseV2(b []byte) (ProxyHeader, int, error) {
	if len(b) < 16 {
		return ProxyHeader{}, 0, ErrProxyIncomplete
	}
	verCmd, fam := b[12], b[13]
	if verCmd>>4 != 2 {
		return ProxyHeader{}, 0, fmt.Errorf("the version 2 PROXY header has version %d, want 2", verCmd>>4)
	}
	cmd := verCmd & 0x0f
	if cmd > 1 {
		return ProxyHeader{}, 0, fmt.Errorf("the version 2 PROXY header has command %d, which is neither LOCAL nor PROXY", cmd)
	}
	family, transport := fam>>4, fam&0x0f
	if family > 3 || transport > 2 {
		return ProxyHeader{}, 0, fmt.Errorf("the version 2 PROXY header has the invalid family and transport byte 0x%02x", fam)
	}
	size := int(binary.BigEndian.Uint16(b[14:16]))
	n := 16 + size
	if n > MaxProxyHeader {
		return ProxyHeader{}, 0, fmt.Errorf("the version 2 PROXY header is %d bytes long, more than the %d allowed", n, MaxProxyHeader)
	}
	if len(b) < n {
		return ProxyHeader{}, 0, ErrProxyIncomplete
	}
	h := ProxyHeader{Version: 2}
	if cmd == 0 || transport == 0 {
		// LOCAL, or an unspecified transport: the address block is
		// skipped and the connection's own addresses apply.
		return h, n, nil
	}
	block := b[16:n]
	var alen int
	switch family {
	case 1:
		alen = 4
	case 2:
		alen = 16
	default:
		// AF_UNSPEC or UNIX: there is no IP address to use.
		return h, n, nil
	}
	if len(block) < 2*alen+4 {
		return ProxyHeader{}, 0, fmt.Errorf("the version 2 PROXY header's address block is %d bytes, too short for its family", len(block))
	}
	src, _ := netip.AddrFromSlice(block[:alen])
	dst, _ := netip.AddrFromSlice(block[alen : 2*alen])
	sport := binary.BigEndian.Uint16(block[2*alen:])
	dport := binary.BigEndian.Uint16(block[2*alen+2:])
	h.Source = netip.AddrPortFrom(src, sport)
	h.Destination = netip.AddrPortFrom(dst, dport)
	// Extensions after the addresses are counted in size and skipped.
	return h, n, nil
}
