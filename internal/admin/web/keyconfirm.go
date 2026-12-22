// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package web

import (
	"net/http"
	"time"

	"github.com/xogium/skywave/internal/admin/api"
	"github.com/xogium/skywave/internal/state"
)

// keyProofLifetime is how long a key confirmed on the Security keys or
// Authenticator app page lets its session add a second step or remove a
// key.
const keyProofLifetime = 5 * time.Minute

// needsKeyProof reports whether adding a second step to role, or
// removing one of its keys, asks for one of its keys first. That is so
// when role has keys and no TOTP: a TOTP account is asked for a code, but
// nothing else a keys-only account has, so someone who took over a
// session and knew the password could otherwise add a second step of
// their own, or remove the owner's keys, and sign in without them.
func needsKeyProof(store *state.Store, role string) (bool, error) {
	k, t, err := secondSteps(store, role)
	if err != nil {
		return false, err
	}
	return t == nil && k != nil && len(k.Keys) > 0, nil
}

// keyProven reports whether the session with token confirmed one of
// its user's keys within keyProofLifetime.
func (h *Handler) keyProven(token string) bool {
	proven := false
	h.sessions.with(token, func(ses *session) {
		proven = !ses.keyProof.IsZero() && h.now().Sub(ses.keyProof) < keyProofLifetime
	})
	return proven
}

// spendKeyProof forgets that the session with token confirmed a key,
// once it made the change the key was confirmed for.
func (h *Handler) spendKeyProof(token string) {
	h.sessions.with(token, func(ses *session) { ses.keyProof = time.Time{} })
}

// confirmNeeded reports whether the session with token must confirm
// one of role's keys before it changes its second steps, as
// needsKeyProof says.
func (h *Handler) confirmNeeded(store *state.Store, role string, token string) (bool, error) {
	need, err := needsKeyProof(store, role)
	if err != nil || !need {
		return false, err
	}
	return !h.keyProven(token), nil
}

// keyConfirmed reports whether the session with token may start adding
// a key, as confirmNeeded says, or answers with JSON and reports false.
func (h *Handler) keyConfirmed(w http.ResponseWriter, r *http.Request, store *state.Store, who api.Identity, token string) bool {
	need, err := h.confirmNeeded(store, role(who), token)
	if err != nil {
		h.keyStateFailed(w, r, err)
		return false
	}
	if need {
		failJSON(w, http.StatusForbidden, "Confirm one of your keys first, with the button above, then add the new one.")
		return false
	}
	return true
}

// ServeKeyConfirmBegin answers POST /admin/keys/confirm/begin, with an
// empty JSON object as the body, with the options to confirm one of the
// signed-in user's keys.
func (h *Handler) ServeKeyConfirmBegin(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.readKeyRequest(w, r); !ok {
		return
	}
	who, token, settingUp, ok := h.keySession(w, r)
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
	if settingUp || cur == nil || len(cur.Keys) == 0 {
		failJSON(w, http.StatusConflict, "You have no security keys or passkeys to confirm.")
		return
	}
	opts, c, err := sec.rp.BeginLogin(keyAccount(who, cur))
	if err != nil {
		h.keyBroken(w, r, err)
		return
	}
	id, err := h.ceremonies.start(&pending{purpose: purposeConfirm, ceremony: c, owner: ownerOf(token), account: role(who)})
	if err != nil {
		h.keyBroken(w, r, err)
		return
	}
	answerJSON(w, http.StatusOK, keyAnswer{Ceremony: id, Options: opts})
}

// ServeKeyConfirm answers POST /admin/keys/confirm, JSON with the
// ceremony and the browser's answer, by letting the session add a
// second step or remove a key for keyProofLifetime when the key is right.
func (h *Handler) ServeKeyConfirm(w http.ResponseWriter, r *http.Request) {
	req, ok := h.readKeyRequest(w, r)
	if !ok {
		return
	}
	who, token, _, ok := h.keySession(w, r)
	if !ok {
		return
	}
	sec, ok := h.keySecurity(w)
	if !ok || h.stepRefused(w, r, role(who)) {
		return
	}
	p, ok := h.ceremonies.take(req.Ceremony, purposeConfirm, ownerOf(token))
	if !ok {
		failJSON(w, http.StatusConflict, "This request expired or was already used. Try the key again.")
		return
	}
	cur, err := sec.store.Keys(role(who))
	if err != nil {
		h.keyStateFailed(w, r, err)
		return
	}
	if cur == nil || len(cur.Keys) == 0 {
		failJSON(w, http.StatusConflict, "You have no security keys or passkeys any more.")
		return
	}
	k, err := sec.rp.FinishLogin(keyAccount(who, cur), p.ceremony, req.Credential, h.now())
	if err != nil {
		h.keyFailed(w, r, &who, "while confirming a key", err)
		return
	}
	if err := h.keyUsed(sec.store, role(who), k); err != nil {
		h.keyStateFailed(w, r, err)
		return
	}
	h.locks.succeed(role(who))
	h.sessions.with(token, func(ses *session) {
		ses.keyProof = h.now()
		ses.flash = &flash{Text: "Your key " + k.Name + " is confirmed. Add a second step, or remove a key, within 5 minutes."}
	})
	answerJSON(w, http.StatusOK, keyAnswer{})
}
