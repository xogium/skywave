// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package httpstream

import (
	"net/http"
	"strconv"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/observe"
)

// listenerAuthID is the log ID of a listener login refused for wrong
// credentials.
var listenerAuthID = observe.NewMessageID("SW-LISTENER-AUTH-FAILED")

// rememberPrefix starts the key under which listener logins are
// remembered, so that they never share an entry with the source login
// of the same mount and user name.
const rememberPrefix = "listener "

// authorize applies m's access rules to the listener request r. It
// answers a refused listener and reports false, or reports true and
// leaves w untouched. The address lists come first; then, when the mount
// restricts its listeners, one of its methods must accept the listener:
// a signed URL, checked first because it costs one HMAC, or a login.
func (h *Handler) authorize(w http.ResponseWriter, r *http.Request, m *mount.Mount) bool {
	access := m.Access()
	if !access.AllowsAddr(auth.ClientAddr(r)) {
		h.log.Warn("A listener was refused because its address may not play this mount.",
			observe.ID("SW-LISTENER-ADDRESS-REFUSED"), "mount", m.Path(), "remote", r.RemoteAddr)
		reply(w, http.StatusForbidden, "This address may not play this mount.\n")
		return false
	}
	if !access.Restricted() {
		return true
	}
	signed := access.CheckURL(m.Path(), r.URL.Query(), time.Now())
	if signed == auth.URLValid {
		return true
	}
	if access.HasUsers() {
		if user, _, ok := r.BasicAuth(); ok {
			return h.login(w, r, m, access, user)
		}
	}
	if signed != auth.URLUnsigned {
		reason := "its signature is wrong"
		if signed == auth.URLExpired {
			reason = "its signed link has expired"
		}
		h.log.Warn("A listener was refused because "+reason+".",
			observe.ID("SW-LISTENER-URL-REFUSED"), "mount", m.Path(), "remote", r.RemoteAddr)
		reply(w, http.StatusForbidden, "This link has expired or is not valid.\n")
		return false
	}
	if !access.HasUsers() {
		reply(w, http.StatusForbidden, "This mount needs a signed link.\n")
		return false
	}
	// A player first asks without credentials and sends them once it is
	// asked to, so this refusal is not logged.
	w.Header().Set("WWW-Authenticate", `Basic realm="Skywave", charset="UTF-8"`)
	reply(w, http.StatusUnauthorized, "This mount needs a user name and password.\n")
	return false
}

// login checks the Basic credentials of r, which name user, against the
// accounts of access.
func (h *Handler) login(w http.ResponseWriter, r *http.Request, m *mount.Mount, access *auth.Access, user string) bool {
	log := h.log.With("mount", m.Path(), "remote", r.RemoteAddr, "user", user)
	name, hash := access.UserCheck(user)
	if hash == nil {
		log.Warn("A listener gave a wrong user name or password, so it was refused.", listenerAuthID.Attr())
		reply(w, http.StatusUnauthorized, "The user name or password is wrong.\n")
		return false
	}
	// The request's context bounds the check: it ends when the listener
	// disconnects while waiting.
	out := h.verifier.Authenticate(r.Context(), auth.Check{
		Request: r, Client: auth.ClientAddr(r), Mount: rememberPrefix + m.Path(), User: name, Hash: hash,
		Log: log, Subject: "A listener", ID: listenerAuthID,
	})
	switch {
	case out.RetryAfter > 0:
		// Logged once per backoff by Authenticate, not per request.
		w.Header().Set("Retry-After", strconv.Itoa(out.RetryAfterSeconds()))
		reply(w, http.StatusTooManyRequests, auth.BackedOffReply(out.RetryAfterSeconds())+"\n")
		return false
	case !out.Accepted:
		w.Header().Set("WWW-Authenticate", `Basic realm="Skywave", charset="UTF-8"`)
		reply(w, http.StatusUnauthorized, "The user name or password is wrong.\n")
		return false
	}
	return true
}

// reply answers with status and the plain text body.
func reply(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body)) // The client may already be gone; nothing to do.
}
