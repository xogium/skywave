// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package netx

import (
	"errors"
	"net"
	"net/netip"
	"strings"
	"testing"
)

func TestPrivateKind(t *testing.T) {
	for _, tt := range []struct {
		addr string
		kind string
	}{
		{"127.0.0.1", "loopback"},
		{"127.255.0.9", "loopback"},
		{"::1", "loopback"},
		{"::ffff:127.0.0.1", "loopback"},
		{"10.1.2.3", "private"},
		{"172.16.0.1", "private"},
		{"172.31.255.254", "private"},
		{"192.168.1.1", "private"},
		{"::ffff:10.0.0.1", "private"},
		{"::ffff:192.168.0.1", "private"},
		{"169.254.169.254", "link-local"},
		{"::ffff:169.254.169.254", "link-local"},
		{"fe80::1", "link-local"},
		{"fc00::1", "unique local"},
		{"fd12:3456::1", "unique local"},
		{"224.0.0.1", "multicast"},
		{"239.255.255.250", "multicast"},
		{"ff02::1", "multicast"},
		{"ff0e::1", "multicast"},
		{"::ffff:224.0.0.1", "multicast"},
		{"0.0.0.0", "unspecified"},
		{"0.1.2.3", "unspecified"},
		{"::", "unspecified"},
		{"::ffff:0.0.0.0", "unspecified"},
		{"192.0.2.10", ""},
		{"198.51.100.7", ""},
		{"203.0.113.1", ""},
		{"172.32.0.1", ""},
		{"2001:db8::1", ""},
		{"::ffff:192.0.2.10", ""},
	} {
		kind, private := PrivateKind(netip.MustParseAddr(tt.addr))
		if kind != tt.kind || private != (tt.kind != "") {
			t.Errorf("PrivateKind(%s) = %q, %v, want %q", tt.addr, kind, private, tt.kind)
		}
	}
}

func TestDestinationsCheck(t *testing.T) {
	var d Destinations
	for _, address := range []string{"127.0.0.1:80", "[::1]:443", "[::ffff:10.0.0.1]:8000", "[fe80::1%eth0]:80", "not an address"} {
		err := d.Check(address)
		var derr *DestinationError
		if !errors.As(err, &derr) {
			t.Errorf("Check(%q) = %v, want a refusal", address, err)
		}
	}
	if err := d.Check("[fe80::1%eth0]:80"); err == nil || strings.Contains(err.Error(), "eth0") || !strings.Contains(err.Error(), "fe80::1 is a link-local address") {
		t.Errorf("a link-local address with a zone: %v", err)
	}
	if err := d.Check("127.0.0.1:80"); err == nil || !strings.Contains(err.Error(), "server.allow_private_destinations") {
		t.Errorf("the refusal does not name the setting: %v", err)
	}
	if err := d.Check("0.0.0.0:80"); err == nil || !strings.Contains(err.Error(), "an unspecified address") {
		t.Errorf("an unspecified address: %v", err)
	}
	for _, address := range []string{"192.0.2.10:80", "[2001:db8::1]:443"} {
		if err := d.Check(address); err != nil {
			t.Errorf("Check(%q) refused a public address: %v", address, err)
		}
	}
	d.SetAllowPrivate(true)
	if err := d.Check("127.0.0.1:80"); err != nil {
		t.Errorf("with private destinations allowed, Check refused: %v", err)
	}
	d.SetAllowPrivate(false)
	if err := d.Check("127.0.0.1:80"); err == nil {
		t.Error("private destinations stayed allowed after they were turned off")
	}
}

// TestDestinationsDial checks that DialContext refuses the address that
// a host name resolves to, before connecting, and connects once private
// destinations are allowed.
func TestDestinationsDial(t *testing.T) {
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close() //nolint:errcheck // Test cleanup.
	accepted := make(chan struct{}, 1)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepted <- struct{}{}
			_ = c.Close() // Test server; nothing to report.
		}
	}()
	_, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	var d Destinations
	for _, host := range []string{"127.0.0.1", "localhost"} {
		c, err := d.DialContext(t.Context(), "tcp", net.JoinHostPort(host, port))
		var derr *DestinationError
		if !errors.As(err, &derr) {
			if c != nil {
				_ = c.Close() // Connected by mistake; the error says so.
			}
			t.Fatalf("dialing %s: %v, want a refusal", host, err)
		}
	}
	select {
	case <-accepted:
		t.Fatal("a refused connection reached the listener")
	default:
	}
	d.SetAllowPrivate(true)
	c, err := d.DialContext(t.Context(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("with private destinations allowed: %v", err)
	}
	_ = c.Close() // Test connection.
}
