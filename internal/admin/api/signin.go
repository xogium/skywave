// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package api

import (
	"errors"
	"net/http"
	"time"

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

// SamePassword reports whether id and other hold the same password hash,
// so whether a reload between them left the account's password alone.
func (id Identity) SamePassword(other Identity) bool { return id.hash == other.hash }

// May reports whether id may see and manage the mount at path: the
// administrator may manage every mount, a source user only its own.
func (id Identity) May(path string) bool { return id.Admin() || id.Mount == path }

// SignIn checks a user name and password sent by a sign-in form and
// returns who they prove to be. When m is nil, they must be the
// administrator's; otherwise they may also be m's source credentials.
// Refusals are those of Check, logged as SW-ADMIN-AUTH-FAILED.
func (s *Service) SignIn(r *http.Request, m *mount.Mount, user, password string) (Identity, *Refusal) {
	// What the password is checked against is read before the check, which
	// can take seconds. A reload that changes the password meanwhile then
	// leaves an identity that Current refuses, not one tied to a password
	// that was not given.
	lim := s.settings.Load()
	var hash string
	if m != nil {
		hash = m.Config().SourcePasswordHash
	}
	f := s.check(r, m, user, true, &auth.Login{User: user, Password: password}, nil, "A sign-in to the web admin", observe.NewMessageID("SW-ADMIN-AUTH-FAILED"))
	if f != nil {
		return Identity{}, f
	}
	if lim.adminHash != nil && (m == nil || user == lim.adminUser) {
		return Identity{User: lim.adminUser, hash: lim.adminText}, nil
	}
	return Identity{Mount: m.Path(), User: user, hash: hash}, nil
}

// ConfirmAdmin checks the password of the administrator id, who is
// signed in, again before a change that a session alone must not be
// able to make. Refusals are those of SignIn.
func (s *Service) ConfirmAdmin(r *http.Request, id Identity, password string) *Refusal {
	return s.check(r, nil, id.User, true, &auth.Login{User: id.User, Password: password}, nil, "A change to the configuration in the web admin", observe.NewMessageID("SW-ADMIN-AUTH-FAILED"))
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

// IdentityOf returns the identity that may sign in for role, the
// administrator for "" or a mount's path for its source user, as a
// password would sign it in, or reports false when that account cannot
// sign in now: the administrator is not enabled, or the mount is gone
// or has no source password. Signing in without a password, as with a
// passkey, uses it, so that a passkey works only while the password it
// stands beside would.
func (s *Service) IdentityOf(role string) (Identity, bool) {
	if role == "" {
		lim := s.settings.Load()
		if lim.adminHash == nil {
			return Identity{}, false
		}
		return Identity{User: lim.adminUser, hash: lim.adminText}, true
	}
	m := s.opt.Mounts.Lookup(role)
	if m == nil {
		return Identity{}, false
	}
	cfg := m.Config()
	if cfg.SourceUser == "" || cfg.SourcePasswordHash == "" {
		return Identity{}, false
	}
	return Identity{Mount: m.Path(), User: cfg.SourceUser, hash: cfg.SourcePasswordHash}, true
}

// Mount returns the mount at path, or nil when there is none.
func (s *Service) Mount(path string) *mount.Mount { return s.opt.Mounts.Lookup(path) }

// ArtMaxBytes returns the largest cover art a metadata update may send,
// server.art_max_bytes.
func (s *Service) ArtMaxBytes() int { return s.opt.Art.Settings().MaxBytes }

// BackedOff returns how long r's client stays backed off after too many
// wrong credentials, or 0, so that a second sign-in factor such as a
// TOTP code is not checked while the password would not be either.
func (s *Service) BackedOff(r *http.Request) time.Duration {
	return s.opt.Verifier.BackedOff(auth.ClientAddr(r))
}

// Failed counts a wrong second sign-in factor of the account role from
// r's client toward the same backoff as wrong passwords.
func (s *Service) Failed(r *http.Request, role string) {
	s.opt.Verifier.Failed(auth.ClientAddr(r), secondStepTarget(role), s.opt.Log.With("remote", r.RemoteAddr))
}

// Succeeded clears r's client's backoff after it signed in to the
// account role without a password, as with a passkey, as a right
// password would, when its failures were all against that account's
// second step.
func (s *Service) Succeeded(r *http.Request, role string) {
	s.opt.Verifier.Succeeded(auth.ClientAddr(r), secondStepTarget(role))
}

// secondStepTarget identifies the second step of the account role for
// the backoff.
func secondStepTarget(role string) string { return auth.Target("second step", role) }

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
