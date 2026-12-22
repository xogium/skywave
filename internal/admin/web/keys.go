// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package web

import (
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/xogium/skywave/internal/admin/api"
	"github.com/xogium/skywave/internal/keys"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/state"
)

// lastKeyStays says why the administrator's last key cannot be removed.
const lastKeyStays = "The last key stays, because the configuration sets admin.require_two_step and you have no authenticator app. Add another key, or an authenticator app, first."

// errLastSecondStep is what an update of the state file returns when it
// would leave the administrator without a second step while
// admin.require_two_step is set.
var errLastSecondStep = errors.New("the change would leave the administrator without a second step, which admin.require_two_step requires")

// Paths of the security key and passkey pages. The paths that start or
// finish a WebAuthn ceremony take and answer JSON, for the page's
// script.
const (
	// KeysPath lists the signed-in user's keys and adds or removes them.
	KeysPath      = "/admin/keys"
	KeyBeginPath  = "/admin/keys/begin"
	KeyAddPath    = "/admin/keys/add"
	KeyRemovePath = "/admin/keys/remove"
	// KeyConfirmBeginPath and KeyConfirmPath confirm one of the user's
	// keys before a second step is added.
	KeyConfirmBeginPath = "/admin/keys/confirm/begin"
	KeyConfirmPath      = "/admin/keys/confirm"
	KeyStepBeginPath    = "/admin/sign-in/key/begin"
	KeyStepPath         = "/admin/sign-in/key"
	PasskeyBeginPath    = "/admin/sign-in/passkey/begin" //nolint:gosec // A path, not a credential.
	PasskeyPath         = "/admin/sign-in/passkey"       //nolint:gosec // A path, not a credential.
)

// keyAccount returns who's keys as an account authenticators see.
func keyAccount(who api.Identity, k *state.Keys) keys.Account {
	name := who.User
	if !who.Admin() {
		name += " " + who.Mount
	}
	return keys.Account{Name: name, Keys: k}
}

// keysPage is the content of the security keys page.
type keysPage struct {
	// NoState and Unavailable are set when keys cannot be used: there
	// is no state directory, or server.public_url does not allow them.
	NoState     bool
	Unavailable bool
	// Admin is set for the administrator.
	Admin bool
	// Keys are the user's keys.
	Keys []state.Key
	// Full is set when no more keys may be added.
	Full bool
	// Last is set when the only key may not be removed, because
	// admin.require_two_step needs it.
	Last bool
	// SettingUp is set for a session that must set up a second step
	// before anything else.
	SettingUp bool
	// TOTP is set when adding a key asks for a code, because the user
	// has TOTP.
	TOTP bool
	// Confirm is set when one of the user's keys must be confirmed
	// before another is added or one is removed, as needsKeyProof says.
	Confirm bool
	// Origins are the addresses keys work at, server.public_url's first.
	Origins []string
	// Next is the page a passkey sign-in or new key leads to.
	Next string
}

// ServeKeys answers GET /admin/keys with the signed-in user's security
// keys and passkeys, and the forms that add and remove them.
func (h *Handler) ServeKeys(w http.ResponseWriter, r *http.Request) {
	if !h.allow(w, r, http.MethodGet, http.MethodHead) {
		return
	}
	who, token, settingUp, ok := h.totpSession(w, r)
	if !ok {
		return
	}
	sec := h.security.Load()
	page := keysPage{Admin: who.Admin(), SettingUp: settingUp, NoState: sec.store == nil, Unavailable: sec.rp == nil}
	v := view{Title: "Security keys and passkeys", Who: &who, Here: KeysPath, Flash: h.sessions.takeFlash(token), Data: &page}
	if settingUp {
		v.Title = "Add a security key or passkey"
	}
	if sec.rp != nil {
		page.Origins = sec.rp.Origins()
	}
	if sec.store != nil {
		k, t, err := secondSteps(sec.store, role(who))
		if err != nil {
			h.stateFailed(w, r, &who, err)
			return
		}
		if k != nil {
			page.Keys = k.Keys
		}
		page.TOTP = t != nil
		page.Full = len(page.Keys) >= state.MaxKeys
		page.Confirm = !settingUp && t == nil && len(page.Keys) > 0 && !h.keyProven(token)
		page.Last = who.Admin() && sec.requireTwoStep && t == nil && len(page.Keys) == 1
	}
	h.render(w, r, http.StatusOK, "keys", v)
}

// secondSteps returns role's keys and TOTP setup, either nil.
func secondSteps(store *state.Store, role string) (*state.Keys, *state.TOTP, error) {
	k, err := store.Keys(role)
	if err != nil {
		return nil, nil, err
	}
	t, err := store.TOTP(role)
	if err != nil {
		return nil, nil, err
	}
	return k, t, nil
}

// keySession returns who r's session belongs to and its token, for a
// signed-in session or one that must set a second step up, or answers
// with JSON and reports false.
func (h *Handler) keySession(w http.ResponseWriter, r *http.Request) (api.Identity, string, bool, bool) {
	who, st, token, ok := h.session(r)
	if !ok || (st != stageSignedIn && st != stageSetUp) {
		failJSON(w, http.StatusUnauthorized, "You are not signed in any more. Sign in again.")
		return api.Identity{}, "", false, false
	}
	return who, token, st == stageSetUp, true
}

// ServeKeyBegin answers POST /admin/keys/begin, JSON with the password
// and whether to add a passkey, with the options to create a key.
func (h *Handler) ServeKeyBegin(w http.ResponseWriter, r *http.Request) {
	req, ok := h.readKeyRequest(w, r)
	if !ok {
		return
	}
	who, token, settingUp, ok := h.keySession(w, r)
	if !ok {
		return
	}
	sec, ok := h.keySecurity(w)
	if !ok {
		return
	}
	if settingUp && !h.maySetUp(w, r, sec.store, who, token) {
		return
	}
	if !settingUp && !h.keyConfirmed(w, r, sec.store, who, token) {
		return
	}
	// A session that must set a second step up gave its password moments
	// ago. Any other session gives it again, so that someone who takes
	// a session over cannot add a key of their own and keep the account.
	if !settingUp && (!h.passwordAgain(w, r, who, req.Password) || !h.codeAgain(w, r, who, sec.store, req.Code)) {
		return
	}
	cur, err := sec.store.KeysForAdding(role(who), keys.NewUserID)
	if err != nil {
		h.keyStateFailed(w, r, err)
		return
	}
	if len(cur.Keys) >= state.MaxKeys {
		failJSON(w, http.StatusConflict, fmt.Sprintf("You have %d keys, the most allowed. Remove one first.", state.MaxKeys))
		return
	}
	opts, c, err := sec.rp.BeginRegistration(keyAccount(who, cur), req.Passkey)
	if err != nil {
		h.keyBroken(w, r, err)
		return
	}
	id, err := h.ceremonies.start(&pending{purpose: purposeRegister, ceremony: c, owner: ownerOf(token), account: role(who), passkey: req.Passkey})
	if err != nil {
		h.keyBroken(w, r, err)
		return
	}
	answerJSON(w, http.StatusOK, keyAnswer{Ceremony: id, Options: opts})
}

// maySetUp reports whether the session with token, which must set a
// second step up, may still do so with a key, or answers and reports
// false.
func (h *Handler) maySetUp(w http.ResponseWriter, r *http.Request, store *state.Store, who api.Identity, token string) bool {
	elsewhere, err := h.setUpElsewhere(store, who, token)
	switch {
	case err != nil:
		h.keyStateFailed(w, r, err)
		return false
	case elsewhere:
		failJSON(w, http.StatusConflict, "This account got a second step from another browser meanwhile. Sign in again.")
		return false
	}
	return true
}

// passwordAgain checks password against who's, or answers and reports
// false.
func (h *Handler) passwordAgain(w http.ResponseWriter, r *http.Request, who api.Identity, password string) bool {
	status, refusal := h.recheckPassword(w, r, who, password)
	if refusal != "" {
		failJSON(w, status, refusal)
	}
	return refusal == ""
}

// recheckPassword checks password against who's, as a sign-in does. It
// returns an empty sentence when it is right; otherwise the status and
// the sentence to answer with, having set the headers that go with them.
func (h *Handler) recheckPassword(w http.ResponseWriter, r *http.Request, who api.Identity, password string) (int, string) {
	m := h.svc.Mount(who.Mount)
	if !who.Admin() && m == nil {
		return http.StatusUnauthorized, "Your mount is gone. Sign in again."
	}
	again, refused := h.svc.SignIn(r, m, who.User, password)
	if refused != nil {
		refused.SetHeaders(w.Header())
		w.Header().Del("WWW-Authenticate")
		return refused.Status, signInRefusal(refused)
	}
	if again.Admin() != who.Admin() || again.Mount != who.Mount || again.User != who.User {
		return http.StatusUnauthorized, "The user name or password is wrong."
	}
	return http.StatusOK, ""
}

// codeAgain checks code, a TOTP or recovery code, when who has TOTP, or
// answers and reports false: a passkey signs in without one, so nobody
// may add it who could not have signed in.
func (h *Handler) codeAgain(w http.ResponseWriter, r *http.Request, who api.Identity, store *state.Store, code string) bool {
	status, refusal, err := h.recheckCode(w, r, who, store, code, "while adding a key")
	switch {
	case err != nil:
		h.keyStateFailed(w, r, err)
	case refusal != "":
		failJSON(w, status, refusal)
	}
	return err == nil && refusal == ""
}

// recheckCode checks code, a TOTP or recovery code, when who has TOTP.
// It returns an empty sentence when the code is right or none is needed;
// otherwise the status and the sentence to answer with, having set the
// headers that go with them. during says what the code was given for.
func (h *Handler) recheckCode(w http.ResponseWriter, r *http.Request, who api.Identity, store *state.Store, code, during string) (int, string, error) {
	t, err := store.TOTP(role(who))
	if err != nil || t == nil {
		return http.StatusOK, "", err
	}
	if msg := h.reserveCode(w, r, role(who)); msg != "" {
		return http.StatusTooManyRequests, msg, nil
	}
	result, _, err := h.checkCode(store, role(who), code)
	switch {
	case err != nil:
		h.locks.cancel(role(who))
		return http.StatusOK, "", err
	case result == codeWrong:
		return http.StatusUnauthorized, h.wrongCode(r, who, during), nil
	case result == codeNoTOTP:
		h.locks.cancel(role(who)) // It was turned off a moment ago.
	default:
		h.locks.end(role(who), h.now(), false)
	}
	return http.StatusOK, "", nil
}

// errKeyChanged is returned from a state update whose check failed.
var errKeyChanged = errors.New("the keys changed")

// ServeKeyAdd answers POST /admin/keys/add, JSON with the ceremony, a
// name and the browser's answer, by adding the new key.
func (h *Handler) ServeKeyAdd(w http.ResponseWriter, r *http.Request) {
	req, ok := h.readKeyRequest(w, r)
	if !ok {
		return
	}
	who, token, settingUp, ok := h.keySession(w, r)
	if !ok {
		return
	}
	sec, ok := h.keySecurity(w)
	if !ok {
		return
	}
	if settingUp && !h.maySetUp(w, r, sec.store, who, token) {
		return
	}
	p, ok := h.ceremonies.take(req.Ceremony, purposeRegister, ownerOf(token))
	if !ok {
		failJSON(w, http.StatusConflict, "This request expired or was already used. Start again.")
		return
	}
	cur, err := sec.store.KeysForAdding(role(who), keys.NewUserID)
	if err != nil {
		h.keyStateFailed(w, r, err)
		return
	}
	k, err := sec.rp.FinishRegistration(keyAccount(who, cur), p.ceremony, req.Credential, req.Name, h.now())
	if err != nil {
		if state.CheckKeyName(req.Name) != nil {
			failJSON(w, http.StatusUnprocessableEntity, fmt.Sprintf("Give the key a name of 1 to %d characters, without line breaks.", state.MaxKeyName))
			return
		}
		h.log.Warn("A new security key or passkey was not accepted by the web admin.", append(append([]any{observe.ID("SW-WEB-KEY-FAILED")}, logWho(who, r)...), "error", err)...)
		failJSON(w, http.StatusUnprocessableEntity, "The key's answer was not accepted, so it was not added. Try again, or use another key.")
		return
	}
	err = sec.store.UpdateKeys(role(who), func(now *state.Keys) (*state.Keys, bool, error) {
		if now == nil || now.UserID != cur.UserID || len(now.Keys) >= state.MaxKeys {
			return nil, false, errKeyChanged
		}
		now.Keys = append(now.Keys, k)
		return now, true, nil
	})
	if errors.Is(err, errKeyChanged) {
		failJSON(w, http.StatusConflict, "Your keys changed on another page while this one was added. Start again.")
		return
	}
	if err != nil {
		h.keyStateFailed(w, r, err)
		return
	}
	if !settingUp {
		h.spendKeyProof(token)
	}
	kind := "security key"
	if k.Passkey {
		kind = "passkey"
	}
	h.log.Info("Someone added a "+kind+" to the web admin.", append(logWho(who, r), "key", k.Name)...)
	next := KeysPath
	if settingUp {
		h.sessions.with(token, func(ses *session) { next = ses.next })
		if token = h.openSession(w, r, token, who, "a password, then added a "+kind); token == "" {
			return
		}
	}
	text := fmt.Sprintf("The security key %s was added. Signing in now asks for it, or for another second step, after the password.", k.Name)
	if k.Passkey {
		text = fmt.Sprintf("The passkey %s was added. You can sign in with it alone, from the sign-in page.", k.Name)
	}
	h.sessions.setFlash(token, &flash{Text: text + h.endOtherSessions(r, who, token, "a second step was added to it")})
	answerJSON(w, http.StatusOK, keyAnswer{Next: next})
}

// ServeKeyRemove answers POST /admin/keys/remove with the form field
// id: without confirm=yes it asks whether to remove the key, for the
// password, and for a code when the user has TOTP; with it it checks
// them, removes the key and ends the account's other sessions, which that
// key may have opened. A user without TOTP must have confirmed a key, as
// needsKeyProof says.
func (h *Handler) ServeKeyRemove(w http.ResponseWriter, r *http.Request) {
	if !h.allow(w, r, http.MethodPost) {
		return
	}
	who, token, ok := h.signedIn(w, r)
	if !ok || !h.readForm(w, r, &who) {
		return
	}
	sec := h.security.Load()
	if sec.store == nil {
		h.done(w, r, token, &flash{Error: true, Text: "There are no keys to remove, because server.state_dir is not set."}, KeysPath)
		return
	}
	id := r.PostForm.Get("id")
	cur, t, err := secondSteps(sec.store, role(who))
	if err != nil {
		h.stateFailed(w, r, &who, err)
		return
	}
	var name string
	if cur != nil {
		if i := slices.IndexFunc(cur.Keys, func(k state.Key) bool { return k.ID == id }); i >= 0 {
			name = cur.Keys[i].Name
		}
	}
	if name == "" {
		h.done(w, r, token, &flash{Error: true, Text: "That key is not one of yours any more."}, KeysPath)
		return
	}
	if who.Admin() && sec.requireTwoStep && t == nil && len(cur.Keys) == 1 {
		h.done(w, r, token, &flash{Error: true, Text: lastKeyStays}, KeysPath)
		return
	}
	if t == nil && !h.keyProven(token) {
		h.done(w, r, token, &flash{Error: true, Text: "Confirm one of your keys first, with the button Confirm with a key, then remove the key " + name + "."}, KeysPath)
		return
	}
	ask := confirmation{
		Detail: "It will no longer sign in to this account. You can add it again later.",
		Action: KeyRemovePath, Fields: map[string]string{"id": id}, Password: true, Code: t != nil, Button: "Remove the key", Back: KeysPath,
	}
	question := view{Title: "Remove the key " + name + "?", Who: &who}
	if r.PostForm.Get("confirm") != "yes" {
		question.Data = ask
		h.render(w, r, http.StatusOK, "confirm", question)
		return
	}
	// A key may be the account's only second step, so someone who took
	// the session over must not be able to remove it.
	if status, refusal := h.recheckPassword(w, r, who, r.PostForm.Get("password")); refusal != "" {
		ask.Error = refusal
		question.Data, question.Failed = ask, true
		h.render(w, r, status, "confirm", question)
		return
	}
	status, refusal, err := h.recheckCode(w, r, who, sec.store, r.PostForm.Get("code"), "while removing a key")
	if err != nil {
		h.stateFailed(w, r, &who, err)
		return
	}
	if refusal != "" {
		ask.Error, ask.CodeWrong = refusal, true
		question.Data, question.Failed = ask, true
		h.render(w, r, status, "confirm", question)
		return
	}
	// TOTP is checked again as the key is removed, since it may have
	// been turned off meanwhile.
	err = sec.store.UpdateKeysSeeingTOTP(role(who), func(now *state.Keys, t *state.TOTP) (*state.Keys, bool, error) {
		if now == nil {
			return nil, false, nil
		}
		now.Keys = slices.DeleteFunc(now.Keys, func(k state.Key) bool { return k.ID == id })
		if who.Admin() && sec.requireTwoStep && t == nil && len(now.Keys) == 0 {
			return nil, false, errLastSecondStep
		}
		return now, true, nil
	})
	if errors.Is(err, errLastSecondStep) {
		h.done(w, r, token, &flash{Error: true, Text: lastKeyStays}, KeysPath)
		return
	}
	if err != nil {
		h.stateFailed(w, r, &who, err)
		return
	}
	h.spendKeyProof(token)
	h.log.Info("Someone removed a security key or passkey from the web admin.", append(logWho(who, r), "key", name)...)
	h.done(w, r, token, &flash{Text: "The key " + name + " was removed." + h.endOtherSessions(r, who, token, "a key was removed from it")}, KeysPath)
}
