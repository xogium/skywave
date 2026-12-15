// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"

	"github.com/xogium/skywave/internal/admin/api"
	"github.com/xogium/skywave/internal/keys"
	"github.com/xogium/skywave/internal/observe"
)

// keyRequest is the JSON body of the requests that start or finish a
// ceremony. Each uses the fields it needs.
type keyRequest struct {
	// Password is asked again before a key is added.
	Password string `json:"password"`
	// Code is a TOTP or recovery code, asked for as well when the
	// account has TOTP.
	Code string `json:"code"`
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

// keyFailed logs a key or passkey that was not accepted, counts it
// toward r's backoff, and answers with a sentence.
func (h *Handler) keyFailed(w http.ResponseWriter, r *http.Request, who *api.Identity, during string, err error) {
	target := ""
	if who != nil {
		target = role(*who)
	}
	h.svc.Failed(r, target)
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
	if errors.Is(err, keys.ErrUnknownPasskey) {
		msg = "This passkey is not registered here any more. Choose another one, and delete this one from the device or password manager that offered it, where it may have the same name as the one that works."
	}
	failJSON(w, http.StatusUnauthorized, msg)
}

// keyBroken logs that a ceremony could not be started or kept, and
// answers 500.
func (h *Handler) keyBroken(w http.ResponseWriter, r *http.Request, err error) {
	h.log.Error("A security key ceremony could not be started in the web admin.", observe.ID("SW-WEB-KEY-START-FAILED"), "remote", r.RemoteAddr, "path", r.URL.Path, "error", err)
	failJSON(w, http.StatusInternalServerError, "The request could not be started; the server's log says why.")
}

// keyStateFailed logs that the state file could not be used and
// answers with JSON.
func (h *Handler) keyStateFailed(w http.ResponseWriter, r *http.Request, err error) {
	h.log.Error("The web admin could not use the state file, so the request was refused.", observe.ID("SW-STATE-FAILED"), "remote", r.RemoteAddr, "path", r.URL.Path, "error", err)
	failJSON(w, http.StatusInternalServerError, "The file where keys are kept could not be read or written; the server's log says why.")
}
