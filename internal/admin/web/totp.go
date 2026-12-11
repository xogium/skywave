// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package web

import (
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/xogium/skywave/internal/admin/api"
	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/qrsvg"
	"github.com/xogium/skywave/internal/state"
)

// Paths of the TOTP pages and forms.
const (
	// CodePath asks for a TOTP or recovery code after the password.
	CodePath = "/admin/sign-in/code"
	// TOTPPath shows the signed-in user's TOTP setup, or sets it up.
	TOTPPath          = "/admin/totp"
	TOTPOnPath        = "/admin/totp/on"
	TOTPOffPath       = "/admin/totp/off"
	RecoveryCodesPath = "/admin/totp/recovery-codes"
	// ResetTwoStepPath lets the administrator turn off a source user's
	// TOTP.
	ResetTwoStepPath = "/admin/mount/reset-two-step"
)

// totpIssuer names Skywave in authenticator apps.
const totpIssuer = "Skywave"

// Lockout of an account's TOTP after wrong codes.
const (
	// lockAfter is how many wrong codes in a row lock an account's TOTP.
	lockAfter = 5
	// lockFirst is how long the first lock lasts; each further lock
	// lasts twice as long as the one before, up to lockMax.
	lockFirst = 15 * time.Minute
	lockMax   = 24 * time.Hour
	// lockForget is how long after its last wrong code, or the end of
	// its last lock, an account's wrong codes and locks are forgotten,
	// so that occasional typos never add up to a lock. It is as long as
	// the longest lock, so that waiting it out gains a guesser no more
	// codes than the locks allow.
	lockForget = lockMax
)

// lockouts counts wrong TOTP and recovery codes per account. A right
// password clears the address backoff, so without this anyone who knew
// the password could try codes without end. A code is reserved with
// begin before it is checked and counted with end after, so that codes
// checked at the same time count together: however many requests arrive
// at once, no more than lockAfter codes are checked before a lock.
type lockouts struct {
	mu sync.Mutex
	m  map[string]*lockout
}

// lockout is one account's wrong codes.
type lockout struct {
	// wrong counts wrong codes since the last lock or right code.
	wrong int
	// locks counts the locks since the last right code.
	locks int
	until time.Time
	// last is when the last wrong code was counted.
	last time.Time
	// checking counts the codes reserved with begin and not yet ended.
	checking int
}

func newLockouts() *lockouts { return &lockouts{m: make(map[string]*lockout)} }

// locked returns how long role's TOTP stays locked at now, or 0.
func (l *lockouts) locked(role string, now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if lo, ok := l.m[role]; ok && now.Before(lo.until) {
		return lo.until.Sub(now)
	}
	return 0
}

// begin reserves the check of one code for role at now. It returns how
// long role is still locked, when it is, or reports busy when the codes
// being checked, counted as if wrong, would reach a lock; otherwise the
// code may be checked, and end must be called once it has been.
func (l *lockouts) begin(role string, now time.Time) (locked time.Duration, busy bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	lo := l.get(role)
	if now.Before(lo.until) {
		return lo.until.Sub(now), false
	}
	lo.decay(now)
	if lo.wrong+lo.checking >= lockAfter {
		return 0, true
	}
	lo.checking++
	return 0, false
}

// end ends a check begin reserved for role, counting a wrong code when
// wrong is set or forgetting role's wrong codes otherwise. It returns
// how long role is now locked, or 0 when this code did not lock it.
func (l *lockouts) end(role string, now time.Time, wrong bool) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	lo := l.get(role)
	lo.checking = max(lo.checking-1, 0)
	if !wrong {
		lo.wrong, lo.locks, lo.until, lo.last = 0, 0, time.Time{}, time.Time{}
		l.forget(role, lo)
		return 0
	}
	return lo.count(now)
}

// cancel ends a check begin reserved for role without counting it, for
// a code that could not be checked.
func (l *lockouts) cancel(role string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if lo, ok := l.m[role]; ok {
		lo.checking = max(lo.checking-1, 0)
		l.forget(role, lo)
	}
}

// get returns role's entry, adding one. l.mu is held.
func (l *lockouts) get(role string) *lockout {
	lo, ok := l.m[role]
	if !ok {
		lo = &lockout{}
		l.m[role] = lo
	}
	return lo
}

// forget removes role's entry lo when it holds nothing. l.mu is held.
func (l *lockouts) forget(role string, lo *lockout) {
	if lo.wrong == 0 && lo.locks == 0 && lo.checking == 0 {
		delete(l.m, role)
	}
}

// fail counts a wrong code for role at now and returns how long role is
// now locked, or 0 when this code did not lock it.
func (l *lockouts) fail(role string, now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.get(role).count(now)
}

// count counts a wrong code at now and returns how long the account is
// now locked, or 0 when this code did not lock it. The lockouts' mu is
// held.
func (lo *lockout) count(now time.Time) time.Duration {
	lo.decay(now)
	lo.last = now
	lo.wrong++
	if lo.wrong < lockAfter {
		return 0
	}
	lo.wrong = 0
	lo.locks++
	d := lockMax
	if lo.locks <= 7 {
		d = min(lockFirst<<(lo.locks-1), lockMax)
	}
	lo.until = now.Add(d)
	return d
}

// decay forgets the wrong codes and locks when lockForget has passed
// since the last wrong code and the end of the last lock. The lockouts'
// mu is held.
func (lo *lockout) decay(now time.Time) {
	quiet := lo.last
	if lo.until.After(quiet) {
		quiet = lo.until
	}
	if !quiet.IsZero() && now.Sub(quiet) >= lockForget {
		lo.wrong, lo.locks, lo.until, lo.last = 0, 0, time.Time{}, time.Time{}
	}
}

// succeed forgets role's wrong codes.
func (l *lockouts) succeed(role string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if lo, ok := l.m[role]; ok {
		lo.wrong, lo.locks, lo.until, lo.last = 0, 0, time.Time{}, time.Time{}
		l.forget(role, lo)
	}
}

// role returns the state store's role for who.
func role(who api.Identity) string {
	if who.Admin() {
		return state.AdminRole
	}
	return who.Mount
}

// stateFailed logs that the state file could not be used and answers
// with a page that says so.
func (h *Handler) stateFailed(w http.ResponseWriter, r *http.Request, who *api.Identity, err error) {
	h.log.Error("The web admin could not use the state file, so the request was refused.", observe.ID("SW-STATE-FAILED"), "remote", r.RemoteAddr, "path", r.URL.Path, "error", err)
	h.problem(w, r, who, http.StatusInternalServerError, "State file not usable", "The file where TOTP setups are kept could not be read or written; the server's log says why.")
}

// codeCheck is the outcome of checking a TOTP or recovery code.
type codeCheck int

const (
	codeWrong codeCheck = iota
	codeTOTP
	codeRecovery
	// codeNoTOTP means the account has no TOTP any more.
	codeNoTOTP
)

// checkCode checks input, a TOTP code or a recovery code, against
// role's setup. A right TOTP code moves the last step used forward and
// a right recovery code is used up, in the same update as the check, so
// that neither is accepted twice. It returns the setup as it is after
// the check, nil when there is none.
func (h *Handler) checkCode(store *state.Store, role, input string) (codeCheck, *state.TOTP, error) {
	result := codeWrong
	var after *state.TOTP
	err := store.UpdateTOTP(role, func(cur *state.TOTP) (*state.TOTP, bool, error) {
		if cur == nil {
			result = codeNoTOTP
			return nil, false, nil
		}
		after = cur
		if code, ok := auth.NormalizeTOTPCode(input); ok {
			secret, err := auth.DecodeTOTPSecret(cur.Secret)
			if err != nil {
				return nil, false, err
			}
			step, ok := auth.CheckTOTP(secret, code, h.now(), cur.LastStep)
			if !ok {
				return nil, false, nil
			}
			result = codeTOTP
			cur.LastStep = step
			return cur, true, nil
		}
		if code, ok := auth.NormalizeRecoveryCode(input); ok {
			i := auth.MatchRecoveryCode(cur.Recovery, code)
			if i < 0 {
				return nil, false, nil
			}
			result = codeRecovery
			cur.Recovery = append(cur.Recovery[:i], cur.Recovery[i+1:]...)
			return cur, true, nil
		}
		return nil, false, nil
	})
	if err != nil {
		return codeWrong, nil, err
	}
	return result, after, nil
}

// codeRefused says why a code may not even be checked now: the address
// is backed off after wrong passwords or codes, or the account's TOTP
// is locked after wrong codes. It returns an empty string when the code
// may be checked.
func (h *Handler) codeRefused(w http.ResponseWriter, r *http.Request, role string) string {
	if d := h.svc.BackedOff(r); d > 0 {
		secs := int((d + time.Second - 1) / time.Second)
		w.Header().Set("Retry-After", fmt.Sprint(secs))
		return fmt.Sprintf("Too many wrong passwords or codes came from this address; try again in %d seconds.", secs)
	}
	if d := h.locks.locked(role, h.now()); d > 0 {
		return lockedFor(w, d)
	}
	return ""
}

// lockedFor sets Retry-After to d and returns the sentence that says
// codes for the account are refused for d.
func lockedFor(w http.ResponseWriter, d time.Duration) string {
	mins := int((d + time.Minute - 1) / time.Minute)
	w.Header().Set("Retry-After", fmt.Sprint(int((d+time.Second-1)/time.Second)))
	return fmt.Sprintf("Codes for this account are refused for %d more minutes, after too many wrong ones.", mins)
}

// reserveCode reserves the check of a code for role, once the request's
// form has been read, so that the refusals codeRefused gives apply to
// the moment of the check and codes checked at the same time count
// together. It returns the sentence to show when the code may not be
// checked; otherwise the caller must end the reservation with
// h.locks.end or h.locks.cancel.
func (h *Handler) reserveCode(w http.ResponseWriter, r *http.Request, role string) string {
	if msg := h.codeRefused(w, r, role); msg != "" {
		return msg
	}
	d, busy := h.locks.begin(role, h.now())
	switch {
	case d > 0:
		return lockedFor(w, d)
	case busy:
		w.Header().Set("Retry-After", "1")
		return "Other codes for this account are being checked right now; try again in a moment."
	}
	return ""
}

// wrongCode counts and logs a wrong code from r for who, whose check
// reserveCode reserved, and returns the sentence to show.
func (h *Handler) wrongCode(r *http.Request, who api.Identity, during string) string {
	h.svc.Failed(r)
	h.log.Warn("A wrong TOTP or recovery code was given to the web admin "+during+", so it was refused.", append([]any{observe.ID("SW-WEB-TOTP-FAILED")}, logWho(who, r)...)...)
	if d := h.locks.end(role(who), h.now(), true); d > 0 {
		h.log.Warn("Codes for a web admin account are refused for a while after too many wrong ones.", append([]any{observe.ID("SW-WEB-TOTP-LOCKED"), "for", d}, logWho(who, r)...)...)
		return fmt.Sprintf("The code is wrong. After %d wrong codes in a row, codes for this account are refused for %d minutes.", lockAfter, int(d/time.Minute))
	}
	return "The code is wrong. Give the code your authenticator app shows now, or one of your recovery codes."
}

// codeForm is the content of the page that asks for a second step.
type codeForm struct {
	Error string
	// TOTP is set when the account has TOTP, and Keys when it has
	// security keys or passkeys that can be used here.
	TOTP bool
	Keys bool
}

// codeFormFor returns the code page's content for role.
func (h *Handler) codeFormFor(role, errText string) (codeForm, error) {
	f := codeForm{Error: errText}
	sec := h.security.Load()
	if sec.store == nil {
		return f, nil
	}
	k, t, err := secondSteps(sec.store, role)
	if err != nil {
		return f, err
	}
	f.TOTP = t != nil
	f.Keys = k != nil && sec.rp != nil
	return f, nil
}

// ServeCode answers GET /admin/sign-in/code with the form that asks for
// a TOTP or recovery code after the password, and POST by checking the
// code and, when it is right, signing in.
func (h *Handler) ServeCode(w http.ResponseWriter, r *http.Request) {
	if !h.allow(w, r, http.MethodGet, http.MethodHead, http.MethodPost) {
		return
	}
	who, st, token, ok := h.session(r)
	if ok && st == stageSignedIn {
		http.Redirect(w, r, IndexPath, http.StatusSeeOther)
		return
	}
	if !ok || st != stageCode {
		h.signedIn(w, r)
		return
	}
	if r.Method != http.MethodPost {
		form, err := h.codeFormFor(role(who), "")
		if err != nil {
			h.stateFailed(w, r, nil, err)
			return
		}
		h.render(w, r, http.StatusOK, "code", view{Title: "Second step", Script: form.Keys, Data: form})
		return
	}
	failed := func(status int, message string) {
		form, err := h.codeFormFor(role(who), message)
		if err != nil {
			h.stateFailed(w, r, nil, err)
			return
		}
		h.render(w, r, status, "code", view{Title: "Code not accepted", Script: form.Keys, Data: form})
	}
	if msg := h.codeRefused(w, r, role(who)); msg != "" {
		failed(http.StatusTooManyRequests, msg)
		return
	}
	h.svc.LimitBody(w, r, maxSignInForm)
	if err := r.ParseForm(); err != nil {
		failed(http.StatusBadRequest, fmt.Sprintf("The form could not be read: %v.", err))
		return
	}
	// The body may have taken a while to arrive, and other codes may
	// have been checked meanwhile: the refusals apply again now.
	if msg := h.reserveCode(w, r, role(who)); msg != "" {
		failed(http.StatusTooManyRequests, msg)
		return
	}
	store := h.security.Load().store
	result := codeNoTOTP
	var after *state.TOTP
	if store != nil {
		var err error
		result, after, err = h.checkCode(store, role(who), r.PostForm.Get("code"))
		if err != nil {
			h.locks.cancel(role(who))
			h.stateFailed(w, r, nil, err)
			return
		}
	}
	switch result {
	case codeWrong:
		msg := h.wrongCode(r, who, "while signing in")
		if h.locks.locked(role(who), h.now()) > 0 {
			h.sessions.end(token)
		}
		failed(http.StatusUnauthorized, msg)
		return
	case codeNoTOTP:
		h.locks.cancel(role(who))
	default:
		h.locks.end(role(who), h.now(), false)
	}
	// A lock or an expiry may have ended the pending session while the
	// code was being checked; a right code then no longer signs in.
	var next string
	if !h.sessions.with(token, func(ses *session) { next = ses.next }) {
		h.signedIn(w, r)
		return
	}
	switch result {
	case codeRecovery:
		token = h.openSession(w, r, token, who, "a recovery code")
		if token == "" {
			return
		}
		left := len(after.Recovery)
		f := &flash{Text: fmt.Sprintf("You signed in with a recovery code, which cannot be used again. %d recovery codes are left.", left)}
		if left <= 3 {
			f.Items = []string{"Make new recovery codes on the Authenticator app page soon."}
		}
		h.done(w, r, token, f, next)
		return
	case codeTOTP:
		if token = h.openSession(w, r, token, who, "TOTP"); token == "" {
			return
		}
	case codeNoTOTP:
		// TOTP was turned off since the password was given. The
		// password alone is enough only when no key is left either.
		if store != nil {
			k, err := store.Keys(role(who))
			if err != nil {
				h.stateFailed(w, r, nil, err)
				return
			}
			if k != nil {
				failed(http.StatusConflict, "This account has no authenticator app. Use your security key or passkey instead.")
				return
			}
		}
		if token = h.openSession(w, r, token, who, "a password"); token == "" {
			return
		}
	}
	// next came from safeNext when the password was given.
	http.Redirect(w, r, next, http.StatusSeeOther)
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
	setSessionCookie(w, r, token, sessionLifetime)
	h.log.Info("Someone signed in to the web admin.", append(logWho(who, r), "with", how)...)
	return token
}

// setSessionCookie sets the session cookie to token for maxAge.
func setSessionCookie(w http.ResponseWriter, r *http.Request, token string, maxAge time.Duration) {
	// Secure only over TLS: on a plain listener a Secure cookie would
	// never come back, and the web admin could not be used at all.
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: token, Path: IndexPath, HttpOnly: true, //nolint:gosec // Secure is set on TLS connections, as above.
		Secure: r.TLS != nil, SameSite: http.SameSiteStrictMode, MaxAge: int(maxAge.Seconds())})
}

// totpPage is the content of the authenticator app page.
type totpPage struct {
	// NoState is set when the configuration has no state directory.
	NoState bool
	// Admin is set for the administrator.
	Admin bool
	// On describes the TOTP setup in use, or is nil while TOTP is off.
	On *state.TOTP
	// Required is set when admin.require_two_step keeps the administrator
	// from turning TOTP off.
	Required bool
	// SettingUp is set for a session that must set TOTP up before
	// anything else.
	SettingUp bool
	// QR, Key and Link offer a new secret while TOTP is off.
	QR   template.HTML
	Key  string
	Link template.URL
	// Error says why the last form failed.
	Error string
}

// ServeTOTP answers GET /admin/totp with the signed-in user's TOTP
// setup: while it is off, a new secret to add to an app and a form to
// confirm it; while it is on, forms to make new recovery codes and to
// turn it off.
func (h *Handler) ServeTOTP(w http.ResponseWriter, r *http.Request) {
	if !h.allow(w, r, http.MethodGet, http.MethodHead) {
		return
	}
	who, token, settingUp, ok := h.totpSession(w, r)
	if !ok {
		return
	}
	h.showTOTP(w, r, who, token, settingUp, http.StatusOK, "", h.sessions.takeFlash(token))
}

// totpSession returns who r's session belongs to and its token, for a
// signed-in session or one that must set TOTP up, which settingUp
// reports, or redirects and reports false.
func (h *Handler) totpSession(w http.ResponseWriter, r *http.Request) (who api.Identity, token string, settingUp, ok bool) {
	who, st, token, ok := h.session(r)
	if ok && st == stageSetUp {
		return who, token, true, true
	}
	who, token, ok = h.signedIn(w, r)
	return who, token, false, ok
}

// showTOTP answers with the authenticator app page for who, with
// status and the sentence errText when a form failed.
func (h *Handler) showTOTP(w http.ResponseWriter, r *http.Request, who api.Identity, token string, settingUp bool, status int, errText string, f *flash) {
	sec := h.security.Load()
	page := totpPage{Admin: who.Admin(), SettingUp: settingUp, Error: errText, Required: who.Admin() && sec.requireTwoStep}
	v := view{Title: "Authenticator app", Who: &who, Here: TOTPPath, Flash: f, Data: &page}
	if settingUp {
		v.Title = "Set up an authenticator app"
	}
	if sec.store == nil {
		page.NoState = true
		h.render(w, r, status, "totp", v)
		return
	}
	cur, err := sec.store.TOTP(role(who))
	if err != nil {
		h.stateFailed(w, r, &who, err)
		return
	}
	if cur != nil {
		page.On = cur
		h.render(w, r, status, "totp", v)
		return
	}
	secret, ok, err := h.sessions.enrollSecret(token, auth.NewTOTPSecret)
	if err != nil || !ok {
		h.log.Error("A TOTP secret could not be made for the web admin.", observe.ID("SW-WEB-TOTP-SECRET-FAILED"), "remote", r.RemoteAddr, "error", err)
		h.problem(w, r, &who, http.StatusInternalServerError, "No secret", "No TOTP secret could be made; the server's log says why.")
		return
	}
	uri := auth.TOTPURI(secret, totpIssuer, accountName(who, r))
	qr, err := qrsvg.Encode(uri, "QR code of the link above, for an authenticator app to scan")
	if err != nil {
		h.log.Error("The QR code of a TOTP secret could not be drawn.", observe.ID("SW-WEB-PAGE-FAILED"), "page", "totp", "path", r.URL.Path, "error", err)
		qr = ""
	}
	page.QR = template.HTML(qr) //nolint:gosec // qrsvg builds the element itself and escapes its label.
	page.Key = groupKey(auth.EncodeTOTPSecret(secret))
	page.Link = template.URL(uri) //nolint:gosec // An otpauth: URI built from a random secret and escaped names.
	h.render(w, r, status, "totp", v)
}

// accountName names who's account in authenticator apps, with the
// server's host so that accounts on several servers can be told apart.
func accountName(who api.Identity, r *http.Request) string {
	host := r.Host
	if len(host) > 253 || !utf8.ValidString(host) || strings.ContainsAny(host, "/?#@ ") {
		host = ""
	}
	name := who.User
	if !who.Admin() {
		name += " " + who.Mount
	}
	if host != "" {
		name += " at " + host
	}
	return name
}

// groupKey writes key in groups of four characters, to be easier to
// read out and type.
func groupKey(key string) string {
	var b strings.Builder
	for i := 0; i < len(key); i += 4 {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(key[i:min(i+4, len(key))])
	}
	return b.String()
}

// codesPage is the content of the page that shows new recovery codes.
type codesPage struct {
	Codes []string
	// Next is where to go on from the page.
	Next string
}

// totpForm checks a POST to one of the TOTP forms and reads its body.
// It returns who, the session token, whether the session must still set
// TOTP up, and the state store, or answers and reports false.
func (h *Handler) totpForm(w http.ResponseWriter, r *http.Request) (api.Identity, string, bool, *state.Store, bool) {
	if !h.allow(w, r, http.MethodPost) {
		return api.Identity{}, "", false, nil, false
	}
	who, token, settingUp, ok := h.totpSession(w, r)
	if !ok || !h.readForm(w, r, &who) {
		return who, "", false, nil, false
	}
	store := h.security.Load().store
	if store == nil {
		h.problem(w, r, &who, http.StatusConflict, "No state directory", "Authenticator apps need server.state_dir in the configuration, and it is not set.")
		return who, "", false, nil, false
	}
	return who, token, settingUp, store, true
}

// ServeTOTPOn answers POST /admin/totp/on by checking the code field
// against the secret the setup page offered and, when it is right,
// turning TOTP on and showing new recovery codes once.
func (h *Handler) ServeTOTPOn(w http.ResponseWriter, r *http.Request) {
	who, token, settingUp, store, ok := h.totpForm(w, r)
	if !ok {
		return
	}
	var secret []byte
	h.sessions.with(token, func(ses *session) {
		if ses.enroll != nil && h.now().Sub(ses.enrollAt) < enrollLifetime {
			secret = append([]byte(nil), ses.enroll...)
		}
	})
	if secret == nil {
		h.showTOTP(w, r, who, token, settingUp, http.StatusConflict, "The key on this page expired. Add the account to your app again with the new key below.", nil)
		return
	}
	code, valid := auth.NormalizeTOTPCode(r.PostForm.Get("code"))
	step, right := auth.CheckTOTP(secret, code, h.now(), 0)
	if !valid || !right {
		h.showTOTP(w, r, who, token, settingUp, http.StatusUnprocessableEntity, "The code does not match the key. Check that the app shows the account just added, and that this device's clock is right, then give the code it shows now.", nil)
		return
	}
	codes, hashes, err := auth.NewRecoveryCodes()
	if err != nil {
		h.stateFailed(w, r, &who, err)
		return
	}
	errOn := errors.New("TOTP is already on")
	err = store.UpdateTOTP(role(who), func(cur *state.TOTP) (*state.TOTP, bool, error) {
		if cur != nil {
			return nil, false, errOn
		}
		return &state.TOTP{Secret: auth.EncodeTOTPSecret(secret), LastStep: step, Recovery: hashes, Since: h.now().UTC()}, true, nil
	})
	if errors.Is(err, errOn) {
		h.done(w, r, token, &flash{Error: true, Text: "TOTP was already turned on, from another page."}, TOTPPath)
		return
	}
	if err != nil {
		h.stateFailed(w, r, &who, err)
		return
	}
	h.sessions.with(token, func(ses *session) { ses.enroll = nil })
	h.log.Info("Someone turned on TOTP for the web admin.", logWho(who, r)...)
	next := TOTPPath
	if settingUp {
		h.sessions.with(token, func(ses *session) { next = ses.next })
		if token = h.openSession(w, r, token, who, "a password, then set up TOTP"); token == "" {
			return
		}
	}
	h.sessions.setFlash(token, &flash{Text: "TOTP is on. From now on, signing in asks for a code from your app after the password."})
	h.render(w, r, http.StatusOK, "codes", view{Title: "Save your recovery codes", Who: &who, Data: codesPage{Codes: codes, Next: next}})
}

// ServeRecoveryCodes answers POST /admin/totp/recovery-codes by
// checking the code field and, when it is right, replacing the
// recovery codes with new ones, shown once.
func (h *Handler) ServeRecoveryCodes(w http.ResponseWriter, r *http.Request) {
	who, token, settingUp, store, ok := h.totpForm(w, r)
	if !ok {
		return
	}
	if settingUp {
		http.Redirect(w, r, TOTPPath, http.StatusSeeOther)
		return
	}
	if !h.recheck(w, r, who, token, store, "while making new recovery codes") {
		return
	}
	codes, hashes, err := auth.NewRecoveryCodes()
	if err != nil {
		h.stateFailed(w, r, &who, err)
		return
	}
	err = store.UpdateTOTP(role(who), func(cur *state.TOTP) (*state.TOTP, bool, error) {
		if cur == nil {
			return nil, false, nil
		}
		cur.Recovery = hashes
		return cur, true, nil
	})
	if err != nil {
		h.stateFailed(w, r, &who, err)
		return
	}
	h.log.Info("Someone made new recovery codes for the web admin.", logWho(who, r)...)
	h.sessions.setFlash(token, &flash{Text: "New recovery codes were made. The old ones no longer work."})
	h.render(w, r, http.StatusOK, "codes", view{Title: "Save your recovery codes", Who: &who, Data: codesPage{Codes: codes, Next: TOTPPath}})
}

// ServeTOTPOff answers POST /admin/totp/off by checking the code field
// and, when it is right, turning TOTP off.
func (h *Handler) ServeTOTPOff(w http.ResponseWriter, r *http.Request) {
	who, token, settingUp, store, ok := h.totpForm(w, r)
	if !ok {
		return
	}
	if settingUp {
		http.Redirect(w, r, TOTPPath, http.StatusSeeOther)
		return
	}
	if who.Admin() && h.security.Load().requireTwoStep {
		k, err := store.Keys(role(who))
		if err != nil {
			h.stateFailed(w, r, &who, err)
			return
		}
		if k == nil {
			h.done(w, r, token, &flash{Error: true, Text: "TOTP stays on, because the configuration sets admin.require_two_step and you have no security key. Add a key first."}, TOTPPath)
			return
		}
	}
	if !h.recheck(w, r, who, token, store, "while turning TOTP off") {
		return
	}
	if err := store.UpdateTOTP(role(who), func(*state.TOTP) (*state.TOTP, bool, error) { return nil, true, nil }); err != nil {
		h.stateFailed(w, r, &who, err)
		return
	}
	h.log.Info("Someone turned off TOTP for the web admin.", logWho(who, r)...)
	h.done(w, r, token, &flash{Text: "TOTP is off. Signing in now asks only for the password."}, TOTPPath)
}

// recheck checks the code field of a form that changes a TOTP setup,
// so that a session someone else took over cannot change it, and
// reports whether it was right, or answers and reports false.
func (h *Handler) recheck(w http.ResponseWriter, r *http.Request, who api.Identity, token string, store *state.Store, during string) bool {
	if msg := h.reserveCode(w, r, role(who)); msg != "" {
		h.showTOTP(w, r, who, token, false, http.StatusTooManyRequests, msg, nil)
		return false
	}
	result, _, err := h.checkCode(store, role(who), r.PostForm.Get("code"))
	if err != nil {
		h.locks.cancel(role(who))
		h.stateFailed(w, r, &who, err)
		return false
	}
	switch result {
	case codeNoTOTP:
		h.locks.cancel(role(who))
		h.done(w, r, token, &flash{Error: true, Text: "TOTP is already off."}, TOTPPath)
		return false
	case codeWrong:
		h.showTOTP(w, r, who, token, false, http.StatusUnauthorized, h.wrongCode(r, who, during), nil)
		return false
	}
	h.locks.end(role(who), h.now(), false)
	return true
}

// ServeResetTwoStep answers POST /admin/mount/reset-two-step?mount=...,
// for the administrator: without confirm=yes it asks whether to turn
// off the TOTP and remove the keys of the mount's source user, with it
// it does so.
func (h *Handler) ServeResetTwoStep(w http.ResponseWriter, r *http.Request) {
	who, token, m, ok := h.action(w, r, true, true)
	if !ok || !h.readForm(w, r, &who) {
		return
	}
	back := mountURL(m.Path())
	store := h.security.Load().store
	if store == nil {
		h.done(w, r, token, &flash{Error: true, Text: "There is no second step to turn off, because server.state_dir is not set."}, back)
		return
	}
	if r.PostForm.Get("confirm") != "yes" {
		h.confirm(w, r, &who, "Turn off the source user's second step?", confirmation{
			Detail: fmt.Sprintf("The source user of %s will sign in to the web admin with the password alone until they set up an authenticator app or a key again. Their recovery codes, security keys and passkeys stop working.", m.Path()),
			Action: actionURL(ResetTwoStepPath, m.Path()), Button: "Turn off the second step", Back: back,
		})
		return
	}
	hadTOTP, hadKeys, err := store.ResetTwoStep(m.Path())
	if err != nil {
		h.stateFailed(w, r, &who, err)
		return
	}
	if !hadTOTP && !hadKeys {
		h.done(w, r, token, &flash{Error: true, Text: fmt.Sprintf("The source user of %s has no second step to turn off.", m.Path())}, back)
		return
	}
	h.log.Info("The administrator turned off the second sign-in step of a mount's source user in the web admin.", "user", who.User, "mount", m.Path(), "remote", r.RemoteAddr, "totp", hadTOTP, "keys", hadKeys)
	h.done(w, r, token, &flash{Text: fmt.Sprintf("The second step is off for the source user of %s, who now signs in with the password alone.", m.Path())}, back)
}
