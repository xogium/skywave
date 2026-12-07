// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package netx

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"
)

// v2 returns a version 2 header with the given command, family byte and
// bytes after the fixed part.
func v2(cmd, fam byte, rest []byte) []byte {
	b := append([]byte(nil), v2Sig...)
	b = append(b, 0x20|cmd, fam, 0, 0)
	binary.BigEndian.PutUint16(b[14:], uint16(len(rest))) //nolint:gosec // Test headers are far below 64 KiB.
	return append(b, rest...)
}

// v4Block is an IPv4 address block from 192.0.2.1:51000 to
// 198.51.100.2:443.
var v4Block = []byte{192, 0, 2, 1, 198, 51, 100, 2, 0xc7, 0x38, 0x01, 0xbb}

// v6Block is an IPv6 address block from [2001:db8::1]:51000 to
// [2001:db8::2]:8443.
var v6Block = func() []byte {
	src, dst := netip.MustParseAddr("2001:db8::1").As16(), netip.MustParseAddr("2001:db8::2").As16()
	b := append(src[:], dst[:]...)
	return append(b, 0xc7, 0x38, 0x20, 0xfb)
}()

func TestParseProxyHeaderValid(t *testing.T) {
	tlv := append(append([]byte(nil), v4Block...), 0x04, 0x00, 0x02, 0, 0) // A NOOP extension.
	tests := []struct {
		name     string
		in       []byte
		version  int
		src, dst string
	}{
		{"v1 TCP4", []byte("PROXY TCP4 192.0.2.1 198.51.100.2 51000 443\r\n"), 1, "192.0.2.1:51000", "198.51.100.2:443"},
		{"v1 TCP6", []byte("PROXY TCP6 2001:db8::1 2001:db8::2 51000 8443\r\n"), 1, "[2001:db8::1]:51000", "[2001:db8::2]:8443"},
		{"v1 port 0", []byte("PROXY TCP4 192.0.2.1 198.51.100.2 0 65535\r\n"), 1, "192.0.2.1:0", "198.51.100.2:65535"},
		{"v1 UNKNOWN", []byte("PROXY UNKNOWN\r\n"), 1, "", ""},
		{"v1 UNKNOWN with fields", []byte("PROXY UNKNOWN ffff:f...f:ffff 1 2 3\r\n"), 1, "", ""},
		{"v2 TCP4", v2(1, 0x11, v4Block), 2, "192.0.2.1:51000", "198.51.100.2:443"},
		{"v2 UDP4", v2(1, 0x12, v4Block), 2, "192.0.2.1:51000", "198.51.100.2:443"},
		{"v2 TCP6", v2(1, 0x21, v6Block), 2, "[2001:db8::1]:51000", "[2001:db8::2]:8443"},
		{"v2 TCP4 with an extension", v2(1, 0x11, tlv), 2, "192.0.2.1:51000", "198.51.100.2:443"},
		{"v2 LOCAL", v2(0, 0x00, nil), 2, "", ""},
		{"v2 LOCAL with addresses", v2(0, 0x11, v4Block), 2, "", ""},
		{"v2 UNSPEC", v2(1, 0x00, nil), 2, "", ""},
		{"v2 UNIX", v2(1, 0x31, make([]byte, 216)), 2, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := append(append([]byte(nil), tt.in...), "GET / HTTP/1.1\r\n"...)
			h, n, err := ParseProxyHeader(in)
			if err != nil {
				t.Fatalf("ParseProxyHeader: %v", err)
			}
			if n != len(tt.in) || h.Version != tt.version {
				t.Errorf("got version %d, length %d; want %d, %d", h.Version, n, tt.version, len(tt.in))
			}
			if got := addrString(h.Source); got != tt.src {
				t.Errorf("source %q, want %q", got, tt.src)
			}
			if got := addrString(h.Destination); got != tt.dst {
				t.Errorf("destination %q, want %q", got, tt.dst)
			}
			if h.Proxied() != (tt.src != "") {
				t.Errorf("Proxied() = %v with source %q", h.Proxied(), tt.src)
			}
			// Every shorter prefix is incomplete, never invalid.
			for i := range len(tt.in) {
				if _, _, err := ParseProxyHeader(tt.in[:i]); !errors.Is(err, ErrProxyIncomplete) {
					t.Fatalf("the first %d bytes: err = %v, want ErrProxyIncomplete", i, err)
				}
			}
		})
	}
}

func addrString(a netip.AddrPort) string {
	if !a.IsValid() {
		return ""
	}
	return a.String()
}

func TestParseProxyHeaderInvalid(t *testing.T) {
	long := v2(1, 0x11, make([]byte, MaxProxyHeader))
	tests := []struct {
		name string
		in   []byte
	}{
		{"HTTP request", []byte("GET / HTTP/1.1\r\n")},
		{"TLS hello", []byte{0x16, 0x03, 0x01, 0x00, 0x05}},
		{"lowercase", []byte("proxy TCP4 192.0.2.1 198.51.100.2 1 2\r\n")},
		{"v1 no CRLF in 107 bytes", []byte("PROXY UNKNOWN " + strings.Repeat("x", 100))},
		{"v1 bare LF", []byte("PROXY TCP4 192.0.2.1 198.51.100.2 1 2\n")},
		{"v1 bare CR", []byte("PROXY TCP4 192.0.2.1\r198.51.100.2 1 2\r\n")},
		{"v1 unknown protocol", []byte("PROXY UDP4 192.0.2.1 198.51.100.2 1 2\r\n")},
		{"v1 missing field", []byte("PROXY TCP4 192.0.2.1 198.51.100.2 1\r\n")},
		{"v1 extra field", []byte("PROXY TCP4 192.0.2.1 198.51.100.2 1 2 3\r\n")},
		{"v1 double space", []byte("PROXY TCP4  192.0.2.1 198.51.100.2 1 2\r\n")},
		{"v1 leading zero address", []byte("PROXY TCP4 192.0.2.01 198.51.100.2 1 2\r\n")},
		{"v1 leading zero port", []byte("PROXY TCP4 192.0.2.1 198.51.100.2 01 2\r\n")},
		{"v1 port too large", []byte("PROXY TCP4 192.0.2.1 198.51.100.2 65536 2\r\n")},
		{"v1 signed port", []byte("PROXY TCP4 192.0.2.1 198.51.100.2 +1 2\r\n")},
		{"v1 IPv6 in TCP4", []byte("PROXY TCP4 2001:db8::1 198.51.100.2 1 2\r\n")},
		{"v1 IPv4 in TCP6", []byte("PROXY TCP6 192.0.2.1 2001:db8::2 1 2\r\n")},
		{"v1 mapped IPv4 in TCP6", []byte("PROXY TCP6 ::ffff:192.0.2.1 2001:db8::2 1 2\r\n")},
		{"v1 zone", []byte("PROXY TCP6 fe80::1%eth0 2001:db8::2 1 2\r\n")},
		{"v2 version 1", append(append([]byte(nil), v2Sig...), 0x11, 0x11, 0, 0)},
		{"v2 command 2", v2(2, 0x11, v4Block)},
		{"v2 family 4", v2(1, 0x41, v4Block)},
		{"v2 transport 3", v2(1, 0x13, v4Block)},
		{"v2 short IPv4 block", v2(1, 0x11, v4Block[:11])},
		{"v2 short IPv6 block", v2(1, 0x21, v6Block[:35])},
		{"v2 too long", long[:16]},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, _, err := ParseProxyHeader(tt.in); err == nil || errors.Is(err, ErrProxyIncomplete) {
				t.Errorf("err = %v, want a refusal", err)
			}
		})
	}
}

func TestReadProxyHeader(t *testing.T) {
	for _, split := range []int{0, 1, 7, 30} {
		client, server := net.Pipe()
		parsed := make(chan struct{})
		go func() {
			msg := []byte("PROXY TCP4 192.0.2.1 198.51.100.2 51000 443\r\nGET / HTTP/1.1\r\n")
			if split > 0 {
				if _, err := client.Write(msg[:split]); err != nil {
					return
				}
				msg = msg[split:]
			}
			if _, err := client.Write(msg); err != nil {
				return
			}
			<-parsed
			_ = client.Close() // The test reads to the end.
		}()
		c, h, err := ReadProxyHeader(server, time.Now().Add(5*time.Second))
		close(parsed)
		if err != nil {
			t.Fatalf("split at %d: %v", split, err)
		}
		if got := c.RemoteAddr().String(); got != "192.0.2.1:51000" || h.Version != 1 {
			t.Errorf("split at %d: remote %s, version %d", split, got, h.Version)
		}
		if got := c.LocalAddr().String(); got != "198.51.100.2:443" {
			t.Errorf("split at %d: local %s", split, got)
		}
		rest, err := io.ReadAll(c)
		if err != nil || string(rest) != "GET / HTTP/1.1\r\n" {
			t.Errorf("split at %d: after the header read %q, %v", split, rest, err)
		}
	}
}

func TestReadProxyHeaderRefusals(t *testing.T) {
	t.Run("not a header", func(t *testing.T) {
		client, server := net.Pipe()
		go func() { _, _ = client.Write([]byte("GET / HTTP/1.1\r\n")) }() // The reader refuses after the first bytes.
		if _, _, err := ReadProxyHeader(server, time.Now().Add(5*time.Second)); err == nil {
			t.Error("a connection without a PROXY header was accepted")
		}
	})
	t.Run("deadline", func(t *testing.T) {
		client, server := net.Pipe()
		defer func() { _ = client.Close() }()                      // Only the deadline matters.
		go func() { _, _ = client.Write([]byte("PROXY TCP4 ")) }() // Never completed.
		start := time.Now()
		_, _, err := ReadProxyHeader(server, start.Add(100*time.Millisecond))
		if err == nil || time.Since(start) > 5*time.Second {
			t.Errorf("an incomplete header: err = %v after %s", err, time.Since(start))
		}
	})
	t.Run("ended early", func(t *testing.T) {
		client, server := net.Pipe()
		go func() {
			if _, err := client.Write(v2(1, 0x11, v4Block)[:20]); err == nil {
				_ = client.Close() // Ends the header early on purpose.
			}
		}()
		if _, _, err := ReadProxyHeader(server, time.Now().Add(5*time.Second)); err == nil {
			t.Error("a connection that ended inside its header was accepted")
		}
	})
}

func TestProxyConnLocalHeaderKeepsAddresses(t *testing.T) {
	client, server := net.Pipe()
	go func() { _, _ = client.Write(v2(0, 0, nil)) }() // The test only reads the header.
	c, _, err := ReadProxyHeader(server, time.Now().Add(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if c.RemoteAddr() != server.RemoteAddr() {
		t.Errorf("a LOCAL header changed the remote address to %v", c.RemoteAddr())
	}
}
