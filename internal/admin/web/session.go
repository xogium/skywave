// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package web

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/xogium/skywave/internal/admin/api"
	"github.com/xogium/skywave/internal/observe"
)

const (
	// sessionIdle is how long a session lasts without a request.
	sessionIdle = time.Hour
	// sessionLifetime is how long a session lasts at most, however
	// often it is used.
	sessionLifetime = 12 * time.Hour
	// maxSessions is how many sessions are kept at once. Opening one
	// more ends the one used least recently of the account that has the
	// most.
	maxSessions = 1000
	// maxAccountSessions is how many of them one account may have, so
	// that a mount's source user cannot end everybody else's by signing
	// in again and again. One more ends the account's own.
	maxAccountSessions = 100
	// tokenBytes is the length of a session token before encoding:
	// 256 random bits.
	tokenBytes = 32
	// pendingLifetime is how long a session that is not signed in yet,
	// one waiting for a TOTP code or for TOTP to be set up, lasts.
	pendingLifetime = 10 * time.Minute
	// enrollLifetime is how long a new TOTP secret waits to be confirmed
	// before the setup page offers another.
	enrollLifetime = 10 * time.Minute
)

// stage is how far a session has got in signing in.
type stage int

const (
	// stageSignedIn is a session that is signed in.
	stageSignedIn stage = iota
	// stageCode is a session whose password was right, waiting for a
	// TOTP or recovery code.
	stageCode
	// stageSetUp is the administrator's session whose password was
	// right while admin.require_two_step is set and TOTP is off: it may
	// only set TOTP up.
	stageSetUp
)

// session is one browser that signed in, or is signing in.
type session struct {
	who     api.Identity
	stage   stage
	created time.Time
	seen    time.Time
	// next is the page to go to once a pending session is signed in.
	next string
	// enroll is a TOTP secret offered on the setup page and not yet
	// confirmed, made at enrollAt.
	enroll   []byte
	enrollAt time.Time
	// keyProof is when the session last confirmed one of its user's
	// keys, which adding a second step to an account protected by keys
	// alone asks for.
	keyProof time.Time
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
	// Form is the metadata form to show again as it was typed, or nil.
	Form *typedMetadata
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

// start opens a signed-in session for who and returns its token, which
// the browser sends back in its cookie.
func (s *sessions) start(who api.Identity) (string, error) {
	return s.startAt(who, stageSignedIn, "")
}

// startAt opens a session for who at st, going to next once signed in,
// and returns its token.
func (s *sessions) startAt(who api.Identity, st stage, next string) (string, error) {
	raw := make([]byte, tokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	own := func(ses *session) bool { return role(ses.who) == role(who) }
	if len(s.open) >= maxSessions || s.countOf(own) >= maxAccountSessions {
		s.dropExpired(now)
	}
	if s.countOf(own) >= maxAccountSessions {
		s.dropLeastRecent(own)
	}
	if len(s.open) >= maxSessions {
		busiest := s.busiest()
		s.dropLeastRecent(func(ses *session) bool { return role(ses.who) == busiest })
	}
	s.open[sha256.Sum256([]byte(token))] = &session{who: who, stage: st, next: next, created: now, seen: now}
	return token, nil
}

// get returns the identity and stage of the session with token and
// marks it as used now, or reports false when there is no such session
// or it has expired, in which case it is ended.
func (s *sessions) get(token string) (api.Identity, stage, bool) {
	var who api.Identity
	var st stage
	ok := s.with(token, func(ses *session) { who, st = ses.who, ses.stage })
	return who, st, ok
}

// with calls fn with the session with token, under the store's lock,
// and marks it as used now, or reports false when there is no such
// session or it has expired, in which case it is ended. fn must not
// block.
func (s *sessions) with(token string, fn func(*session)) bool {
	key := sha256.Sum256([]byte(token))
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	ses, ok := s.open[key]
	if !ok {
		return false
	}
	if expired(ses, now) {
		delete(s.open, key)
		return false
	}
	ses.seen = now
	fn(ses)
	return true
}

// enrollSecret returns the TOTP secret the setup page offers the session
// with token, making a new one when it has none or its own has waited
// for enrollLifetime, or reports false when there is no such session.
func (s *sessions) enrollSecret(token string, newSecret func() ([]byte, error)) ([]byte, bool, error) {
	var secret []byte
	var err error
	ok := s.with(token, func(ses *session) {
		if ses.enroll == nil || s.now().Sub(ses.enrollAt) >= enrollLifetime {
			ses.enroll, err = newSecret()
			ses.enrollAt = s.now()
		}
		secret = append([]byte(nil), ses.enroll...)
	})
	return secret, ok, err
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

// endOthers ends every session of who's account but the one with token,
// those that are not signed in yet included, and returns how many there
// were.
func (s *sessions) endOthers(who api.Identity, token string) int {
	keep := sha256.Sum256([]byte(token))
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for key, ses := range s.open {
		if key != keep && role(ses.who) == role(who) {
			delete(s.open, key)
			n++
		}
	}
	return n
}

// count returns how many sessions are open.
func (s *sessions) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.open)
}

// expired reports whether ses has gone unused for sessionIdle or has
// lasted sessionLifetime at now, or, when it is not signed in yet, has
// lasted pendingLifetime.
func expired(ses *session, now time.Time) bool {
	if ses.stage != stageSignedIn && now.Sub(ses.created) >= pendingLifetime {
		return true
	}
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

// countOf returns how many sessions of is true for. s.mu must be held.
func (s *sessions) countOf(of func(*session) bool) int {
	n := 0
	for _, ses := range s.open {
		if of(ses) {
			n++
		}
	}
	return n
}

// busiest returns the role of the account that has the most sessions,
// so that the sessions of mounts' source users, who may each have
// maxAccountSessions, end before those of an account that has few, such
// as the administrator's. s.mu must be held.
func (s *sessions) busiest() string {
	counts := make(map[string]int)
	most, busiest := 0, ""
	for _, ses := range s.open {
		r := role(ses.who)
		counts[r]++
		if counts[r] > most {
			most, busiest = counts[r], r
		}
	}
	return busiest
}

// dropLeastRecent ends the session used least recently of those that of
// is true for. s.mu must be held.
func (s *sessions) dropLeastRecent(of func(*session) bool) {
	var oldest [sha256.Size]byte
	var at time.Time
	first := true
	for key, ses := range s.open {
		if of(ses) && (first || ses.seen.Before(at)) {
			oldest, at, first = key, ses.seen, false
		}
	}
	if !first {
		delete(s.open, oldest)
	}
}

// openSession ends the session with old, if any, opens a signed-in
// session for who in its place, sets its cookie and logs the sign-in,
// with how saying what the second step was. A new token is made so that
// a token seen before the sign-in finished is worth nothing. It returns
// the new token, or answers and returns "".
func (h *Handler) openSession(w http.ResponseWriter, r *http.Request, old string, who api.Identity, how string) string {
	if old != "" {
		h.sessions.end(old)
	}
	token, err := h.sessions.start(who)
	if err != nil {
		h.log.Error("A web admin session could not be opened because no random token could be made.", observe.ID("SW-WEB-SESSION-FAILED"), "remote", r.RemoteAddr, "error", err)
		h.problem(w, r, nil, http.StatusInternalServerError, "Sign-in failed", "No session could be opened; the server's log says why.")
		return ""
	}
	h.setSessionCookie(w, r, token, sessionLifetime)
	h.log.Info("Someone signed in to the web admin.", append(logWho(who, r), "with", how)...)
	return token
}

// setSessionCookie sets the session cookie to token for maxAge.
func (h *Handler) setSessionCookie(w http.ResponseWriter, r *http.Request, token string, maxAge time.Duration) {
	// Secure over TLS, and when server.public_url is https, as behind a
	// proxy that ends TLS: on a plain listener reached directly a Secure
	// cookie would never come back, and the web admin could not be used
	// at all.
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: token, Path: IndexPath, HttpOnly: true, //nolint:gosec // Secure is set as above.
		Secure: r.TLS != nil || h.secureCookie.Load(), SameSite: http.SameSiteStrictMode, MaxAge: int(maxAge.Seconds())})
}

// SetPublicURL tells the pages server.public_url, or "" when it is not
// set: when it is an https address, the session cookie is sent over TLS
// only, even on requests that reach Skywave over plain HTTP from a
// proxy. The pages load cover art stored here from their own address
// instead, as ownArt describes.
func (h *Handler) SetPublicURL(publicURL string) {
	u, err := url.Parse(publicURL)
	h.secureCookie.Store(err == nil && strings.EqualFold(u.Scheme, "https"))
	base := strings.TrimRight(publicURL, "/")
	if err != nil || base == "" || strings.TrimRight(u.Path, "/") != "" {
		// Below a path, a proxy stands between the pages and Skywave's
		// own paths.
		h.artBase.Store(nil)
		return
	}
	h.artBase.Store(&base)
}

// ownArt returns artworkURL without server.public_url when it names cover
// art stored here, so that a page loads it from the address the page
// itself was opened at, over the same connection, whichever port or name
// that is. Other addresses are returned as they are.
func (h *Handler) ownArt(artworkURL string) string {
	if base := h.artBase.Load(); base != nil {
		if path, ok := strings.CutPrefix(artworkURL, *base); ok && strings.HasPrefix(path, artPrefix) {
			return path
		}
	}
	return artworkURL
}

// artPrefix begins the path of every image stored here.
const artPrefix = "/art/"
