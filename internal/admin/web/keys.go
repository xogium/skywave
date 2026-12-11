// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package web

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/xogium/skywave/internal/admin/api"
	"github.com/xogium/skywave/internal/keys"
	"github.com/xogium/skywave/internal/netx"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/state"
)

// Paths of the security key and passkey pages. The paths that start or
// finish a WebAuthn ceremony take and answer JSON, for the page's
// script.
const (
	// KeysPath lists the signed-in user's keys and adds or removes them.
	KeysPath         = "/admin/keys"
	KeyBeginPath     = "/admin/keys/begin"
	KeyAddPath       = "/admin/keys/add"
	KeyRemovePath    = "/admin/keys/remove"
	KeyStepBeginPath = "/admin/sign-in/key/begin"
	KeyStepPath      = "/admin/sign-in/key"
	PasskeyBeginPath = "/admin/sign-in/passkey/begin" //nolint:gosec // A path, not a credential.
	PasskeyPath      = "/admin/sign-in/passkey"       //nolint:gosec // A path, not a credential.
)

const (
	// maxKeyBody is the largest JSON body a ceremony accepts. A
	// browser's answer is a few kilobytes at most.
	maxKeyBody = 64 << 10
	// ceremonyLifetime is how long a started ceremony may be finished.
	ceremonyLifetime = 5 * time.Minute
	// maxCeremonies is how many ceremonies of each kind are kept at
	// once: those of a session, and passkey sign-ins, which anyone may
	// start. Starting one more of a kind drops the oldest of that kind,
	// so that passkey sign-ins can never crowd out a session's.
	maxCeremonies = 1000
	// maxPasskeysPerAddress is how many passkey sign-ins one address
	// group may have started at once; starting one more drops its
	// oldest, so that one client cannot crowd out others' sign-ins.
	maxPasskeysPerAddress = 16
)

// purpose is what a ceremony is for.
type purpose int

const (
	purposeRegister purpose = iota + 1
	purposeSecondStep
	purposePasskey
)

// pending is a WebAuthn ceremony started and not yet finished.
type pending struct {
	purpose  purpose
	ceremony keys.Ceremony
	// owner is the SHA-256 of the session token that started it, or
	// zero for a passkey sign-in, which has no session yet.
	owner [sha256.Size]byte
	// userID is the WebAuthn user handle a registration was started
	// with, for an account that had no keys yet.
	userID string
	// passkey is set when a registration adds a passkey.
	passkey bool
	// group is the address group that started a passkey sign-in, or
	// the zero Prefix.
	group netip.Prefix
	at    time.Time
}

// anonymous reports whether p is a passkey sign-in, which has no
// session.
func (p *pending) anonymous() bool { return p.owner == [sha256.Size]byte{} }

// ceremonies holds the pending ceremonies by the SHA-256 of their IDs.
// An ID is used once: taking it removes it, right or wrong.
type ceremonies struct {
	mu sync.Mutex
	m  map[[sha256.Size]byte]*pending
	// owned and anonymous count the ceremonies of sessions and the
	// passkey sign-ins in m, and groups the passkey sign-ins of each
	// address group that has any.
	owned, anonymous int
	groups           map[netip.Prefix]int
	now              func() time.Time
}

func newCeremonies(now func() time.Time) *ceremonies {
	return &ceremonies{m: make(map[[sha256.Size]byte]*pending), groups: make(map[netip.Prefix]int), now: now}
}

// remove deletes the ceremony under key, which m holds, and uncounts
// it. c.mu is held.
func (c *ceremonies) remove(key [sha256.Size]byte) {
	p := c.m[key]
	delete(c.m, key)
	if !p.anonymous() {
		c.owned--
		return
	}
	c.anonymous--
	if p.group.IsValid() {
		if c.groups[p.group]--; c.groups[p.group] <= 0 {
			delete(c.groups, p.group)
		}
	}
}

// full reports whether c holds maxCeremonies passkey sign-ins, when
// anon is true, or ceremonies of sessions otherwise. c.mu is held.
func (c *ceremonies) full(anon bool) bool {
	if anon {
		return c.anonymous >= maxCeremonies
	}
	return c.owned >= maxCeremonies
}

// evictOldest removes the oldest ceremony for which match is true, if
// any. c.mu is held.
func (c *ceremonies) evictOldest(match func(*pending) bool) {
	var oldest [sha256.Size]byte
	found := false
	for k, v := range c.m {
		if match(v) && (!found || v.at.Before(c.m[oldest].at)) {
			oldest, found = k, true
		}
	}
	if found {
		c.remove(oldest)
	}
}

// start keeps p and returns its new ID.
func (c *ceremonies) start(p *pending) (string, error) {
	raw := make([]byte, tokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("making a ceremony ID: %w", err)
	}
	id := base64.RawURLEncoding.EncodeToString(raw)
	now := c.now()
	p.at = now
	c.mu.Lock()
	defer c.mu.Unlock()
	anon := p.anonymous()
	if anon && p.group.IsValid() && c.groups[p.group] >= maxPasskeysPerAddress {
		c.evictOldest(func(v *pending) bool { return v.anonymous() && v.group == p.group })
	}
	if c.full(anon) {
		for k, v := range c.m {
			if now.Sub(v.at) >= ceremonyLifetime {
				c.remove(k)
			}
		}
		if c.full(anon) {
			c.evictOldest(func(v *pending) bool { return v.anonymous() == anon })
		}
	}
	c.m[sha256.Sum256([]byte(id))] = p
	if !anon {
		c.owned++
	} else {
		c.anonymous++
		if p.group.IsValid() {
			c.groups[p.group]++
		}
	}
	return id, nil
}

// take removes and returns the ceremony with id, when it is for want,
// belongs to owner and has not expired.
func (c *ceremonies) take(id string, want purpose, owner [sha256.Size]byte) (*pending, bool) {
	key := sha256.Sum256([]byte(id))
	c.mu.Lock()
	defer c.mu.Unlock()
	p, ok := c.m[key]
	if !ok {
		return nil, false
	}
	c.remove(key)
	if p.purpose != want || p.owner != owner || c.now().Sub(p.at) >= ceremonyLifetime {
		return nil, false
	}
	return p, true
}

// ownerOf returns the owner of ceremonies started by the session with
// token.
func ownerOf(token string) [sha256.Size]byte { return sha256.Sum256([]byte(token)) }

// keyRequest is the JSON body of the requests that start or finish a
// ceremony. Each uses the fields it needs.
type keyRequest struct {
	// Password is asked again before a key is added.
	Password string `json:"password"`
	// Passkey asks to add a passkey rather than a security key.
	Passkey bool `json:"passkey"`
	// Ceremony is the ID the start of the ceremony answered with.
	Ceremony string `json:"ceremony"`
	// Name names a key being added.
	Name string `json:"name"`
	// Next is the page to go to after a passkey sign-in.
	Next string `json:"next"`
	// Credential is the browser's answer, as PublicKeyCredential's
	// toJSON gives it.
	Credential json.RawMessage `json:"credential"`
}

// keyAnswer is the JSON body of an answer to the script.
type keyAnswer struct {
	// Ceremony and Options start a ceremony: the ID to send back and
	// the options for navigator.credentials.
	Ceremony string          `json:"ceremony,omitempty"`
	Options  json.RawMessage `json:"options,omitempty"`
	// Next is the page to go to once a ceremony is finished.
	Next string `json:"next,omitempty"`
	// Error says why the request failed.
	Error string `json:"error,omitempty"`
}

// answerJSON answers with status and a.
func answerJSON(w http.ResponseWriter, status int, a keyAnswer) {
	body, err := json.Marshal(a)
	if err != nil {
		http.Error(w, "The answer could not be encoded.", http.StatusInternalServerError)
		return
	}
	hd := w.Header()
	hd.Set("Content-Type", "application/json")
	hd.Set("Cache-Control", "no-store")
	hd.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = w.Write(body) // The client may already be gone; nothing to do.
}

// failJSON answers with status and the sentence message.
func failJSON(w http.ResponseWriter, status int, message string) {
	answerJSON(w, status, keyAnswer{Error: message})
}

// readKeyRequest checks that r is a POST of JSON and reads it, or
// answers and reports false. Only JSON is taken, which a form on
// another site cannot send.
func (h *Handler) readKeyRequest(w http.ResponseWriter, r *http.Request) (keyRequest, bool) {
	var req keyRequest
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		failJSON(w, http.StatusMethodNotAllowed, r.URL.Path+" accepts only POST.")
		return req, false
	}
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		failJSON(w, http.StatusUnsupportedMediaType, r.URL.Path+" accepts only application/json.")
		return req, false
	}
	h.svc.LimitBody(w, r, maxKeyBody)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		if api.IsBodyTimeout(err) {
			w.Header().Set("Connection", "close")
		}
		failJSON(w, http.StatusBadRequest, fmt.Sprintf("The request could not be read: %v.", err))
		return req, false
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		failJSON(w, http.StatusBadRequest, fmt.Sprintf("The request is not the JSON expected: %v.", err))
		return req, false
	}
	return req, true
}

// keySecurity returns the state store and relying party, or answers
// and reports false when keys cannot be used.
func (h *Handler) keySecurity(w http.ResponseWriter) (*security, bool) {
	sec := h.security.Load()
	switch {
	case sec.store == nil:
		failJSON(w, http.StatusConflict, "Security keys need server.state_dir in the configuration, and it is not set.")
		return nil, false
	case sec.rp == nil:
		failJSON(w, http.StatusConflict, "Security keys need server.public_url set to an https address, or to an http address on localhost.")
		return nil, false
	}
	return sec, true
}

// keyAccount returns who's keys as an account authenticators see.
func keyAccount(who api.Identity, k *state.Keys) keys.Account {
	name := who.User
	if !who.Admin() {
		name += " " + who.Mount
	}
	return keys.Account{Name: name, Keys: k}
}

// keyFailed logs a key or passkey that was not accepted, counts it
// toward r's backoff, and answers with a sentence.
func (h *Handler) keyFailed(w http.ResponseWriter, r *http.Request, who *api.Identity, during string, err error) {
	h.svc.Failed(r)
	fields := []any{"remote", r.RemoteAddr}
	if who != nil {
		fields = logWho(*who, r)
		if d := h.locks.fail(role(*who), h.now()); d > 0 {
			h.log.Warn("Codes and keys for a web admin account are refused for a while after too many wrong ones.", append([]any{observe.ID("SW-WEB-TOTP-LOCKED"), "for", d}, logWho(*who, r)...)...)
		}
	}
	h.log.Warn("A security key or passkey was not accepted by the web admin "+during+".", append(append([]any{observe.ID("SW-WEB-KEY-FAILED")}, fields...), "error", err)...)
	msg := "The key was not accepted. Try again, or use another key."
	if errors.Is(err, keys.ErrCloned) {
		msg = "The key was not accepted, because it may have been copied. Use another way to sign in, and remove this key."
	}
	failJSON(w, http.StatusUnauthorized, msg)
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
		page.Full = len(page.Keys) >= state.MaxKeys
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
	// A session that must set a second step up gave its password moments
	// ago. Any other session gives it again, so that someone who takes
	// a session over cannot add a key of their own and keep the account.
	if !settingUp && !h.passwordAgain(w, r, who, req.Password) {
		return
	}
	cur, err := sec.store.Keys(role(who))
	if err != nil {
		h.log.Error("The web admin could not use the state file, so the request was refused.", observe.ID("SW-STATE-FAILED"), "remote", r.RemoteAddr, "path", r.URL.Path, "error", err)
		failJSON(w, http.StatusInternalServerError, "The file where keys are kept could not be read; the server's log says why.")
		return
	}
	userID := ""
	if cur == nil {
		if userID, err = keys.NewUserID(); err != nil {
			h.keyBroken(w, r, err)
			return
		}
		cur = &state.Keys{UserID: userID}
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
	id, err := h.ceremonies.start(&pending{purpose: purposeRegister, ceremony: c, owner: ownerOf(token), userID: userID, passkey: req.Passkey})
	if err != nil {
		h.keyBroken(w, r, err)
		return
	}
	answerJSON(w, http.StatusOK, keyAnswer{Ceremony: id, Options: opts})
}

// passwordAgain checks password against who's, or answers and reports
// false.
func (h *Handler) passwordAgain(w http.ResponseWriter, r *http.Request, who api.Identity, password string) bool {
	m := h.svc.Mount(who.Mount)
	if !who.Admin() && m == nil {
		failJSON(w, http.StatusUnauthorized, "Your mount is gone. Sign in again.")
		return false
	}
	again, refused := h.svc.SignIn(r, m, who.User, password)
	if refused != nil {
		refused.SetHeaders(w.Header())
		w.Header().Del("WWW-Authenticate")
		failJSON(w, refused.Status, signInRefusal(refused))
		return false
	}
	if again.Admin() != who.Admin() || again.Mount != who.Mount || again.User != who.User {
		failJSON(w, http.StatusUnauthorized, "The user name or password is wrong.")
		return false
	}
	return true
}

// keyBroken logs that a ceremony could not be started or kept, and
// answers 500.
func (h *Handler) keyBroken(w http.ResponseWriter, r *http.Request, err error) {
	h.log.Error("A security key ceremony could not be started in the web admin.", observe.ID("SW-WEB-KEY-START-FAILED"), "remote", r.RemoteAddr, "path", r.URL.Path, "error", err)
	failJSON(w, http.StatusInternalServerError, "The request could not be started; the server's log says why.")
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
	p, ok := h.ceremonies.take(req.Ceremony, purposeRegister, ownerOf(token))
	if !ok {
		failJSON(w, http.StatusConflict, "This request expired or was already used. Start again.")
		return
	}
	cur, err := sec.store.Keys(role(who))
	if err != nil {
		h.keyStateFailed(w, r, err)
		return
	}
	if cur == nil {
		cur = &state.Keys{UserID: p.userID}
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
		if now == nil {
			if p.userID == "" {
				return nil, false, errKeyChanged
			}
			now = &state.Keys{UserID: p.userID}
		}
		if now.UserID != cur.UserID || len(now.Keys) >= state.MaxKeys {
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
	h.sessions.setFlash(token, &flash{Text: text})
	answerJSON(w, http.StatusOK, keyAnswer{Next: next})
}

// keyStateFailed logs that the state file could not be used and
// answers with JSON.
func (h *Handler) keyStateFailed(w http.ResponseWriter, r *http.Request, err error) {
	h.log.Error("The web admin could not use the state file, so the request was refused.", observe.ID("SW-STATE-FAILED"), "remote", r.RemoteAddr, "path", r.URL.Path, "error", err)
	failJSON(w, http.StatusInternalServerError, "The file where keys are kept could not be read or written; the server's log says why.")
}

// ServeKeyRemove answers POST /admin/keys/remove with the form field
// id: without confirm=yes it asks whether to remove the key, with it it
// does so.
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
		h.done(w, r, token, &flash{Error: true, Text: "The last key stays, because the configuration sets admin.require_two_step and you have no authenticator app. Add another key, or an authenticator app, first."}, KeysPath)
		return
	}
	if r.PostForm.Get("confirm") != "yes" {
		h.confirm(w, r, &who, "Remove the key "+name+"?", confirmation{
			Detail: "It will no longer sign in to this account. You can add it again later.",
			Action: KeyRemovePath, Fields: map[string]string{"id": id}, Button: "Remove the key", Back: KeysPath,
		})
		return
	}
	err = sec.store.UpdateKeys(role(who), func(now *state.Keys) (*state.Keys, bool, error) {
		if now == nil {
			return nil, false, nil
		}
		now.Keys = slices.DeleteFunc(now.Keys, func(k state.Key) bool { return k.ID == id })
		return now, true, nil
	})
	if err != nil {
		h.stateFailed(w, r, &who, err)
		return
	}
	h.log.Info("Someone removed a security key or passkey from the web admin.", append(logWho(who, r), "key", name)...)
	h.done(w, r, token, &flash{Text: "The key " + name + " was removed."}, KeysPath)
}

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
	id, err := h.ceremonies.start(&pending{purpose: purposeSecondStep, ceremony: c, owner: ownerOf(token)})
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
	setSessionCookie(w, r, token, sessionLifetime)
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
	lookup := func(userID string) (keys.Account, string, bool, error) {
		r, k, found, err := sec.store.KeysByUserID(userID)
		if err != nil || !found {
			return keys.Account{}, "", false, err
		}
		apiRole := r
		if r == state.AdminRole {
			apiRole = ""
		}
		id, ok := h.svc.IdentityOf(apiRole)
		if !ok {
			return keys.Account{}, "", false, nil
		}
		who, signedRole = id, r
		return keyAccount(id, k), r, true, nil
	}
	_, k, err := sec.rp.FinishPasskeyLogin(p.ceremony, req.Credential, lookup, h.now())
	if err != nil {
		var whoPtr *api.Identity
		if signedRole != "" {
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
	h.svc.Succeeded(r)
	old := ""
	if c, err := r.Cookie(cookieName); err == nil {
		old = c.Value
	}
	if h.openSessionJSON(w, r, old, who, "a passkey") == "" {
		return
	}
	answerJSON(w, http.StatusOK, keyAnswer{Next: safeNext(req.Next)})
}
