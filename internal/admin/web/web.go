// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package web serves the web admin under /admin/: HTML pages that sign
// an administrator, or a mount's source user, in with a form and show
// the server, its mounts, their sources and listeners. It also serves
// the public pages, which need no sign-in: the station index at / and
// a page with a player at /{mount}/listen. The pages are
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
	"sync"
	"sync/atomic"
	"time"

	"github.com/xogium/skywave/internal/admin/api"
	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/configfile"
	"github.com/xogium/skywave/internal/keys"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/state"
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
	ScriptPath    = "/admin/skywave.js"
	LogoPath      = "/admin/logo.svg"
)

// cookieName is the name of the cookie that carries a session token.
const cookieName = "skywave-session"

// maxSignInForm is the largest sign-in form body accepted.
const maxSignInForm = 16 << 10

//go:embed templates/*.html
var templateFiles embed.FS

//go:embed static/skywave.css
var style []byte

//go:embed static/logo.svg
var logo []byte

//go:embed static/*.js
var scriptFiles embed.FS

// scriptParts names the files that make up the pages' script, each of
// which uses only those before it.
var scriptParts = []string{"mp4.js", "decoded.js", "page.js", "admin.js", "keys.js", "rewind.js", "segments.js", "player.js", "replay.js", "songs.js"}

// script is the pages' script. Every page loads all of it, and each part
// leaves alone a page without what it serves.
var script = func() []byte {
	var out []byte
	for _, name := range scriptParts {
		part, err := scriptFiles.ReadFile("static/" + name)
		if err != nil {
			panic(err)
		}
		out = append(out, part...)
	}
	return out
}()

// styleVersion, scriptVersion and logoVersion identify the content of
// the stylesheet, the script and the logo, so that pages can link them
// with a query that changes whenever they do and browsers may cache
// them for long.
var (
	styleVersion  = version(style)
	scriptVersion = version(script)
	logoVersion   = version(logo)
)

// version returns a short hash of data.
func version(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:6])
}

// pages holds a template per page, each with the shared layout.
var pages = func() map[string]*template.Template {
	out := make(map[string]*template.Template)
	for _, name := range []string{"overview", "mount", "signin", "problem", "confirm", "code", "totp", "codes", "keys", "stations", "listen", "config", "configform", "configreview"} {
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
	// Config changes the configuration file, or is nil when the server
	// has none.
	Config *configfile.Editor
}

// Handler serves the web admin.
type Handler struct {
	svc        *api.Service
	log        *slog.Logger
	now        func() time.Time
	sessions   *sessions
	ceremonies *ceremonies
	locks      *lockouts
	security   atomic.Pointer[security]
	// secureCookie is set when server.public_url is https.
	secureCookie atomic.Bool
	// artBase is what the addresses of cover art stored here begin with
	// before their path, or nil when they are paths already.
	artBase atomic.Pointer[string]
	config  configAccess
}

// security is what the configuration says about second sign-in factors.
type security struct {
	// store keeps TOTP setups and keys, or is nil when there is no
	// state directory and so neither.
	store *state.Store
	// requireTwoStep makes the administrator set up TOTP or a key after
	// signing in with a password.
	requireTwoStep bool
	// rp checks security keys and passkeys, or is nil when
	// server.public_url does not allow them.
	rp *keys.RP
}

// New returns a Handler, without TOTP until SetState gives it a store.
func New(opt Options) *Handler {
	if opt.Now == nil {
		opt.Now = time.Now
	}
	h := &Handler{svc: opt.Service, log: opt.Log, now: opt.Now, sessions: newSessions(opt.Now), ceremonies: newCeremonies(opt.Now), locks: newLockouts(),
		config: configAccess{file: opt.Config, hashParams: auth.DefaultParams()}}
	h.security.Store(&security{})
	return h
}

// SetState sets the store that keeps TOTP setups and keys, nil for
// none, whether the administrator must set up a second step, and the
// relying party that checks keys, nil when they cannot be used. The
// server calls it at start and on every reload.
func (h *Handler) SetState(store *state.Store, requireTwoStep bool, rp *keys.RP) {
	h.security.Store(&security{store: store, requireTwoStep: requireTwoStep, rp: rp})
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
	// Flash is the result of the action that led to the page, or nil.
	Flash *flash
	// Failed is set when the form that led to the page was refused, which
	// the title then says.
	Failed bool
	// Refresh offers to update the page's figures every few seconds.
	Refresh bool
	// Script loads the script on a page for no signed-in user, where
	// it signs in with a key or plays a stream.
	Script bool
	// Public marks a public page, whose brand leads to the station
	// index rather than the web admin, and whose footer links to the
	// web admin, the documentation and the source code.
	Public bool
	// Replay lets the page's script hand the browser audio it loaded
	// itself, to replay songs from the mount's HLS rewind.
	Replay bool
	// Data is the page's own content.
	Data any
}

// StyleURL returns the address of the stylesheet, with its version.
func (view) StyleURL() string { return StylePath + "?v=" + styleVersion }

// ScriptURL returns the address of the script, with its version.
func (view) ScriptURL() string { return ScriptPath + "?v=" + scriptVersion }

// LogoURL returns the address of the logo, with its version.
func (view) LogoURL() string { return LogoPath + "?v=" + logoVersion }

// setPageHeaders sets the headers of every HTML page: no caching, no
// framing, no scripts, and no referrer sent to other sites. With
// replay, the page's script may play audio it loaded itself.
func setPageHeaders(h http.Header, replay bool) {
	media := "'self'"
	if replay {
		media += " blob:"
	}
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; connect-src 'self'; media-src "+media+"; style-src 'self'; img-src 'self' https:; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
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
	setPageHeaders(w.Header(), v.Replay)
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

// identity returns who r's signed-in session belongs to, and the token,
// or reports false when r has no signed-in session.
func (h *Handler) identity(r *http.Request) (api.Identity, string, bool) {
	who, st, token, ok := h.session(r)
	if !ok || st != stageSignedIn {
		return api.Identity{}, "", false
	}
	return who, token, true
}

// session returns who r's session belongs to, how far it has got in
// signing in, and its token, or reports false when r has no open
// session. A session whose credentials a reload changed is ended here.
func (h *Handler) session(r *http.Request) (api.Identity, stage, string, bool) {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return api.Identity{}, 0, "", false
	}
	who, st, ok := h.sessions.get(c.Value)
	if !ok {
		return api.Identity{}, 0, "", false
	}
	if !h.svc.Current(who) {
		h.sessions.end(c.Value)
		h.log.Info("A web admin session was ended because the credentials it was opened with changed or its mount is gone.", logWho(who, r)...)
		return api.Identity{}, 0, "", false
	}
	return who, st, c.Value, true
}

// signedIn returns who r's session signs in and its token, or
// redirects and reports false: a session waiting for a second step goes
// to the code page, one that must set one up to the setup page, and
// anything else to the sign-in page, which returns to r's page
// afterwards, and says so when what r sent was not carried out.
func (h *Handler) signedIn(w http.ResponseWriter, r *http.Request) (api.Identity, string, bool) {
	who, st, token, ok := h.session(r)
	switch {
	case ok && st == stageSignedIn:
		return who, token, true
	case ok && st == stageCode:
		http.Redirect(w, r, CodePath, http.StatusSeeOther)
		return api.Identity{}, "", false
	case ok && st == stageSetUp:
		http.Redirect(w, r, TOTPPath, http.StatusSeeOther)
		return api.Identity{}, "", false
	}
	target := SignInPath
	next := r.URL.RequestURI()
	_, noCookie := r.Cookie(cookieName)
	switch {
	case r.Method == http.MethodPost && noCookie != nil:
	case r.Method == http.MethodPost:
		// What was sent is lost, which the page says. It returns to the
		// page of the form, which browsers name.
		target += "?" + endedParam
		if from, err := url.Parse(r.Referer()); err == nil && from.Host == r.Host {
			if next = safeNext(from.RequestURI()); next != IndexPath {
				target += "&next=" + url.QueryEscape(next)
			}
		}
	case next != IndexPath:
		target += "?next=" + url.QueryEscape(next)
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
	return api.Identity{}, "", false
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
	serveAsset(w, r, "text/css; charset=utf-8", style, styleVersion)
}

// ServeScript answers GET /admin/skywave.js with the pages' script,
// cached as ServeStyle describes.
func (h *Handler) ServeScript(w http.ResponseWriter, r *http.Request) {
	if !h.allow(w, r, http.MethodGet, http.MethodHead) {
		return
	}
	serveAsset(w, r, "text/javascript; charset=utf-8", script, scriptVersion)
}

// ServeLogo answers GET /admin/logo.svg with the logo, which is also the
// pages' icon, cached as ServeStyle describes.
func (h *Handler) ServeLogo(w http.ResponseWriter, r *http.Request) {
	if !h.allow(w, r, http.MethodGet, http.MethodHead) {
		return
	}
	serveAsset(w, r, "image/svg+xml", logo, logoVersion)
}

// serveAsset answers r with data of contentType, whose version is v.
func serveAsset(w http.ResponseWriter, r *http.Request, contentType string, data []byte, v string) {
	hd := w.Header()
	hd.Set("Content-Type", contentType)
	hd.Set("X-Content-Type-Options", "nosniff")
	if r.URL.Query().Get("v") == v {
		hd.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		hd.Set("Cache-Control", "no-cache")
	}
	hd.Set("ETag", `"`+v+`"`)
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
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
	who, token, ok := h.signedIn(w, r)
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
	h.render(w, r, http.StatusOK, "overview", view{Title: "Overview", Who: &who, Here: IndexPath, Refresh: true, Flash: h.sessions.takeFlash(token), Data: data})
}

// mountPage is the content of a mount's page.
type mountPage struct {
	Mount     api.Mount
	Listeners []api.Listener
	// Songs lists the songs the mount played, or is nil when it keeps no
	// song log.
	Songs *songList
	// Admin is set for the administrator, who may move listeners.
	Admin bool
	// Destinations are the other mounts listeners may move to.
	Destinations []string
	// ArtMaxBytes is the largest cover art an upload may send.
	ArtMaxBytes int
	// Form is what the metadata form holds.
	Form typedMetadata
	// StateOn is set for the administrator when a second step is
	// available; TOTP and Keys are then the source user's, or nil.
	StateOn bool
	TOTP    *state.TOTP
	Keys    *state.Keys
}

// ServeMount answers GET /admin/mount?mount=... with a mount's page:
// its state, what it plays, its source and its listeners.
func (h *Handler) ServeMount(w http.ResponseWriter, r *http.Request) {
	if !h.allow(w, r, http.MethodGet, http.MethodHead) {
		return
	}
	who, token, ok := h.signedIn(w, r)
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
	data := mountPage{Mount: h.svc.Describe(m), Listeners: h.svc.Listeners(m), Admin: who.Admin(), ArtMaxBytes: h.svc.ArtMaxBytes()}
	if u := data.Mount.MetadataExt[meta.FieldArtworkURL]; u != "" {
		data.Mount.MetadataExt[meta.FieldArtworkURL] = h.ownArt(u)
	}
	if log, on := h.svc.Songs(m); on {
		list := listSongs(log, r.URL.Query().Get(songsQuery) == "all", "")
		data.Songs = &list
	}
	if who.Admin() {
		for _, other := range h.svc.Mounts() {
			if other.Path != path {
				data.Destinations = append(data.Destinations, other.Path)
			}
		}
		if store := h.security.Load().store; store != nil {
			k, t, err := secondSteps(store, path)
			if err != nil {
				h.stateFailed(w, r, &who, err)
				return
			}
			data.StateOn, data.TOTP, data.Keys = true, t, k
		}
	}
	result := h.sessions.takeFlash(token)
	if result != nil && result.Form != nil && result.Form.Mount == path {
		data.Form = *result.Form
	}
	h.render(w, r, http.StatusOK, "mount", view{Title: "Mount " + path, Who: &who, Refresh: true, Flash: result, Data: data})
}

// Probe returns once it has taken the locks of the web admin's sessions,
// security key ceremonies and TOTP lockouts, which signing in and every
// signed-in page take, and released them, which shows that nothing holds
// them.
func (h *Handler) Probe() {
	for _, mu := range []*sync.Mutex{&h.sessions.mu, &h.ceremonies.mu, &h.locks.mu} {
		probeLock(mu)
	}
}

// probeLock takes mu and releases it, returning once nothing else holds
// it.
func probeLock(mu *sync.Mutex) {
	mu.Lock()
	defer mu.Unlock()
}
