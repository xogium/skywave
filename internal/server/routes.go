// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"net/http"
	"strings"

	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/ingest/icecast"
	"github.com/xogium/skywave/internal/listener/httpstream"
	"github.com/xogium/skywave/internal/mount"
)

// routeKind says what kind of route a request path names.
type routeKind int

const (
	// routeMount is a mount's stream, or nothing Skywave serves: the
	// path is looked up as a mount path.
	routeMount routeKind = iota
	// routeFixed is one of Skywave's own endpoints at a fixed path.
	routeFixed
	// routePrefix is an endpoint under a reserved first segment,
	// followed by a mount path and a last segment, as in
	// /art/{mount}/{name}.
	routePrefix
	// routeSubresource is an endpoint of a mount, named by the last
	// segment after the mount's path, as in /{mount}/{name}.
	routeSubresource
)

// endpoint is one of Skywave's own endpoints at a fixed path. The
// handler checks the method itself; method names the one it serves,
// for the documentation check.
type endpoint struct {
	method  string
	handler http.HandlerFunc
	// more names further methods it serves, for the documentation
	// check, such as POST for a page that also takes its form.
	more []string
	// acts is set for an endpoint that changes something although its
	// method is GET, as Icecast's /admin actions do, so that a request
	// a page of another site made a browser send is refused there too.
	acts bool
}

// mountEndpoint is an endpoint whose path holds a mount path. The
// handler gets the mount path and the path's last segment, and checks
// the method itself; methods names those it serves, for the
// documentation check.
type mountEndpoint struct {
	methods []string
	// pattern is the path as the documentation writes it, such as
	// /{mount}/metadata.
	pattern string
	handler func(w http.ResponseWriter, r *http.Request, mountPath, name string)
	// serve, when set, is called instead of handler with the server's
	// lifetime context, for endpoints whose work outlives the request.
	serve func(life context.Context, w http.ResponseWriter, r *http.Request, mountPath, name string)
}

// routes decides which handler gets a request from its path alone. It
// is built once and not modified afterwards.
type routes struct {
	// fixed holds endpoints by exact path.
	fixed map[string]endpoint
	// prefix holds endpoints by the first segment of their path, which
	// config.ReservedFirstSegments lists.
	prefix map[string]mountEndpoint
	// sub holds a mount's endpoints by the last segment of their path,
	// which config.ReservedSubresources lists.
	sub map[string]mountEndpoint
}

// route is what a path names: the kind, the endpoint, and for a route
// that holds a mount path, the mount path and the last segment.
type route struct {
	kind      routeKind
	fixed     endpoint
	endpoint  mountEndpoint
	mountPath string
	name      string
}

// match returns the route for path, trying fixed endpoints, prefix
// endpoints, mount sub-resources and finally mount streams, in that
// order. The reserved names keep these apart, so the order matters only
// as a safeguard.
func (rt *routes) match(path string) route {
	if e, ok := rt.fixed[path]; ok {
		return route{kind: routeFixed, fixed: e}
	}
	if len(path) > 1 && path[0] == '/' {
		first, rest, _ := strings.Cut(path[1:], "/")
		if e, ok := rt.prefix[first]; ok {
			if mountPath, name, ok := splitLast("/" + rest); ok {
				return route{kind: routePrefix, endpoint: e, mountPath: mountPath, name: name}
			}
		}
	}
	if mountPath, name, ok := splitLast(path); ok {
		if e, ok := rt.sub[name]; ok {
			return route{kind: routeSubresource, endpoint: e, mountPath: mountPath, name: name}
		}
	}
	return route{kind: routeMount}
}

// splitLast splits path into a valid mount path and its last segment.
func splitLast(path string) (mountPath, name string, ok bool) {
	i := strings.LastIndexByte(path, '/')
	if i <= 0 || i == len(path)-1 {
		return "", "", false
	}
	mountPath, name = path[:i], path[i+1:]
	if config.CheckMountPath(mountPath) != "" {
		return "", "", false
	}
	return mountPath, name, true
}

// patterns returns every route as "METHOD /path", as the documentation
// headings write them, with {mount} for a mount path.
func (rt *routes) patterns() []string {
	var all []string
	for path, e := range rt.fixed {
		all = append(all, e.method+" "+path)
		for _, m := range e.more {
			all = append(all, m+" "+path)
		}
	}
	for _, e := range rt.prefix {
		for _, m := range e.methods {
			all = append(all, m+" "+e.pattern)
		}
	}
	for _, e := range rt.sub {
		for _, m := range e.methods {
			all = append(all, m+" "+e.pattern)
		}
	}
	return all
}

// router returns the handler that sends each request to the handler
// that routes.match picks for its path. life is the server's lifetime
// context, which ends at shutdown.
func (s *Server) router(life context.Context) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt := s.routes.match(r.URL.Path)
		if s.crossSite(w, r, rt.kind == routeFixed && rt.fixed.acts) {
			return
		}
		switch rt.kind {
		case routeFixed:
			rt.fixed.handler(w, r)
		case routePrefix, routeSubresource:
			if rt.endpoint.serve != nil {
				rt.endpoint.serve(life, w, r, rt.mountPath, rt.name)
				return
			}
			rt.endpoint.handler(w, r, rt.mountPath, rt.name)
		default:
			s.serveMount(life, w, r)
		}
	})
}

// serveMount sends a request for a mount path to the source handler or
// the listener handler, by its method, or answers 404 when there is no
// such mount for it.
func (s *Server) serveMount(life context.Context, w http.ResponseWriter, r *http.Request) {
	var m *mount.Mount
	source := icecast.IsSourceMethod(r.Method)
	switch {
	case source:
		m = s.mounts.ForSource(r.URL.Path)
	case httpstream.IsListenerMethod(r.Method):
		m = s.mounts.Lookup(r.URL.Path)
	}
	switch {
	case m == nil:
		notFound(w, r)
	case source:
		s.ingest.Serve(life, w, r, m)
	default:
		s.stream.Serve(life, w, r, m)
	}
}

// serveHLSPlaylist sends a request for a mount's HLS playlist to the
// listener handler, or answers 404 when there is no such mount.
func (s *Server) serveHLSPlaylist(life context.Context, w http.ResponseWriter, r *http.Request, mountPath string) {
	m := s.mounts.Lookup(mountPath)
	if m == nil {
		notFound(w, r)
		return
	}
	s.stream.ServeHLSPlaylist(life, w, r, m)
}

// serveHLSSegment sends a request for one of a mount's HLS segments to
// the listener handler, or answers 404 when there is no such mount.
func (s *Server) serveHLSSegment(w http.ResponseWriter, r *http.Request, mountPath, name string) {
	m := s.mounts.Lookup(mountPath)
	if m == nil {
		notFound(w, r)
		return
	}
	s.stream.ServeHLSSegment(w, r, m, name)
}

// notFound answers requests for paths Skywave does not serve.
func notFound(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte("Not found.\n")) // The client may already be gone; nothing to do.
}
