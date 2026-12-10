// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"fmt"
	"net"
	"runtime/debug"
	"strconv"
	"time"

	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/ingest/shoutcast"
	"github.com/xogium/skywave/internal/observe"
)

// setShoutcastAddrs stores the addresses of cfg that have a
// shoutcast_mount.
func (s *Server) setShoutcastAddrs(cfg *config.Config) {
	var eps []config.Endpoint
	for _, ep := range cfg.Server.Endpoints() {
		if ep.ShoutcastMount != "" {
			eps = append(eps, ep)
		}
	}
	s.shoutcastAddrs.Store(&eps)
}

// shoutcastMountFor returns the shoutcast_mount that a Shoutcast title
// update without a stream ID, arriving on the address local, is for.
// Encoders send their titles to the port one below the one they stream
// to, so the Shoutcast address on local's port plus one decides; without
// one, the update is for the only shoutcast_mount there is, if all
// Shoutcast addresses share one.
func (s *Server) shoutcastMountFor(local net.Addr) (string, bool) {
	eps := *s.shoutcastAddrs.Load()
	only := func(eps []config.Endpoint) (string, bool) {
		if len(eps) == 0 {
			return "", false
		}
		for _, ep := range eps[1:] {
			if ep.ShoutcastMount != eps[0].ShoutcastMount {
				return "", false
			}
		}
		return eps[0].ShoutcastMount, true
	}
	if local == nil {
		return only(eps)
	}
	if _, lport, err := net.SplitHostPort(local.String()); err == nil {
		want := ""
		if n, err := strconv.Atoi(lport); err == nil {
			want = strconv.Itoa(n + 1)
		}
		var next []config.Endpoint
		for _, ep := range eps {
			if _, port, err := net.SplitHostPort(ep.Address); err == nil && port == want {
				next = append(next, ep)
			}
		}
		if path, ok := only(next); ok {
			return path, true
		}
	}
	return only(eps)
}

// serveShoutcast serves c, a connection to an address whose
// shoutcast_mount is mountPath, on a goroutine that shutdown waits for
// like a request handler. A panic there is logged and closes only c.
func (s *Server) serveShoutcast(life context.Context, a *acceptor, c net.Conn, mountPath, address string) {
	opt := shoutcast.Options{
		Mount: mountPath, Address: address,
		HeaderTimeout: time.Duration(a.headerTimeout.Load()), MaxHeaderBytes: int(a.maxHeaderBytes.Load()),
	}
	s.handlers.Go(func() {
		defer func() {
			if v := recover(); v != nil {
				_ = c.Close() // The connection is abandoned.
				s.log.Error("The handler of a Shoutcast source panicked; its connection was closed.",
					observe.ID("SW-HTTP-PANIC"), "remote", c.RemoteAddr().String(), "address", address,
					"panic", fmt.Sprint(v), "stack", string(debug.Stack()))
			}
		}()
		s.shoutcast.Serve(life, c, opt)
	})
}
