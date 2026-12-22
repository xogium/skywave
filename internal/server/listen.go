// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"fmt"
	"net"
	"slices"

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

// applyEndpoints makes the bound sockets match endpoints, which all have
// one: each serves its new connections as its endpoint says, and those
// no longer listed stop listening. It returns the addresses of these.
func (r *running) applyEndpoints(s *Server, endpoints []config.Endpoint) (removed []string) {
	index := func(address string) int {
		return slices.IndexFunc(endpoints, func(ep config.Endpoint) bool { return ep.Address == address })
	}
	keep := r.sockets[:0]
	for _, sk := range r.sockets {
		if i := index(sk.address); i >= 0 {
			s.logMode(sk.setMode(endpoints[i]), endpoints[i])
			keep = append(keep, sk)
			continue
		}
		_ = sk.ln.Close() // Stops accepting; open connections stay.
		<-sk.done
		s.log.Info("Stopped listening on an address removed from the configuration; its open connections stay.", "address", sk.ln.Addr().String())
		removed = append(removed, sk.address)
	}
	clear(r.sockets[len(keep):])
	r.sockets = keep
	// Keep the sockets in the order of the configuration.
	slices.SortStableFunc(r.sockets, func(a, b *socket) int { return index(a.address) - index(b.address) })
	r.publishSockets()
	s.checkFileLimit(len(r.sockets))
	r.acceptor.limits.maxOpen.Store(connectionCap(len(r.sockets)))
	return removed
}

// logMode logs how the address of ep, whose socket served its
// connections in mode old, serves new ones from now on.
func (s *Server) logMode(old socketMode, ep config.Endpoint) {
	if proxy := ep.ProxyProtocol; old.proxy != proxy {
		if proxy {
			s.log.Info("The listener now expects a PROXY header on every new connection.", "address", ep.Address)
		} else {
			s.log.Info("The listener no longer expects PROXY headers on new connections.", "address", ep.Address)
		}
	}
	if secure := ep.TLS; old.tls != secure {
		if secure {
			s.log.Info("The listener now accepts only TLS on new connections.", "address", ep.Address)
		} else {
			s.log.Info("The listener now accepts plain connections instead of TLS on new connections.", "address", ep.Address)
		}
	}
	if h2 := ep.HTTP2; old.http2 != h2 {
		if h2 {
			s.log.Info("The listener now offers HTTP/2 to new TLS connections.", "address", ep.Address)
		} else {
			s.log.Info("The listener no longer offers HTTP/2 to new TLS connections.", "address", ep.Address)
		}
	}
	if sc := ep.ShoutcastMount; old.shoutcast != sc {
		switch {
		case sc == "":
			s.log.Info("The listener now serves HTTP instead of Shoutcast sources on new connections.", "address", ep.Address)
		case old.shoutcast == "":
			s.log.Info("The listener now accepts only Shoutcast sources on new connections.", "address", ep.Address, "shoutcast_mount", sc)
		default:
			s.log.Info("The listener's Shoutcast sources now stream to another mount on new connections.", "address", ep.Address, "shoutcast_mount", sc)
		}
	}
}
