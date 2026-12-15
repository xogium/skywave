// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package web

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/xogium/skywave/internal/admin/api"
	"github.com/xogium/skywave/internal/keys"
	"github.com/xogium/skywave/internal/netx"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/state"
)

// stepSession returns who r's session belongs to and its token, for a
// session waiting for a second step, or answers with JSON.
func (h *Handler) stepSession(w http.ResponseWriter, r *http.Request) (api.Identity, string, bool) {
	who, st, token, ok := h.session(r)
	if !ok || st != stageCode {
		failJSON(w, http.StatusUnauthorized, "The sign-in expired. Start again with your password.")
		return api.Identity{}, "", false
	}
	return who, token, true
}

// stepRefused answers with JSON and reports true when keys may not be
// tried now, as codeRefused says.
func (h *Handler) stepRefused(w http.ResponseWriter, r *http.Request, role string) bool {
	if msg := h.codeRefused(w, r, role); msg != "" {
		failJSON(w, http.StatusTooManyRequests, strings.Replace(msg, "Codes for", "Codes and keys for", 1))
		return true
	}
	return false
}

// ServeKeyStepBegin answers POST /admin/sign-in/key/begin with the
// options to sign in with a key after the password.
func (h *Handler) ServeKeyStepBegin(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.readKeyRequest(w, r); !ok {
		return
	}
	who, token, ok := h.stepSession(w, r)
	if !ok {
		return
	}
	sec, ok := h.keySecurity(w)
	if !ok || h.stepRefused(w, r, role(who)) {
		return
	}
	cur, err := sec.store.Keys(role(who))
	if err != nil {
		h.keyStateFailed(w, r, err)
		return
	}
	if cur == nil {
		failJSON(w, http.StatusConflict, "This account has no security keys. Give a code instead.")
		return
	}
	opts, c, err := sec.rp.BeginLogin(keyAccount(who, cur))
	if err != nil {
		h.keyBroken(w, r, err)
		return
	}
	id, err := h.ceremonies.start(&pending{purpose: purposeSecondStep, ceremony: c, owner: ownerOf(token), account: role(who)})
	if err != nil {
		h.keyBroken(w, r, err)
		return
	}
	answerJSON(w, http.StatusOK, keyAnswer{Ceremony: id, Options: opts})
}

// ServeKeyStep answers POST /admin/sign-in/key, JSON with the ceremony
// and the browser's answer, by signing in when the key is right.
func (h *Handler) ServeKeyStep(w http.ResponseWriter, r *http.Request) {
	req, ok := h.readKeyRequest(w, r)
	if !ok {
		return
	}
	who, token, ok := h.stepSession(w, r)
	if !ok {
		return
	}
	sec, ok := h.keySecurity(w)
	if !ok || h.stepRefused(w, r, role(who)) {
		return
	}
	p, ok := h.ceremonies.take(req.Ceremony, purposeSecondStep, ownerOf(token))
	if !ok {
		failJSON(w, http.StatusConflict, "This request expired or was already used. Try the key again.")
		return
	}
	cur, err := sec.store.Keys(role(who))
	if err != nil {
		h.keyStateFailed(w, r, err)
		return
	}
	if cur == nil {
		failJSON(w, http.StatusConflict, "This account has no security keys any more.")
		return
	}
	k, err := sec.rp.FinishLogin(keyAccount(who, cur), p.ceremony, req.Credential, h.now())
	if err != nil {
		h.keyFailed(w, r, &who, "while signing in", err)
		return
	}
	if err := h.keyUsed(sec.store, role(who), k); err != nil {
		h.keyStateFailed(w, r, err)
		return
	}
	h.locks.succeed(role(who))
	var next string
	h.sessions.with(token, func(ses *session) { next = ses.next })
	if token = h.openSessionJSON(w, r, token, who, "a security key"); token == "" {
		return
	}
	answerJSON(w, http.StatusOK, keyAnswer{Next: next})
}

// keyUsed stores k, a key of role just used, with its new counter.
func (h *Handler) keyUsed(store *state.Store, role string, k state.Key) error {
	return store.UpdateKeys(role, func(cur *state.Keys) (*state.Keys, bool, error) {
		if cur == nil {
			return nil, false, nil
		}
		i := slices.IndexFunc(cur.Keys, func(old state.Key) bool { return old.ID == k.ID })
		if i < 0 {
			return nil, false, nil
		}
		// Another sign-in with the key may have stored a higher counter
		// since this one read it; keeping the higher one keeps a copy
		// that signs with a lower counter from going unnoticed.
		k.SignCount = max(k.SignCount, cur.Keys[i].SignCount)
		cur.Keys[i] = k
		return cur, true, nil
	})
}

// openSessionJSON opens a signed-in session as openSession does, but
// answers a failure with JSON.
func (h *Handler) openSessionJSON(w http.ResponseWriter, r *http.Request, old string, who api.Identity, how string) string {
	if old != "" {
		h.sessions.end(old)
	}
	token, err := h.sessions.start(who)
	if err != nil {
		h.log.Error("A web admin session could not be opened because no random token could be made.", observe.ID("SW-WEB-SESSION-FAILED"), "remote", r.RemoteAddr, "error", err)
		failJSON(w, http.StatusInternalServerError, "No session could be opened; the server's log says why.")
		return ""
	}
	h.setSessionCookie(w, r, token, sessionLifetime)
	h.log.Info("Someone signed in to the web admin.", append(logWho(who, r), "with", how)...)
	return token
}

// ServePasskeyBegin answers POST /admin/sign-in/passkey/begin with the
// options to sign in with a passkey alone.
func (h *Handler) ServePasskeyBegin(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.readKeyRequest(w, r); !ok {
		return
	}
	sec, ok := h.keySecurity(w)
	if !ok || h.passkeyBackedOff(w, r) {
		return
	}
	opts, c, err := sec.rp.BeginPasskeyLogin()
	if err != nil {
		h.keyBroken(w, r, err)
		return
	}
	group, _ := netx.Group(netx.RemoteAddr(r.RemoteAddr))
	id, err := h.ceremonies.start(&pending{purpose: purposePasskey, ceremony: c, group: group})
	if err != nil {
		h.keyBroken(w, r, err)
		return
	}
	answerJSON(w, http.StatusOK, keyAnswer{Ceremony: id, Options: opts})
}

// passkeyBackedOff answers with JSON and reports true while r's address
// is backed off after wrong passwords, codes or keys.
func (h *Handler) passkeyBackedOff(w http.ResponseWriter, r *http.Request) bool {
	if d := h.svc.BackedOff(r); d > 0 {
		secs := int((d + time.Second - 1) / time.Second)
		w.Header().Set("Retry-After", fmt.Sprint(secs))
		failJSON(w, http.StatusTooManyRequests, fmt.Sprintf("Too many wrong passwords, codes or keys came from this address; try again in %d seconds.", secs))
		return true
	}
	return false
}

// ServePasskey answers POST /admin/sign-in/passkey, JSON with the
// ceremony, the page to go to and the browser's answer, by signing in
// the account the passkey belongs to.
func (h *Handler) ServePasskey(w http.ResponseWriter, r *http.Request) {
	req, ok := h.readKeyRequest(w, r)
	if !ok {
		return
	}
	sec, ok := h.keySecurity(w)
	if !ok || h.passkeyBackedOff(w, r) {
		return
	}
	p, ok := h.ceremonies.take(req.Ceremony, purposePasskey, [sha256.Size]byte{})
	if !ok {
		failJSON(w, http.StatusConflict, "This request expired or was already used. Try the passkey again.")
		return
	}
	var who api.Identity
	var signedRole string
	var stateErr error // Why the passkey could not even be looked up.
	lookup := func(userID, keyID string) (keys.Account, string, bool, error) {
		r, k, found, err := sec.store.KeysByUserID(userID)
		stateErr = err
		if err != nil || !found || !slices.ContainsFunc(k.Keys, func(k state.Key) bool { return k.ID == keyID }) {
			return keys.Account{}, "", false, err
		}
		apiRole := r
		if r == state.AdminRole {
			apiRole = ""
		}
		id, ok := h.svc.IdentityOf(apiRole)
		if !ok {
			return keys.Account{}, "", false, fmt.Errorf("the account it belongs to, %q, cannot sign in with a password now", r)
		}
		who, signedRole = id, r
		return keyAccount(id, k), r, true, nil
	}
	_, k, err := sec.rp.FinishPasskeyLogin(p.ceremony, req.Credential, lookup, h.now())
	if stateErr != nil {
		// Nothing says that the passkey is wrong, so it does not count
		// toward the address's backoff.
		h.keyStateFailed(w, r, stateErr)
		return
	}
	if err != nil {
		// An answer that fails its checks names an account anyone can
		// name, so it counts toward the address's backoff only, not
		// toward the account's lock, which would keep its owner out.
		var whoPtr *api.Identity
		if signedRole != "" && !errors.Is(err, keys.ErrInvalidAnswer) {
			whoPtr = &who
		}
		h.keyFailed(w, r, whoPtr, "for a passkey sign-in", err)
		return
	}
	if h.locks.locked(signedRole, h.now()) > 0 {
		failJSON(w, http.StatusTooManyRequests, "Codes and keys for this account are refused for a while, after too many wrong ones.")
		return
	}
	if err := h.keyUsed(sec.store, signedRole, k); err != nil {
		h.keyStateFailed(w, r, err)
		return
	}
	h.locks.succeed(signedRole)
	h.svc.Succeeded(r, signedRole)
	old := ""
	if c, err := r.Cookie(cookieName); err == nil {
		old = c.Value
	}
	if h.openSessionJSON(w, r, old, who, "a passkey") == "" {
		return
	}
	answerJSON(w, http.StatusOK, keyAnswer{Next: safeNext(req.Next)})
}
