// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package api serves Skywave's native JSON API under /api/v1/ and the
// /health endpoint, and holds the service layer the other administration
// front ends build on: authorizing administrators and describing the
// server, its mounts and their listeners.
package api

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/xogium/skywave/internal/art"
	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/netx"
	"github.com/xogium/skywave/internal/observe"
)

// Paths of the endpoints this package serves.
const (
	HealthPath    = "/health"
	StatusPath    = "/api/v1/status"
	MountsPath    = "/api/v1/mounts"
	MountPath     = "/api/v1/mount"
	ListenersPath = "/api/v1/listeners"
)

// realm is the Basic authentication realm the API announces.
const realm = `Basic realm="Skywave administration", charset="UTF-8"`

// Options configures a Service.
type Options struct {
	// Admin holds the administrator's credentials, from the [admin]
	// table, at the start.
	Admin config.Admin
	// Mounts is the registry the API describes and acts on.
	Mounts *mount.Registry
	// Verifier checks passwords.
	Verifier *auth.Verifier
	// Listeners returns how many listeners are connected across every
	// mount, and MaxListeners is server.max_listeners at the start.
	Listeners    func() int64
	MaxListeners int
	// MaxListenersPerAddress is server.max_listeners_per_address at the
	// start, which also limits the metadata event streams of one
	// address group.
	MaxListenersPerAddress int
	// BodyTimeout is server.request_body_timeout at the start, or its
	// default when zero.
	BodyTimeout time.Duration
	// Log receives refusals.
	Log *slog.Logger
	// Reload, when set, reloads the configuration for POST
	// /api/v1/reload.
	Reload Reloader
	// Art stores the cover art metadata updates send. When nil, New
	// makes a store with the default limits and no public URL.
	Art *art.Store
}

// Service answers administration requests.
type Service struct {
	opt      Options
	settings atomic.Pointer[Settings]
	// events counts the open metadata event streams.
	events atomic.Int64
	// eventsPerAddress counts them by address group.
	eventsPerAddress *netx.PerGroup
	started          time.Time
	version          string
}

// Settings are the settings of a Service that a configuration reload
// replaces: the administrator's credentials and server.max_listeners.
type Settings struct {
	adminUser    string
	adminHash    *auth.Hash
	adminText    string
	maxListeners int
	// bodyTimeout is server.request_body_timeout.
	bodyTimeout time.Duration
}

// New returns a Service. opt.Admin must be validated.
func New(opt Options) (*Service, error) {
	if opt.Art == nil {
		d := config.Defaults().Server
		opt.Art = art.NewStore(art.Settings{MaxBytes: d.ArtMaxBytes, MaxTotal: d.ArtTotalBytes})
	}
	s := &Service{opt: opt, started: time.Now(), version: version(), eventsPerAddress: netx.NewPerGroup(opt.MaxListenersPerAddress)}
	if opt.BodyTimeout == 0 {
		opt.BodyTimeout = config.Defaults().Server.RequestBodyTimeout.Std()
	}
	l, err := s.Prepare(opt.Admin, opt.MaxListeners, opt.BodyTimeout)
	if err != nil {
		return nil, err
	}
	s.Apply(l)
	return s, nil
}

// SetMaxEventsPerAddress sets how many metadata event streams one
// address group may have open at once from now on, or 0 for no limit.
func (s *Service) SetMaxEventsPerAddress(n int) { s.eventsPerAddress.SetLimit(n) }

// Prepare parses a validated [admin] table, server.max_listeners and
// server.request_body_timeout for Apply, reusing the parsed hash when
// the password hash has not changed. It changes nothing.
func (s *Service) Prepare(admin config.Admin, maxListeners int, bodyTimeout time.Duration) (*Settings, error) {
	l := &Settings{adminUser: admin.User, adminText: admin.PasswordHash, maxListeners: maxListeners, bodyTimeout: bodyTimeout}
	if !admin.Enabled() {
		return l, nil
	}
	if cur := s.settings.Load(); cur != nil && cur.adminHash != nil && cur.adminText == admin.PasswordHash {
		l.adminHash = cur.adminHash
		return l, nil
	}
	h, err := auth.ParseHash(admin.PasswordHash)
	if err != nil {
		return nil, fmt.Errorf("admin.password_hash is not a valid hash: %w", err)
	}
	l.adminHash = h
	return l, nil
}

// Apply makes l the Service's settings, for the requests that arrive
// from then on.
func (s *Service) Apply(l *Settings) { s.settings.Store(l) }

// version returns the version of the running binary as the Go toolchain
// recorded it, "(devel)" for a build from a source tree.
func version() string {
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" {
		return bi.Main.Version
	}
	return "(devel)"
}

// Refusal says why Check refused a request and how to answer it.
type Refusal struct {
	// Status is the HTTP status to answer with: 401, 403 or 429.
	Status int
	// Message is a full sentence saying why.
	Message string
	// RetryAfter is the Retry-After value, in seconds, for status 429.
	RetryAfter int
}

// SetHeaders sets the headers the answer to the refusal needs:
// WWW-Authenticate for 401 and Retry-After for 429.
func (f *Refusal) SetHeaders(h http.Header) {
	switch f.Status {
	case http.StatusUnauthorized:
		h.Set("WWW-Authenticate", realm)
	case http.StatusTooManyRequests:
		h.Set("Retry-After", strconv.Itoa(f.RetryAfter))
	}
}

// Check checks the administrator's Basic credentials in r, or, when m is
// not nil, those of m's source as well, and returns nil when r may go
// on. It refuses with 401 for missing or wrong credentials, 403 when no
// administrator is configured and no source credentials apply, and 429
// while the client's addresses are backed off. When the user name is the
// administrator's, only the administrator's password is checked. Failed
// checks are logged with subject, which names what is being
// authenticated, and id.
func (s *Service) Check(r *http.Request, m *mount.Mount, subject string, id observe.MessageID) *Refusal {
	user, _, given := r.BasicAuth()
	return s.check(r, m, user, given, nil, nil, subject, id)
}

// CheckMetadata is Check for an update of m's metadata. It accepts
// besides, from the address of the source streaming to m, the
// credentials that source logged in with, even when a reload has changed
// m's since: the source stays connected, so it must be able to say what
// it plays.
func (s *Service) CheckMetadata(r *http.Request, m *mount.Mount, subject string, id observe.MessageID) *Refusal {
	user, _, given := r.BasicAuth()
	return s.check(r, m, user, given, nil, m.SourceLogin(), subject, id)
}

// CheckPass is CheckMetadata for credentials given as one value, as a
// Shoutcast encoder's pass parameter gives them: a password, or a user
// name and a password joined by a colon. The part before the first colon
// is a user name only when it is the administrator's, m's source user
// name or the one the source streaming to m logged in with, so a password
// may contain colons; otherwise the whole value is the password of m's
// source user.
func (s *Service) CheckPass(r *http.Request, m *mount.Mount, pass string, subject string, id observe.MessageID) *Refusal {
	lim, streaming := s.settings.Load(), m.SourceLogin()
	user, password := m.Config().SourceUser, pass
	if name, rest, ok := strings.Cut(pass, ":"); ok && (name == user || lim.adminHash != nil && name == lim.adminUser || streaming != nil && name == streaming.User) {
		user, password = name, rest
	} else if streaming != nil {
		// A password alone is also that of the streaming source, whatever
		// user name it logged in under.
		as := *streaming
		as.User = user
		streaming = &as
	}
	return s.check(r, m, user, true, &auth.Login{User: user, Password: password}, streaming, subject, id)
}

// check is Check with the user name and whether credentials were given
// already known, with login, when set, holding them in place of r's Basic
// credentials, and with streaming, when set, being how m's source logged
// in, whose credentials are accepted besides m's.
func (s *Service) check(r *http.Request, m *mount.Mount, user string, given bool, login *auth.Login, streaming *auth.SourceLogin, subject string, id observe.MessageID) *Refusal {
	lim := s.settings.Load()
	check := auth.Check{
		Request: r, Login: login, Client: auth.ClientAddr(r),
		Log:     s.opt.Log.With("remote", r.RemoteAddr, "path", r.URL.Path, "user_agent", r.UserAgent()),
		Subject: subject, ID: id,
	}
	switch {
	case lim.adminHash != nil && (m == nil || !given || user == lim.adminUser):
		check.User, check.Hash = lim.adminUser, lim.adminHash
	case m != nil:
		check.User, check.Hash, check.Mount = m.Config().SourceUser, m.SourceHash(), m.Path()
		check.Streaming = streaming
		check.Log = check.Log.With("mount", m.Path())
	default:
		s.opt.Log.Warn("An administration request was refused because the configuration has no [admin] table with a password_hash.",
			observe.ID("SW-ADMIN-DISABLED"), "remote", r.RemoteAddr, "path", r.URL.Path)
		return &Refusal{Status: http.StatusForbidden, Message: "Administration is not enabled: the configuration has no admin.password_hash."}
	}
	out := s.opt.Verifier.Authenticate(r.Context(), check)
	switch {
	case out.RetryAfter > 0:
		return &Refusal{Status: http.StatusTooManyRequests, Message: auth.BackedOffReply(out.RetryAfterSeconds()), RetryAfter: out.RetryAfterSeconds()}
	case !out.Accepted:
		return &Refusal{Status: http.StatusUnauthorized, Message: "The request needs a valid user name and password."}
	}
	return nil
}

// byAdmin reports whether r, which passed Check, did so with the
// administrator's credentials rather than a mount's source credentials.
// Check takes the administrator's when the user name is the
// administrator's, so a request that passed with that name passed with
// the administrator's password.
func (s *Service) byAdmin(r *http.Request) bool {
	user, _, given := r.BasicAuth()
	lim := s.settings.Load()
	return given && lim.adminHash != nil && user == lim.adminUser
}

// Authorize runs Check for a request to the JSON API and reports whether
// r may go on. When it may not, Authorize has answered it.
func (s *Service) Authorize(w http.ResponseWriter, r *http.Request, m *mount.Mount) bool {
	f := s.Check(r, m, "An administration request", observe.NewMessageID("SW-ADMIN-AUTH-FAILED"))
	if f == nil {
		return true
	}
	f.SetHeaders(w.Header())
	Error(w, f.Status, f.Message)
	return false
}

// Error answers r with status and a JSON object whose error field is
// message, a full sentence.
func Error(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, struct {
		Error string `json:"error"`
	}{message})
}

// writeJSON answers with status and v encoded as JSON.
func writeJSON(w http.ResponseWriter, status int, v any) {
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v) // The client may already be gone; nothing to do.
}

// allow answers 405 and reports false unless r uses method.
func allow(w http.ResponseWriter, r *http.Request, method string) bool {
	if r.Method == method {
		return true
	}
	w.Header().Set("Allow", method)
	Error(w, http.StatusMethodNotAllowed, fmt.Sprintf("%s accepts only %s.", r.URL.Path, method))
	return false
}

// maxForm is the largest form body a request may send.
const maxForm = 64 << 10

// parseForm reads r's parameters, from the query string and a
// form-encoded body, or answers 400 or 408 and reports false.
func (s *Service) parseForm(w http.ResponseWriter, r *http.Request) bool {
	s.limitBody(w, r, maxForm)
	if err := r.ParseForm(); err != nil {
		if !bodyTimedOut(w, err) {
			Error(w, http.StatusBadRequest, fmt.Sprintf("The request's parameters could not be read: %v.", err))
		}
		return false
	}
	return true
}

// mountParam returns the mount named by r's mount parameter, from the
// query string or a form-encoded body, or answers 400, 404 or 408 and
// returns nil.
func (s *Service) mountParam(w http.ResponseWriter, r *http.Request) *mount.Mount {
	if !s.parseForm(w, r) {
		return nil
	}
	path := r.Form.Get("mount")
	if path == "" {
		Error(w, http.StatusBadRequest, "The mount parameter is missing.")
		return nil
	}
	m := s.opt.Mounts.Lookup(path)
	if m == nil {
		Error(w, http.StatusNotFound, fmt.Sprintf("There is no mount at %s.", path))
	}
	return m
}
