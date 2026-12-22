// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"fmt"
	"net"

	"github.com/xogium/skywave/internal/config"
)

// ListenError reports that a configured address could not be bound.
type ListenError struct {
	// Address is the configured address, as written in server.listen.
	Address string
	// Err is the underlying error from the operating system.
	Err error
}

// Error names the address and the reason.
func (e *ListenError) Error() string {
	return fmt.Sprintf("could not listen on %s: %v", e.Address, e.Err)
}

// Unwrap returns the underlying error.
func (e *ListenError) Unwrap() error {
	return e.Err
}

// listen binds every endpoint's address. If one fails, the sockets
// already bound are closed and the error names the address.
func (s *Server) listen(ctx context.Context, endpoints []config.Endpoint) ([]*socket, error) {
	bind := s.bind
	if bind == nil {
		bind = func(address string) (net.Listener, error) {
			var lc net.ListenConfig
			return lc.Listen(ctx, network(address), address)
		}
	}
	sockets := make([]*socket, 0, len(endpoints))
	for _, ep := range endpoints {
		addr := ep.Address
		ln, err := bind(addr)
		if err != nil {
			for _, open := range sockets {
				_ = open.ln.Close() // Nothing was served on it; the bind error is what matters.
			}
			return nil, &ListenError{Address: addr, Err: err}
		}
		sk := &socket{address: addr, ln: ln, done: make(chan struct{})}
		sk.setMode(ep)
		sockets = append(sockets, sk)
	}
	return sockets, nil
}

// network returns the network to bind addr on. An IPv4 or IPv6 literal
// binds only its own family, so that "0.0.0.0:p" and "[::]:p" can be used
// together; without this, Go opens "[::]:p" as a dual-stack socket that
// also claims the IPv4 port. A host name or an empty host uses "tcp",
// which for an empty host means one dual-stack socket.
func network(addr string) string {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return "tcp"
	}
	ip := net.ParseIP(host)
	switch {
	case ip == nil:
		return "tcp"
	case ip.To4() != nil:
		return "tcp4"
	default:
		return "tcp6"
	}
}
