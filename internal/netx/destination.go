// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package netx

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"sync/atomic"
	"syscall"
)

// thisNetwork is 0.0.0.0/8, whose addresses other than 0.0.0.0 itself
// some systems also take for this host.
var thisNetwork = netip.MustParsePrefix("0.0.0.0/8")

// PrivateKind returns the kind of a, such as "loopback", and true when a
// is an address that Skywave does not connect to without
// server.allow_private_destinations: loopback, private, link-local,
// unique local, multicast or unspecified. It returns false for any other
// address. An IPv4 address written in IPv6, such as ::ffff:127.0.0.1,
// is judged as the IPv4 address it maps to.
func PrivateKind(a netip.Addr) (string, bool) {
	a = a.Unmap()
	switch {
	case a.IsUnspecified() || a.Is4() && thisNetwork.Contains(a):
		return "unspecified", true
	case a.IsLoopback():
		return "loopback", true
	case a.IsLinkLocalUnicast():
		return "link-local", true
	case a.IsMulticast():
		return "multicast", true
	case a.IsPrivate() && a.Is6():
		return "unique local", true
	case a.IsPrivate():
		return "private", true
	}
	return "", false
}

// DestinationError is a connection that Destinations refused because
// of the address it would reach.
type DestinationError struct {
	// Address is the address as the dialer gave it, after the host
	// name was resolved.
	Address string
	// Addr is Address's IP address, invalid when it could not be read.
	Addr netip.Addr
	// Kind is what PrivateKind says of Addr.
	Kind string
}

func (e *DestinationError) Error() string {
	if !e.Addr.IsValid() {
		return fmt.Sprintf("the address %.100q could not be read as an IP address and port, so Skywave did not connect to it", e.Address)
	}
	article := "a"
	if e.Kind == "unspecified" {
		article = "an"
	}
	return fmt.Sprintf("%s is %s %s address, which Skywave does not connect to unless server.allow_private_destinations is true", e.Addr, article, e.Kind)
}

// DestinationRefused marks e as a connection refused for the address it
// would reach, for packages that cannot import this one.
func (e *DestinationError) DestinationRefused() {}

// Destinations decides which addresses outgoing connections, such as
// relays' and event webhooks', may reach. It checks each address a
// connection is about to be made to, after its host name was resolved,
// so a redirect or a name that resolves to another address the next time
// is checked as well. The zero value refuses private addresses; it is
// safe for concurrent use.
type Destinations struct {
	allowPrivate atomic.Bool
}

// SetAllowPrivate sets whether private addresses, as PrivateKind tells
// them, are allowed, as server.allow_private_destinations does.
func (d *Destinations) SetAllowPrivate(allow bool) { d.allowPrivate.Store(allow) }

// Check returns a *DestinationError when a connection to address, an IP
// address and port as a net.Dialer's Control function receives it, is
// refused. An address that cannot be read is refused too.
func (d *Destinations) Check(address string) error {
	if d.allowPrivate.Load() {
		return nil
	}
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return &DestinationError{Address: address}
	}
	if kind, private := PrivateKind(ap.Addr()); private {
		return &DestinationError{Address: address, Addr: ap.Addr().WithZone(""), Kind: kind}
	}
	return nil
}

// control is a net.Dialer's Control function that runs Check.
func (d *Destinations) control(_, address string, _ syscall.RawConn) error {
	return d.Check(address)
}

// DialContext connects to address on network as a net.Dialer does, and
// refuses an address that Check refuses. Its error then wraps a
// *DestinationError.
func (d *Destinations) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	dialer := net.Dialer{Control: d.control}
	return dialer.DialContext(ctx, network, address)
}
