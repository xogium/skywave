// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package web

import (
	"fmt"
	"net/http"
	"time"

	"github.com/xogium/skywave/internal/admin/api"
	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/state"
)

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

// endOtherSessions ends the sessions of who's account but the one with
// token, after a second step was added to it or a key removed, as change
// says for the log: they were opened without that step, maybe by someone
// who only knows the password, or maybe with that key. It returns a
// sentence to add to the result shown, empty when there were none.
func (h *Handler) endOtherSessions(r *http.Request, who api.Identity, token, change string) string {
	n := h.sessions.endOthers(who, token)
	if n == 0 {
		return ""
	}
	h.log.Info("The other web admin sessions of an account ended because "+change+".", append(logWho(who, r), "sessions", n)...)
	return " This account was signed out everywhere else."
}

// setUpElsewhere reports whether who's account has a second step
// already, which a session that must set one up cannot have given: it
// was then set up from another session since this one's password was
// given. It ends the session with token in that case.
func (h *Handler) setUpElsewhere(store *state.Store, who api.Identity, token string) (bool, error) {
	k, t, err := secondSteps(store, role(who))
	if err != nil || (k == nil && t == nil) {
		return false, err
	}
	h.sessions.end(token)
	return true, nil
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
	h.svc.Failed(r, role(who))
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
	// Stuck is set when the account has keys only and none can be used,
	// since server.public_url is not set to an address keys work at.
	Stuck bool
}

// keysUnusable says why a user whose only second step is a key cannot
// sign in, and what helps.
const keysUnusable = "This account's second step is a security key, and keys cannot be used now, because server.public_url is not set to an https address, or to an http address on localhost. Set it back to the address the keys were added at, or turn the second step off on the server with skywave reset-two-step."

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
	f.Stuck = k != nil && sec.rp == nil && t == nil
	if f.Stuck {
		f.Error = keysUnusable
	}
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
