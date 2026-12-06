// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package icecastcompat serves the administration endpoints that
// Icecast-compatible sources and tools use, as described in Icecast's
// user documentation. In this version that is the metadata update.
package icecastcompat

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/observe"
)

// MetadataPath is the path of the metadata update endpoint.
const MetadataPath = "/admin/metadata"

// authTimeout bounds the wait for a free password verification.
const authTimeout = 10 * time.Second

// Handler serves the Icecast-compatible administration endpoints.
type Handler struct {
	verifier *auth.Verifier
	mounts   *mount.Registry
	log      *slog.Logger
}

// NewHandler returns a Handler for the mounts in mounts that checks
// passwords with verifier.
func NewHandler(verifier *auth.Verifier, mounts *mount.Registry, log *slog.Logger) *Handler {
	return &Handler{verifier: verifier, mounts: mounts, log: log}
}

// ServeMetadata handles GET /admin/metadata?mount=...&mode=updinfo&song=...,
// which sets the title of the mount's current source. The request must
// carry the mount's source user name and password in Basic auth.
func (h *Handler) ServeMetadata(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		reply(w, http.StatusMethodNotAllowed, "Metadata updates use GET.")
		return
	}
	q := r.URL.Query()
	path := q.Get("mount")
	log := h.log.With("mount", path, "remote", r.RemoteAddr, "user_agent", r.UserAgent())
	refuse := func(status int, reason string) {
		log.Warn("A metadata update was refused.", observe.ID("SW-METADATA-REFUSED"), "status", status, "reason", reason)
		reply(w, status, reason)
	}
	song, hasSong := q["song"]
	switch {
	case path == "":
		refuse(http.StatusBadRequest, "The mount parameter is missing.")
		return
	case q.Get("mode") != "updinfo":
		refuse(http.StatusBadRequest, "The mode parameter must be updinfo.")
		return
	case !hasSong:
		refuse(http.StatusBadRequest, "The song parameter is missing.")
		return
	}
	m := h.mounts.Lookup(path)
	if m == nil {
		refuse(http.StatusNotFound, "There is no mount at this path.")
		return
	}
	if !h.authenticate(r, m, log) {
		w.Header().Set("WWW-Authenticate", `Basic realm="Skywave", charset="UTF-8"`)
		reply(w, http.StatusUnauthorized, "The user name or password is wrong.")
		return
	}
	charset := q.Get("charset")
	title, ok := decode(song[0], charset)
	if !ok {
		refuse(http.StatusBadRequest, "The charset parameter names a character set Skywave does not support; send UTF-8 or ISO-8859-1.")
		return
	}
	session := m.Current()
	if session == nil {
		refuse(http.StatusConflict, "The mount has no source, so it has no title to update.")
		return
	}
	title = meta.Clean(title)
	if cur := session.Metadata(); cur == nil || cur.Title() != title {
		session.SetMetadata(meta.NewBlock(title))
	}
	attrs := []any{"title", title}
	if charset != "" {
		attrs = append(attrs, "charset", charset)
	}
	log.Info("The mount's title was updated.", attrs...)
	reply(w, http.StatusOK, "The title was updated.")
}

// authenticate checks the request's credentials against m's source
// credentials and logs a refusal.
func (h *Handler) authenticate(r *http.Request, m *mount.Mount, log *slog.Logger) bool {
	ctx, cancel := context.WithTimeout(r.Context(), authTimeout)
	defer cancel()
	err := h.verifier.CheckBasic(ctx, r, m.Config().SourceUser, m.SourceHash())
	switch {
	case err == nil:
		return true
	case errors.Is(err, auth.ErrNoCredentials):
		log.Warn("A metadata update sent no user name and password, so it was refused.", observe.ID("SW-METADATA-AUTH-FAILED"))
	case errors.Is(err, auth.ErrWrongCredentials):
		log.Warn("A metadata update gave a wrong user name or password, so it was refused.", observe.ID("SW-METADATA-AUTH-FAILED"))
	default:
		log.Warn("A metadata update was refused because its password could not be checked in time.", observe.ID("SW-METADATA-AUTH-FAILED"), "error", err)
	}
	return false
}

// decode returns song as UTF-8. charset may name UTF-8 or ISO-8859-1,
// in any case, or be empty for UTF-8. Text that is not valid UTF-8 is
// read as ISO-8859-1, in which every byte is a character, as older
// encoders send. It reports false for any other charset.
func decode(song, charset string) (string, bool) {
	switch strings.ToLower(charset) {
	case "", "utf-8", "utf8":
		if utf8.ValidString(song) {
			return song, true
		}
		return latin1(song), true
	case "iso-8859-1", "latin1", "latin-1":
		return latin1(song), true
	}
	return "", false
}

// latin1 converts ISO-8859-1 text to UTF-8.
func latin1(s string) string {
	var b strings.Builder
	b.Grow(len(s) * 2)
	for i := range len(s) {
		b.WriteRune(rune(s[i]))
	}
	return b.String()
}

// reply answers with status and a one-line plain text body.
func reply(w http.ResponseWriter, status int, text string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(text + "\n")) // The client may already be gone; nothing to do.
}
