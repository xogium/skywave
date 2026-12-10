// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package web

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"sync"
	"time"

	"github.com/xogium/skywave/internal/admin/api"
)

const (
	// sessionIdle is how long a session lasts without a request.
	sessionIdle = time.Hour
	// sessionLifetime is how long a session lasts at most, however
	// often it is used.
	sessionLifetime = 12 * time.Hour
	// maxSessions is how many sessions are kept at once. Opening one
	// more ends the one used least recently.
	maxSessions = 1000
	// tokenBytes is the length of a session token before encoding:
	// 256 random bits.
	tokenBytes = 32
)

// session is one signed-in browser.
type session struct {
	who     api.Identity
	created time.Time
	seen    time.Time
	// flash is the result of the session's last action, shown once by
	// the page the action redirects to.
	flash *flash
}

// flash is the result of an action, shown once at the top of the next
// page.
type flash struct {
	// Error is set when the action failed.
	Error bool
	// Text is a sentence saying what was done, or why not.
	Text string
	// Items lists details, such as what a reload changed or the
	// problems that rejected it.
	Items []string
}

// sessions holds the open sessions by the SHA-256 of their tokens, so
// that the map's keys are not the secrets themselves and a lookup's
// timing reveals nothing about a token.
type sessions struct {
	mu   sync.Mutex
	open map[[sha256.Size]byte]*session
	now  func() time.Time
}

// newSessions returns an empty store that reads the time from now.
func newSessions(now func() time.Time) *sessions {
	return &sessions{open: make(map[[sha256.Size]byte]*session), now: now}
}

// start opens a session for who and returns its token, which the
// browser sends back in its cookie.
func (s *sessions) start(who api.Identity) (string, error) {
	raw := make([]byte, tokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.open) >= maxSessions {
		s.dropExpired(now)
	}
	if len(s.open) >= maxSessions {
		s.dropLeastRecent()
	}
	s.open[sha256.Sum256([]byte(token))] = &session{who: who, created: now, seen: now}
	return token, nil
}

// get returns the identity of the session with token and marks it as
// used now, or reports false when there is no such session or it has
// expired, in which case it is ended.
func (s *sessions) get(token string) (api.Identity, bool) {
	key := sha256.Sum256([]byte(token))
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	ses, ok := s.open[key]
	if !ok {
		return api.Identity{}, false
	}
	if expired(ses, now) {
		delete(s.open, key)
		return api.Identity{}, false
	}
	ses.seen = now
	return ses.who, true
}

// setFlash keeps f for the session with token's next page.
func (s *sessions) setFlash(token string, f *flash) {
	key := sha256.Sum256([]byte(token))
	s.mu.Lock()
	defer s.mu.Unlock()
	if ses, ok := s.open[key]; ok {
		ses.flash = f
	}
}

// takeFlash returns the flash kept for the session with token, and
// forgets it, or returns nil.
func (s *sessions) takeFlash(token string) *flash {
	key := sha256.Sum256([]byte(token))
	s.mu.Lock()
	defer s.mu.Unlock()
	ses, ok := s.open[key]
	if !ok {
		return nil
	}
	f := ses.flash
	ses.flash = nil
	return f
}

// end ends the session with token, if there is one.
func (s *sessions) end(token string) {
	key := sha256.Sum256([]byte(token))
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.open, key)
}

// count returns how many sessions are open.
func (s *sessions) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.open)
}

// expired reports whether ses has gone unused for sessionIdle or has
// lasted sessionLifetime at now.
func expired(ses *session, now time.Time) bool {
	return now.Sub(ses.seen) >= sessionIdle || now.Sub(ses.created) >= sessionLifetime
}

// dropExpired ends every expired session. s.mu must be held.
func (s *sessions) dropExpired(now time.Time) {
	for key, ses := range s.open {
		if expired(ses, now) {
			delete(s.open, key)
		}
	}
}

// dropLeastRecent ends the session used least recently. s.mu must be
// held.
func (s *sessions) dropLeastRecent() {
	var oldest [sha256.Size]byte
	var at time.Time
	first := true
	for key, ses := range s.open {
		if first || ses.seen.Before(at) {
			oldest, at, first = key, ses.seen, false
		}
	}
	if !first {
		delete(s.open, oldest)
	}
}
