// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package api

import (
	"errors"
	"net/http"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/observe"
)

// Identity is who a sign-in proved to be: the administrator, or the
// source user of one mount.
type Identity struct {
	// Mount is empty for the administrator, or the path of the mount
	// whose source user signed in.
	Mount string
	// User is the user name that signed in.
	User string
	// hash is the password hash, as the configuration writes it, that
	// the password matched, so that Current can tell when a reload
	// changed it.
	hash string
}

// Admin reports whether id is the administrator.
func (id Identity) Admin() bool { return id.Mount == "" }

// May reports whether id may see and manage the mount at path: the
// administrator may manage every mount, a source user only its own.
func (id Identity) May(path string) bool { return id.Admin() || id.Mount == path }

// SignIn checks a user name and password sent by a sign-in form and
// returns who they prove to be. When m is nil, they must be the
// administrator's; otherwise they may also be m's source credentials.
// Refusals are those of Check, logged as SW-ADMIN-AUTH-FAILED.
func (s *Service) SignIn(r *http.Request, m *mount.Mount, user, password string) (Identity, *Refusal) {
	lim := s.settings.Load()
	f := s.check(r, m, user, true, &auth.Login{User: user, Password: password}, "A sign-in to the web admin", observe.NewMessageID("SW-ADMIN-AUTH-FAILED"))
	if f != nil {
		return Identity{}, f
	}
	if lim.adminHash != nil && (m == nil || user == lim.adminUser) {
		return Identity{User: lim.adminUser, hash: lim.adminText}, nil
	}
	return Identity{Mount: m.Path(), User: user, hash: m.Config().SourcePasswordHash}, nil
}

// Current reports whether id still holds: the credentials it signed in
// with are still the administrator's, or still those of its mount's
// source, which still exists. A reload that changes them ends the
// sessions opened with them.
func (s *Service) Current(id Identity) bool {
	if id.Admin() {
		lim := s.settings.Load()
		return lim.adminHash != nil && lim.adminUser == id.User && lim.adminText == id.hash
	}
	m := s.opt.Mounts.Lookup(id.Mount)
	if m == nil {
		return false
	}
	cfg := m.Config()
	return cfg.SourceUser == id.User && cfg.SourcePasswordHash == id.hash
}

// Mount returns the mount at path, or nil when there is none.
func (s *Service) Mount(path string) *mount.Mount { return s.opt.Mounts.Lookup(path) }

// ArtMaxBytes returns the largest cover art a metadata update may send,
// server.art_max_bytes.
func (s *Service) ArtMaxBytes() int { return s.opt.Art.Settings().MaxBytes }

// Version returns the version of the running binary.
func (s *Service) Version() string { return s.version }

// LimitBody limits the reading of r's body to max bytes and to the
// time server.request_body_timeout allows, as the API's own endpoints
// do; IsBodyTimeout tells a read that ran out of time.
func (s *Service) LimitBody(w http.ResponseWriter, r *http.Request, max int64) {
	s.limitBody(w, r, max)
}

// IsBodyTimeout reports whether err comes from reading a body that
// LimitBody limited and that was not sent in time.
func IsBodyTimeout(err error) bool { return errors.Is(err, errBodyTimeout) }
