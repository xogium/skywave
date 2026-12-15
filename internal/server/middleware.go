// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"runtime/debug"
	"slices"
	"strings"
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

// errNavigated is crossSite's reason for an action that a browser
// loaded as a page or an image.
var errNavigated = errors.New("a browser loaded an action as a page or an image")

// browserNavigated reports whether r, which carries no Sec-Fetch-Site
// that the cross-origin check could judge, bears the marks of a
// browser that loads a page or an image rather than of a client that
// acts: an Upgrade-Insecure-Requests header, which browsers send with
// navigations, an Accept header that asks for a page or an image first,
// or a Referer of another host than r's own and the trusted origins.
// A script's fetch can avoid all three, which is why only HTTPS, where
// browsers send Sec-Fetch-Site, refuses every request of another site.
func (s *Server) browserNavigated(r *http.Request) bool {
	if r.Header.Get("Sec-Fetch-Site") != "" {
		return false
	}
	if r.Header.Get("Upgrade-Insecure-Requests") != "" {
		return true
	}
	accept := strings.TrimSpace(r.Header.Get("Accept"))
	if strings.HasPrefix(accept, "text/html") || strings.HasPrefix(accept, "image/") {
		return true
	}
	ref := r.Header.Get("Referer")
	if ref == "" {
		return false
	}
	u, err := url.Parse(ref)
	if err != nil || u.Host == "" {
		return true
	}
	if strings.EqualFold(u.Host, r.Host) {
		return false
	}
	return !slices.ContainsFunc(*s.originNames.Load(), func(o string) bool {
		return strings.EqualFold(strings.TrimSuffix(o, "/"), u.Scheme+"://"+u.Host)
	})
}

// setTrusted stores cfg's server.trusted_proxies for forwarded, and
// origins, made from its server.trusted_origins, for crossSite.
func (s *Server) setTrusted(cfg *config.Config, origins *http.CrossOriginProtection) {
	trusted := cfg.Server.TrustedPrefixes()
	s.trusted.Store(&trusted)
	s.origins.Store(origins)
	names := slices.Clone(cfg.Server.TrustedOrigins)
	s.originNames.Store(&names)
}

// crossSite answers 403 and reports true when a browser sent r for a
// page of another site than Skywave's own, or than one in
// server.trusted_origins, and r could change something: its method is
// not GET, HEAD or OPTIONS, or acts is set. A browser sends cached Basic
// credentials with such a request, so without this a page anywhere could
// make an administrator's browser act for it. Encoders, scripts and
// skywave ctl send neither Sec-Fetch-Site nor Origin and are let through.
//
// Over plain HTTP, browsers send no Sec-Fetch-Site, and a navigation or
// an image sends no Origin either, so an action that uses GET is also
// refused when it bears the marks of one, as browserNavigated tells.
func (s *Server) crossSite(w http.ResponseWriter, r *http.Request, acts bool) bool {
	check := r
	if acts {
		post := *r
		post.Method = http.MethodPost
		check = &post
	}
	err := s.origins.Load().Check(check)
	if err == nil && acts && s.browserNavigated(r) {
		err = errNavigated
	}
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
		trusted := *s.trusted.Load()
		peer, err := netip.ParseAddrPort(r.RemoteAddr)
		if err != nil {
			next.ServeHTTP(w, r)
			return
		}
		client := peer.Addr().Unmap()
		if len(trusted) > 0 {
			client = netx.ForwardedClient(peer.Addr(), r.Header.Values("X-Forwarded-For"), trusted)
			if client != peer.Addr().Unmap() {
				forwarded := *r
				forwarded.RemoteAddr = netip.AddrPortFrom(client, 0).String()
				r = &forwarded
			}
		}
		if proxied(r) && (client == peer.Addr().Unmap() || contains(trusted, client)) {
			r = r.WithContext(context.WithValue(r.Context(), clientUnknownKey{}, true))
		}
		next.ServeHTTP(w, r)
	})
}

// clientUnknownKey marks, in a request's context, a request whose client
// Skywave cannot tell: one that came through a proxy, as its headers
// say, from an address server.trusted_proxies does not list, or from a
// trusted proxy that named no client outside the trusted proxies. Its
// address is then a proxy's, shared by every client of that proxy, so
// it must not be what grants access, as to the metrics. A proxy that
// adds none of these headers cannot be told from a client of its own
// address.
type clientUnknownKey struct{}

// clientUnknown reports whether r is marked so.
func clientUnknown(r *http.Request) bool {
	unknown, _ := r.Context().Value(clientUnknownKey{}).(bool)
	return unknown
}

// proxied reports whether r carries a header that a proxy adds to name
// the client it forwards for.
func proxied(r *http.Request) bool {
	for _, h := range []string{"X-Forwarded-For", "Forwarded", "X-Real-Ip"} {
		if r.Header.Get(h) != "" {
			return true
		}
	}
	return false
}

// contains reports whether one of prefixes contains addr.
func contains(prefixes []netip.Prefix, addr netip.Addr) bool {
	return slices.ContainsFunc(prefixes, func(p netip.Prefix) bool { return p.Contains(addr) })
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
