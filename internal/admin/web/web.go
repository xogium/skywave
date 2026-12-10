// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package web serves the web admin under /admin/: HTML pages that sign
// an administrator, or a mount's source user, in with a form and show
// the server, its mounts, their sources and listeners. The pages are
// plain HTML and CSS that work without JavaScript, and build on the
// service layer of package api.
package web

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/xogium/skywave/internal/admin/api"
	"github.com/xogium/skywave/internal/observe"
)

// Paths of the web admin's pages.
const (
	// RootPath redirects to IndexPath.
	RootPath      = "/admin"
	IndexPath     = "/admin/"
	MountPagePath = "/admin/mount"
	SignInPath    = "/admin/sign-in"
	SignOutPath   = "/admin/sign-out"
	StylePath     = "/admin/skywave.css"
)

// cookieName is the name of the cookie that carries a session token.
const cookieName = "skywave-session"

// maxSignInForm is the largest sign-in form body accepted.
const maxSignInForm = 16 << 10

//go:embed templates/*.html
var templateFiles embed.FS

//go:embed static/skywave.css
var style []byte

// styleVersion identifies the stylesheet's content, so that pages can
// link it with a query that changes whenever it does and browsers may
// cache it for long.
var styleVersion = func() string {
	sum := sha256.Sum256(style)
	return hex.EncodeToString(sum[:6])
}()

// pages holds a template per page, each with the shared layout.
var pages = func() map[string]*template.Template {
	out := make(map[string]*template.Template)
	for _, name := range []string{"overview", "mount", "signin", "problem"} {
		out[name] = template.Must(template.New("layout.html").Funcs(funcs).ParseFS(templateFiles, "templates/layout.html", "templates/"+name+".html"))
	}
	return out
}()

// Options configures a Handler.
type Options struct {
	// Service is the service layer the pages describe and sign in with.
	Service *api.Service
	// Log receives sign-ins and sign-outs.
	Log *slog.Logger
	// Now returns the time; time.Now when nil. Tests replace it.
	Now func() time.Time
}

// Handler serves the web admin.
type Handler struct {
	svc      *api.Service
	log      *slog.Logger
	now      func() time.Time
	sessions *sessions
}

// New returns a Handler.
func New(opt Options) *Handler {
	if opt.Now == nil {
		opt.Now = time.Now
	}
	return &Handler{svc: opt.Service, log: opt.Log, now: opt.Now, sessions: newSessions(opt.Now)}
}

// view is what the layout shows around a page's content.
type view struct {
	// Title is the page's title and first heading.
	Title string
	// Who is the signed-in identity, or nil on the sign-in page.
	Who *api.Identity
	// Here is the path of the navigation link to mark as the current
	// page, or empty.
	Here string
	// Version is the running binary's version, shown once signed in.
	Version string
	// Data is the page's own content.
	Data any
}

// StyleURL returns the address of the stylesheet, with its version.
func (view) StyleURL() string { return StylePath + "?v=" + styleVersion }

// setPageHeaders sets the headers of every HTML page: no caching, no
// framing, no scripts, and no referrer sent to other sites.
func setPageHeaders(h http.Header) {
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; img-src 'self' https:; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
}

// render answers with status and the page name showing v. The page is
// built in full before anything is sent, so a template error never
// leaves half a page.
func (h *Handler) render(w http.ResponseWriter, r *http.Request, status int, name string, v view) {
	if v.Who != nil {
		v.Version = h.svc.Version()
	}
	var buf bytes.Buffer
	if err := pages[name].Execute(&buf, v); err != nil {
		h.log.Error("A web admin page could not be built.", observe.ID("SW-WEB-PAGE-FAILED"), "page", name, "path", r.URL.Path, "error", err)
		http.Error(w, "The page could not be built; the server's log says why.", http.StatusInternalServerError)
		return
	}
	setPageHeaders(w.Header())
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write(buf.Bytes()) // The client may already be gone; nothing to do.
	}
}

// problem answers with status and a page that says message.
func (h *Handler) problem(w http.ResponseWriter, r *http.Request, who *api.Identity, status int, title, message string) {
	h.render(w, r, status, "problem", view{Title: title, Who: who, Data: message})
}

// allow answers 405 and reports false unless r uses one of methods.
func (h *Handler) allow(w http.ResponseWriter, r *http.Request, methods ...string) bool {
	if slices.Contains(methods, r.Method) {
		return true
	}
	w.Header().Set("Allow", strings.Join(methods, ", "))
	http.Error(w, fmt.Sprintf("%s accepts only %s.", r.URL.Path, strings.Join(methods, " and ")), http.StatusMethodNotAllowed)
	return false
}

// identity returns who r's session cookie signs in, and the token, or
// reports false when r has no open session. A session whose credentials
// a reload changed is ended here.
func (h *Handler) identity(r *http.Request) (api.Identity, string, bool) {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return api.Identity{}, "", false
	}
	who, ok := h.sessions.get(c.Value)
	if !ok {
		return api.Identity{}, "", false
	}
	if !h.svc.Current(who) {
		h.sessions.end(c.Value)
		h.log.Info("A web admin session was ended because the credentials it was opened with changed or its mount is gone.", logWho(who, r)...)
		return api.Identity{}, "", false
	}
	return who, c.Value, true
}

// signedIn returns who r's session signs in, or redirects to the
// sign-in page, which returns to r's page afterwards, and reports false.
func (h *Handler) signedIn(w http.ResponseWriter, r *http.Request) (api.Identity, bool) {
	who, _, ok := h.identity(r)
	if ok {
		return who, true
	}
	target := SignInPath
	if next := r.URL.RequestURI(); next != IndexPath {
		target += "?next=" + url.QueryEscape(next)
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
	return api.Identity{}, false
}

// ServeRoot answers GET /admin by redirecting to /admin/.
func (h *Handler) ServeRoot(w http.ResponseWriter, r *http.Request) {
	if !h.allow(w, r, http.MethodGet, http.MethodHead) {
		return
	}
	http.Redirect(w, r, IndexPath, http.StatusMovedPermanently)
}

// ServeStyle answers GET /admin/skywave.css with the pages' stylesheet.
// A request whose v query names the current version may cache it for a
// year, since a new stylesheet comes with a new version.
func (h *Handler) ServeStyle(w http.ResponseWriter, r *http.Request) {
	if !h.allow(w, r, http.MethodGet, http.MethodHead) {
		return
	}
	hd := w.Header()
	hd.Set("Content-Type", "text/css; charset=utf-8")
	hd.Set("X-Content-Type-Options", "nosniff")
	if r.URL.Query().Get("v") == styleVersion {
		hd.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		hd.Set("Cache-Control", "no-cache")
	}
	hd.Set("ETag", `"`+styleVersion+`"`)
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(style))
}

// overview is the content of the overview page.
type overview struct {
	// Server describes the server, for the administrator only.
	Server *api.ServerStatus
	Mounts []api.Mount
}

// ServeIndex answers GET /admin/ with the overview: the server's status
// and every mount for the administrator, a source user's own mount
// otherwise.
func (h *Handler) ServeIndex(w http.ResponseWriter, r *http.Request) {
	if !h.allow(w, r, http.MethodGet, http.MethodHead) {
		return
	}
	who, ok := h.signedIn(w, r)
	if !ok {
		return
	}
	var data overview
	if who.Admin() {
		st := h.svc.Status()
		data.Server = &st
		data.Mounts = h.svc.Mounts()
	} else if m := h.svc.Mount(who.Mount); m != nil {
		data.Mounts = []api.Mount{h.svc.Describe(m)}
	}
	h.render(w, r, http.StatusOK, "overview", view{Title: "Overview", Who: &who, Here: IndexPath, Data: data})
}

// mountPage is the content of a mount's page.
type mountPage struct {
	Mount     api.Mount
	Listeners []api.Listener
}

// ServeMount answers GET /admin/mount?mount=... with a mount's page:
// its state, what it plays, its source and its listeners.
func (h *Handler) ServeMount(w http.ResponseWriter, r *http.Request) {
	if !h.allow(w, r, http.MethodGet, http.MethodHead) {
		return
	}
	who, ok := h.signedIn(w, r)
	if !ok {
		return
	}
	path := r.URL.Query().Get("mount")
	if path == "" {
		h.problem(w, r, &who, http.StatusBadRequest, "No mount named", "The address names no mount. Choose one from the overview.")
		return
	}
	if !who.May(path) {
		h.problem(w, r, &who, http.StatusForbidden, "Not your mount",
			fmt.Sprintf("You are signed in as the source user of %s, so you can see only that mount.", who.Mount))
		return
	}
	m := h.svc.Mount(path)
	if m == nil {
		h.problem(w, r, &who, http.StatusNotFound, "No such mount", fmt.Sprintf("There is no mount at %s.", path))
		return
	}
	data := mountPage{Mount: h.svc.Describe(m), Listeners: h.svc.Listeners(m)}
	h.render(w, r, http.StatusOK, "mount", view{Title: "Mount " + path, Who: &who, Data: data})
}
