// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/observe/observetest"
)

// testRoutes returns routes with a fixed endpoint at a path that would
// otherwise be a mount's sub-resource, a prefix endpoint under /art and
// a sub-resource named metadata.
func testRoutes() *routes {
	noop := func(http.ResponseWriter, *http.Request) {}
	mountNoop := func(http.ResponseWriter, *http.Request, string, string) {}
	return &routes{
		fixed: map[string]endpoint{
			"/admin/metadata": {method: http.MethodGet, handler: noop},
			"/live/metadata":  {method: http.MethodGet, handler: noop},
		},
		prefix: map[string]mountEndpoint{"art": {methods: []string{http.MethodGet}, pattern: "/art/{mount}/{hash}.jpg", handler: mountNoop}},
		sub:    map[string]mountEndpoint{"metadata": {methods: []string{http.MethodGet}, pattern: "/{mount}/metadata", handler: mountNoop}},
	}
}

func TestRouteMatch(t *testing.T) {
	rt := testRoutes()
	for _, c := range []struct {
		path            string
		kind            routeKind
		mountPath, name string
	}{
		// Fixed endpoints come first, even where a sub-resource would match.
		{"/admin/metadata", routeFixed, "", ""},
		{"/live/metadata", routeFixed, "", ""},
		// Prefix endpoints come before sub-resources.
		{"/art/live/0a1b.jpg", routePrefix, "/live", "0a1b.jpg"},
		{"/art/a/b/0a1b.jpg", routePrefix, "/a/b", "0a1b.jpg"},
		{"/art/live/metadata", routePrefix, "/live", "metadata"},
		// A prefix without a valid mount path and a last segment is no
		// prefix route.
		{"/art", routeMount, "", ""},
		{"/art/", routeMount, "", ""},
		{"/art/0a1b.jpg", routeMount, "", ""},
		{"/art/live/", routeMount, "", ""},
		{"/art/api/0a1b.jpg", routeMount, "", ""},
		// Sub-resources follow a valid mount path.
		{"/other/metadata", routeSubresource, "/other", "metadata"},
		{"/a/b/metadata", routeSubresource, "/a/b", "metadata"},
		{"/metadata", routeMount, "", ""},
		{"/api/x/metadata", routeMount, "", ""},
		{"/a b/metadata", routeMount, "", ""},
		{"/a//metadata", routeMount, "", ""},
		// Everything else is a mount path.
		{"/live", routeMount, "", ""},
		{"/live/", routeMount, "", ""},
		{"/live/other", routeMount, "", ""},
		{"/", routeMount, "", ""},
		{"", routeMount, "", ""},
	} {
		got := rt.match(c.path)
		if got.kind != c.kind || got.mountPath != c.mountPath || got.name != c.name {
			t.Errorf("match(%q) = kind %d, mount %q, name %q; want kind %d, mount %q, name %q",
				c.path, got.kind, got.mountPath, got.name, c.kind, c.mountPath, c.name)
		}
	}
}

// TestRoutesReserved checks that every route the server has starts
// with a first segment that no mount path may start with, or ends with
// a name that no mount path may contain.
func TestRoutesReserved(t *testing.T) {
	s := mustNew(t, testConfig(1), observe.NewLogger(&observetest.Logs{}, observe.Options{}))
	reserved := config.ReservedFirstSegments()
	for path := range s.routes.fixed {
		if path == "/" {
			continue // No mount path can be /.
		}
		first, _, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
		if !slices.Contains(reserved, first) {
			t.Errorf("the endpoint %s starts with /%s, which config.ReservedFirstSegments does not list, so a mount could take its path.", path, first)
		}
	}
	for first := range s.routes.prefix {
		if !slices.Contains(reserved, first) {
			t.Errorf("the prefix endpoints under /%s are not reserved by config.ReservedFirstSegments.", first)
		}
	}
	for name := range s.routes.sub {
		if !slices.Contains(config.ReservedSubresources(), name) {
			t.Errorf("the mount endpoint /{mount}/%s is not reserved by config.ReservedSubresources, so a mount path could contain it.", name)
		}
	}
}

// TestRouterDispatch checks that the router hands each kind of route to
// its handler with the mount path and name, and answers 404 for a path
// that is neither an endpoint nor a mount.
func TestRouterDispatch(t *testing.T) {
	s := mustNew(t, testConfig(1), observe.NewLogger(&observetest.Logs{}, observe.Options{}))
	var got []string
	record := func(kind string) func(http.ResponseWriter, *http.Request, string, string) {
		return func(w http.ResponseWriter, _ *http.Request, mountPath, name string) {
			got = append(got, kind+" "+mountPath+" "+name)
			w.WriteHeader(http.StatusNoContent)
		}
	}
	s.routes.prefix = map[string]mountEndpoint{"art": {methods: []string{http.MethodGet}, pattern: "/art/{mount}/{hash}.jpg", handler: record("art")}}
	s.routes.sub = map[string]mountEndpoint{"metadata": {methods: []string{http.MethodGet}, pattern: "/{mount}/metadata", handler: record("metadata")}}
	router := s.router(context.Background())
	for path, status := range map[string]int{
		"/art/live/0a1b.jpg": http.StatusNoContent,
		"/live/metadata":     http.StatusNoContent,
		"/health":            http.StatusOK,
		"/nothing":           http.StatusNotFound,
	} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil))
		if rec.Code != status {
			t.Errorf("GET %s answered %d, want %d", path, rec.Code, status)
		}
	}
	slices.Sort(got)
	if want := []string{"art /live 0a1b.jpg", "metadata /live metadata"}; !slices.Equal(got, want) {
		t.Errorf("the handlers received %q, want %q", got, want)
	}
}

// FuzzRouteMatch checks that match never panics on a request path and
// that every route it returns holding a mount path holds a valid one,
// with a last segment that has no slash and that rebuilds the path.
func FuzzRouteMatch(f *testing.F) {
	for _, s := range []string{"/", "", "/art", "/art/", "/art/live/0a1b.jpg", "/a/b/metadata", "//metadata", "/./metadata", "/../x", "/art//x", "/live/metadata/", "/\xff/metadata", strings.Repeat("/a", 600) + "/metadata"} {
		f.Add(s)
	}
	rt := testRoutes()
	f.Fuzz(func(t *testing.T, path string) {
		r := rt.match(path)
		switch r.kind {
		case routeMount, routeFixed:
			return
		case routePrefix, routeSubresource:
		default:
			t.Fatalf("match(%q) returned unknown kind %d", path, r.kind)
		}
		if why := config.CheckMountPath(r.mountPath); why != "" {
			t.Fatalf("match(%q) returned mount path %q, which %s", path, r.mountPath, why)
		}
		if r.name == "" || strings.Contains(r.name, "/") {
			t.Fatalf("match(%q) returned last segment %q", path, r.name)
		}
		if !strings.HasSuffix(path, r.mountPath+"/"+r.name) {
			t.Fatalf("match(%q) returned %q and %q, which do not end the path", path, r.mountPath, r.name)
		}
	})
}
