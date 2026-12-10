// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"runtime/debug"
	"time"

	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/netx"
	"github.com/xogium/skywave/internal/observe"
)

// track counts next's running handlers in s.handlers.
func (s *Server) track(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.handlers.Add(1)
		defer s.handlers.Done()
		next.ServeHTTP(w, r)
	})
}

// setTrusted stores cfg's server.trusted_proxies for forwarded, and
// origins, made from its server.trusted_origins, for crossSite.
func (s *Server) setTrusted(cfg *config.Config, origins *http.CrossOriginProtection) {
	trusted := cfg.Server.TrustedPrefixes()
	s.trusted.Store(&trusted)
	s.origins.Store(origins)
}

// crossSite answers 403 and reports true when a browser sent r for a
// page of another site than Skywave's own, or than one in
// server.trusted_origins, and r could change something: its method is
// not GET, HEAD or OPTIONS, or acts is set. A browser sends cached Basic
// credentials with such a request, so without this a page anywhere could
// make an administrator's browser act for it. Encoders, scripts and
// skywave ctl send neither Sec-Fetch-Site nor Origin and are let through.
func (s *Server) crossSite(w http.ResponseWriter, r *http.Request, acts bool) bool {
	check := r
	if acts {
		post := *r
		post.Method = http.MethodPost
		check = &post
	}
	err := s.origins.Load().Check(check)
	if err == nil {
		return false
	}
	s.log.Warn("A request was refused because a page of another site made a browser send it.", observe.ID("SW-CROSS-SITE-REFUSED"),
		"remote", r.RemoteAddr, "method", r.Method, "path", r.URL.Path, "origin", r.Header.Get("Origin"), "sec_fetch_site", r.Header.Get("Sec-Fetch-Site"))
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusForbidden)
	_, _ = w.Write([]byte("Skywave refuses requests that a page of another site makes a browser send; list that site's origin in server.trusted_origins to allow it.\n")) // The client may already be gone; nothing to do.
	return true
}

// forwarded replaces a request's RemoteAddr with the client's address
// from X-Forwarded-For when the request came from a trusted proxy, so
// that everything after it sees the client. The proxy does not pass on
// the client's port, so the port is 0.
func (s *Server) forwarded(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if trusted := *s.trusted.Load(); len(trusted) > 0 {
			if peer, err := netip.ParseAddrPort(r.RemoteAddr); err == nil {
				if client := netx.ForwardedClient(peer.Addr(), r.Header.Values("X-Forwarded-For"), trusted); client != peer.Addr().Unmap() {
					forwarded := *r
					forwarded.RemoteAddr = netip.AddrPortFrom(client, 0).String()
					r = &forwarded
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

// nameServer adds the header Server: Skywave to every response of next,
// without a version, which would tell anyone which known bugs the build
// has.
func nameServer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Server", "Skywave")
		next.ServeHTTP(w, r)
	})
}

// closeUnreadBodies marks the answer to every HTTP/1 request with a body
// as closing its connection, until the handler takes the mark off, as
// it does once it has read the body to its end. When the handler
// returns with the mark still on, the connection's read deadline is set
// to now, so that net/http stops reading what is left of the body. Else
// it would read up to 256 KiB more of an unread body, such as that of a
// request refused for its credentials, before sending the answer or
// closing, for as long as the client takes to send it. HTTP/2 does not
// wait for unread bodies, and treats Connection: close as a reason to
// end every stream of the connection.
func (s *Server) closeUnreadBodies(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 1 || r.ContentLength == 0 {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Connection", "close")
		next.ServeHTTP(w, r)
		if w.Header().Get("Connection") != "close" {
			return
		}
		err := http.NewResponseController(w).SetReadDeadline(time.Now())
		if err != nil && !errors.Is(err, http.ErrHijacked) && !errors.Is(err, http.ErrNotSupported) {
			s.log.Debug("The rest of a request body that was not read could not be cut short, so the connection may stay open until it arrives.",
				"remote", r.RemoteAddr, "path", r.URL.Path, "error", err)
		}
	})
}

// recoverPanics logs a panic in next with the request's context and closes
// only that connection.
func (s *Server) recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			if v == http.ErrAbortHandler { //nolint:errorlint // Sentinel value passed to panic, compared as net/http does.
				panic(v)
			}
			s.log.Error("A request handler panicked; its connection was closed.",
				observe.ID("SW-HTTP-PANIC"),
				"remote", r.RemoteAddr, "method", r.Method, "path", r.URL.Path,
				"panic", fmt.Sprint(v), "stack", string(debug.Stack()))
			// ErrAbortHandler makes net/http close the connection
			// without logging the panic a second time.
			panic(http.ErrAbortHandler)
		}()
		next.ServeHTTP(w, r)
	})
}
