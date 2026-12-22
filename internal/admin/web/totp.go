// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package web

import (
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"strings"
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
	// Confirm is set when one of the user's keys must be confirmed
	// before TOTP is turned on, as needsKeyProof says.
	Confirm bool
	// Error says why the last form failed, and Wrong is the ID of the
	// field that it is about, or empty.
	Error, Wrong string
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
	h.showTOTP(w, r, who, token, settingUp, http.StatusOK, "", "", h.sessions.takeFlash(token))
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
// status and, when a form failed, the sentence errText and the ID wrong of
// the field that it is about, if it is about one.
func (h *Handler) showTOTP(w http.ResponseWriter, r *http.Request, who api.Identity, token string, settingUp bool, status int, errText, wrong string, f *flash) {
	sec := h.security.Load()
	page := totpPage{Admin: who.Admin(), SettingUp: settingUp, Error: errText, Wrong: wrong, Required: who.Admin() && sec.requireTwoStep}
	v := view{Title: "Authenticator app", Who: &who, Here: TOTPPath, Flash: f, Failed: errText != "", Data: &page}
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
	if !settingUp {
		if page.Confirm, err = h.confirmNeeded(sec.store, role(who), token); err != nil {
			h.stateFailed(w, r, &who, err)
			return
		}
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
	if settingUp {
		elsewhere, err := h.setUpElsewhere(store, who, token)
		if err != nil {
			h.stateFailed(w, r, &who, err)
			return
		}
		if elsewhere {
			h.signedIn(w, r) // Leads to the sign-in page.
			return
		}
	}
	var secret []byte
	h.sessions.with(token, func(ses *session) {
		if ses.enroll != nil && h.now().Sub(ses.enrollAt) < enrollLifetime {
			secret = append([]byte(nil), ses.enroll...)
		}
	})
	if secret == nil {
		h.showTOTP(w, r, who, token, settingUp, http.StatusConflict, "The key on this page expired. Add the account to your app again with the new key below.", "", nil)
		return
	}
	// A session that must set a second step up gave its password moments
	// ago. Any other session gives it again, as for adding a key, so that
	// someone who takes a session over cannot turn TOTP on with an app of
	// their own and lock the account's owner out.
	if !settingUp {
		need, err := h.confirmNeeded(store, role(who), token)
		if err != nil {
			h.stateFailed(w, r, &who, err)
			return
		}
		if need {
			h.showTOTP(w, r, who, token, settingUp, http.StatusForbidden, "Confirm one of your keys first, with the button on this page, then give the code.", "", nil)
			return
		}
		if status, refusal := h.recheckPassword(w, r, who, r.PostForm.Get("password")); refusal != "" {
			h.showTOTP(w, r, who, token, settingUp, status, refusal, "on-password", nil)
			return
		}
	}
	code, valid := auth.NormalizeTOTPCode(r.PostForm.Get("code"))
	step, right := auth.CheckTOTP(secret, code, h.now(), 0)
	if !valid || !right {
		h.showTOTP(w, r, who, token, settingUp, http.StatusUnprocessableEntity, "The code does not match the key. Check that the app shows the account just added, and that this device's clock is right, then give the code it shows now.", "on-code", nil)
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
	h.sessions.with(token, func(ses *session) { ses.enroll, ses.keyProof = nil, time.Time{} })
	h.log.Info("Someone turned on TOTP for the web admin.", logWho(who, r)...)
	next := TOTPPath
	if settingUp {
		h.sessions.with(token, func(ses *session) { next = ses.next })
		if token = h.openSession(w, r, token, who, "a password, then set up TOTP"); token == "" {
			return
		}
	}
	h.sessions.setFlash(token, &flash{Text: "TOTP is on. From now on, signing in asks for a code from your app after the password." + h.endOtherSessions(r, who, token, "a second step was added to it")})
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
	if !h.recheck(w, r, who, token, store, "while making new recovery codes", "codes-code") {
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
	required := who.Admin() && h.security.Load().requireTwoStep
	const stays = "TOTP stays on, because the configuration sets admin.require_two_step and you have no security key. Add a key first."
	if required {
		k, err := store.Keys(role(who))
		if err != nil {
			h.stateFailed(w, r, &who, err)
			return
		}
		if k == nil || len(k.Keys) == 0 {
			h.done(w, r, token, &flash{Error: true, Text: stays}, TOTPPath)
			return
		}
	}
	if !h.recheck(w, r, who, token, store, "while turning TOTP off", "off-code") {
		return
	}
	// The keys are checked again as TOTP is turned off, since the last
	// one may have been removed meanwhile.
	err := store.UpdateTOTPSeeingKeys(role(who), func(_ *state.TOTP, k *state.Keys) (*state.TOTP, bool, error) {
		if required && (k == nil || len(k.Keys) == 0) {
			return nil, false, errLastSecondStep
		}
		return nil, true, nil
	})
	if errors.Is(err, errLastSecondStep) {
		h.done(w, r, token, &flash{Error: true, Text: stays}, TOTPPath)
		return
	}
	if err != nil {
		h.stateFailed(w, r, &who, err)
		return
	}
	h.log.Info("Someone turned off TOTP for the web admin.", logWho(who, r)...)
	h.done(w, r, token, &flash{Text: "TOTP is off. Signing in now asks only for the password."}, TOTPPath)
}

// recheck checks the code field of a form that changes a TOTP setup,
// so that a session someone else took over cannot change it, and
// reports whether it was right, or answers and reports false. field is the
// ID of the form's code field.
func (h *Handler) recheck(w http.ResponseWriter, r *http.Request, who api.Identity, token string, store *state.Store, during, field string) bool {
	if msg := h.reserveCode(w, r, role(who)); msg != "" {
		h.showTOTP(w, r, who, token, false, http.StatusTooManyRequests, msg, field, nil)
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
		h.showTOTP(w, r, who, token, false, http.StatusUnauthorized, h.wrongCode(r, who, during), field, nil)
		return false
	}
	h.locks.end(role(who), h.now(), false)
	return true
}

// ServeResetTwoStep answers POST /admin/mount/reset-two-step?mount=...,
// for the administrator: without confirm=yes it asks whether to turn
// off the TOTP and remove the keys of the mount's source user, with it
// it does so and ends that user's sessions, which one of those keys may
// have opened.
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
	ask := confirmation{
		Detail: fmt.Sprintf("The source user of %s will sign in to the web admin with the password alone until they set up an authenticator app or a key again. Their recovery codes, security keys and passkeys stop working.", m.Path()),
		Action: actionURL(ResetTwoStepPath, m.Path()), Password: true, Button: "Turn off the second step", Back: back,
	}
	const question = "Turn off the source user's second step?"
	if r.PostForm.Get("confirm") != "yes" {
		h.confirm(w, r, &who, question, ask)
		return
	}
	// Someone who took the administrator's session over must not be
	// able to take a source user's account over too.
	if status, refusal := h.recheckPassword(w, r, who, r.PostForm.Get("password")); refusal != "" {
		ask.Error = refusal
		h.render(w, r, status, "confirm", view{Title: question, Who: &who, Failed: true, Data: ask})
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
	text := fmt.Sprintf("The second step is off for the source user of %s, who now signs in with the password alone.", m.Path())
	// The session with token is the administrator's, so none is kept.
	if n := h.sessions.endOthers(api.Identity{Mount: m.Path()}, token); n > 0 {
		h.log.Info("The web admin sessions of a mount's source user ended because the administrator turned off their second sign-in step.", "mount", m.Path(), "sessions", n)
		text += " They were signed out everywhere."
	}
	h.done(w, r, token, &flash{Text: text}, back)
}
