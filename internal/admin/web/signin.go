// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package web

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/xogium/skywave/internal/admin/api"
	"github.com/xogium/skywave/internal/observe"
)

// signInForm is the content of the sign-in page.
type signInForm struct {
	// Error says why the last attempt failed, or is empty.
	Error string
	// SignedOut is set right after signing out.
	SignedOut bool
	// Ended is set when something was sent after the session had ended.
	Ended bool
	// User and Mount refill the form after a failed attempt; the
	// password never comes back.
	User  string
	Mount string
	// Next is the page to return to after signing in.
	Next string
	// Passkeys is set when passkeys can sign in.
	Passkeys bool
}

// endedParam is the query parameter that has the sign-in page say that the
// session ended before what was sent could be carried out.
const endedParam = "session-ended"

// safeNext returns next when it is a path of the web admin that is safe
// to redirect to after signing in, and IndexPath otherwise. Anything
// that could lead off the site, such as //host or a scheme, is refused,
// as is anything outside /admin/.
func safeNext(next string) string {
	if next == "" || len(next) > 2048 || !utf8.ValidString(next) || strings.ContainsAny(next, "\\\r\n\t") {
		return IndexPath
	}
	u, err := url.Parse(next)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil || u.Opaque != "" {
		return IndexPath
	}
	if !strings.HasPrefix(u.Path, IndexPath) || strings.HasPrefix(next, "//") || u.Path == SignInPath || u.Path == SignOutPath {
		return IndexPath
	}
	// The path is returned as it was escaped, and /admin%2Fx is no path
	// under /admin/, though it decodes to one.
	if !strings.HasPrefix(u.EscapedPath(), IndexPath) {
		return IndexPath
	}
	for _, seg := range strings.Split(u.Path, "/") {
		if seg == ".." || seg == "." {
			return IndexPath
		}
	}
	return u.RequestURI()
}

// ServeSignIn answers GET /admin/sign-in with the sign-in form, and
// POST /admin/sign-in by checking the form's credentials and, when they
// are right, opening a session and returning to the page the form names.
func (h *Handler) ServeSignIn(w http.ResponseWriter, r *http.Request) {
	if !h.allow(w, r, http.MethodGet, http.MethodHead, http.MethodPost) {
		return
	}
	if r.Method != http.MethodPost {
		next := safeNext(r.URL.Query().Get("next"))
		if _, _, ok := h.identity(r); ok {
			http.Redirect(w, r, next, http.StatusSeeOther) //nolint:gosec // safeNext keeps next within /admin/.
			return
		}
		h.render(w, r, http.StatusOK, "signin", view{Title: "Sign in", Script: h.passkeys(), Data: signInForm{Next: next, SignedOut: r.URL.Query().Has("signed-out"), Ended: r.URL.Query().Has(endedParam), Passkeys: h.passkeys()}})
		return
	}
	h.svc.LimitBody(w, r, maxSignInForm)
	if err := r.ParseForm(); err != nil {
		if api.IsBodyTimeout(err) {
			w.Header().Set("Connection", "close")
			h.problem(w, r, nil, http.StatusRequestTimeout, "Sign-in timed out", "The sign-in form was not sent in time. Go back and try again.")
			return
		}
		h.problem(w, r, nil, http.StatusBadRequest, "Sign-in failed", fmt.Sprintf("The sign-in form could not be read: %v.", err))
		return
	}
	form := signInForm{User: r.PostForm.Get("user"), Mount: strings.TrimSpace(r.PostForm.Get("mount")), Next: safeNext(r.PostForm.Get("next")), Passkeys: h.passkeys()}
	failed := func(status int, message string) {
		form.Error = message
		h.render(w, r, status, "signin", view{Title: "Sign-in failed", Script: form.Passkeys, Data: form})
	}
	if !utf8.ValidString(form.User) || !utf8.ValidString(form.Mount) {
		form.User, form.Mount = "", ""
		failed(http.StatusBadRequest, "The form's fields must be valid UTF-8 text.")
		return
	}
	var m = h.svc.Mount(form.Mount)
	if form.Mount != "" && m == nil {
		failed(http.StatusUnauthorized, fmt.Sprintf("There is no mount at %s. Leave the mount field empty to sign in as the administrator.", form.Mount))
		return
	}
	who, refused := h.svc.SignIn(r, m, form.User, r.PostForm.Get("password"))
	if refused != nil {
		refused.SetHeaders(w.Header())
		w.Header().Del("WWW-Authenticate") // The form, not the browser's dialog, asks again.
		failed(refused.Status, signInRefusal(refused))
		return
	}
	// The password was right. A second step follows when the account
	// has TOTP or keys, or when the administrator must set one up.
	sec := h.security.Load()
	next := stageSignedIn
	stuck := false // The account has keys only, and they cannot be used.
	if sec.store != nil {
		k, t, err := secondSteps(sec.store, role(who))
		if err != nil {
			h.stateFailed(w, r, nil, err)
			return
		}
		switch {
		case t != nil || k != nil:
			next = stageCode
			stuck = t == nil && sec.rp == nil
		case who.Admin() && sec.requireTwoStep:
			next = stageSetUp
		}
	}
	if next == stageSignedIn {
		if h.openSession(w, r, "", who, "a password") != "" {
			http.Redirect(w, r, form.Next, http.StatusSeeOther)
		}
		return
	}
	token, err := h.sessions.startAt(who, next, form.Next)
	if err != nil {
		h.log.Error("A web admin session could not be opened because no random token could be made.", observe.ID("SW-WEB-SESSION-FAILED"), "remote", r.RemoteAddr, "error", err)
		h.problem(w, r, nil, http.StatusInternalServerError, "Sign-in failed", "No session could be opened; the server's log says why.")
		return
	}
	h.setSessionCookie(w, r, token, pendingLifetime)
	if next == stageCode {
		if stuck {
			h.log.Warn("The right password was given to the web admin, but the account's only second step is a security key, and keys cannot be used without an https server.public_url, so the user cannot sign in.", append([]any{observe.ID("SW-WEB-KEYS-UNUSABLE")}, logWho(who, r)...)...)
		}
		http.Redirect(w, r, CodePath, http.StatusSeeOther)
		return
	}
	h.log.Info("The administrator gave the right password and must now set up TOTP or a security key for the web admin, as admin.require_two_step asks.", logWho(who, r)...)
	http.Redirect(w, r, TOTPPath, http.StatusSeeOther)
}

// passkeys reports whether passkeys can sign in.
func (h *Handler) passkeys() bool {
	sec := h.security.Load()
	return sec.store != nil && sec.rp != nil
}

// signInRefusal returns the sentence the sign-in form shows for f.
func signInRefusal(f *api.Refusal) string {
	switch f.Status {
	case http.StatusUnauthorized:
		return "The user name or password is wrong."
	case http.StatusForbidden:
		return "Signing in as the administrator is not enabled, because the configuration has no admin.password_hash. A source user can sign in by giving the mount's path."
	}
	return f.Message
}

// ServeSignOut answers POST /admin/sign-out by ending the session and
// showing the sign-in page.
func (h *Handler) ServeSignOut(w http.ResponseWriter, r *http.Request) {
	if !h.allow(w, r, http.MethodPost) {
		return
	}
	if who, st, token, ok := h.session(r); ok {
		h.sessions.end(token)
		if st == stageSignedIn {
			h.log.Info("Someone signed out of the web admin.", logWho(who, r)...)
		}
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: IndexPath, HttpOnly: true, //nolint:gosec // Secure is set on TLS connections, as when signing in.
		Secure: r.TLS != nil, SameSite: http.SameSiteStrictMode, MaxAge: -1})
	http.Redirect(w, r, SignInPath+"?signed-out", http.StatusSeeOther)
}

// logWho returns the log fields that say who signed in, from where: the
// user, the mount for a source user, and the client's address.
func logWho(who api.Identity, r *http.Request) []any {
	if who.Admin() {
		return []any{"user", who.User, "remote", r.RemoteAddr}
	}
	return []any{"user", who.User, "mount", who.Mount, "remote", r.RemoteAddr}
}
