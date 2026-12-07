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
		refuse(http.StatusBadRequest, "The charset parameter names a character set Skywave does not support; send UTF-8, ISO-8859-1 or windows-1252.")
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

// decode returns song as UTF-8. charset may name UTF-8, ISO-8859-1 or
// windows-1252, in any case, or be empty for UTF-8. Text labeled
// ISO-8859-1, and text that is not valid UTF-8, is read as
// windows-1252, as the WHATWG Encoding Standard does for the
// iso-8859-1 label: older encoders send their system's code page, and
// labeled Latin-1 is in practice windows-1252. It reports false for
// any other charset.
func decode(song, charset string) (string, bool) {
	switch strings.ToLower(charset) {
	case "", "utf-8", "utf8":
		if utf8.ValidString(song) {
			return song, true
		}
		return windows1252(song), true
	case "iso-8859-1", "latin1", "latin-1", "windows-1252", "cp1252":
		return windows1252(song), true
	}
	return "", false
}

// cp1252High maps the bytes 0x80 to 0x9F to their windows-1252
// characters, per the WHATWG index. The five bytes windows-1252 leaves
// undefined map to the C1 control with the same value. Every other byte
// is the Unicode character with the same value.
var cp1252High = [32]rune{
	'\u20AC', '\u0081', '\u201A', '\u0192', '\u201E', '\u2026', '\u2020', '\u2021',
	'\u02C6', '\u2030', '\u0160', '\u2039', '\u0152', '\u008D', '\u017D', '\u008F',
	'\u0090', '\u2018', '\u2019', '\u201C', '\u201D', '\u2022', '\u2013', '\u2014',
	'\u02DC', '\u2122', '\u0161', '\u203A', '\u0153', '\u009D', '\u017E', '\u0178',
}

// windows1252 converts windows-1252 text to UTF-8.
func windows1252(s string) string {
	var b strings.Builder
	b.Grow(len(s) * 2)
	for i := range len(s) {
		c := s[i]
		if c >= 0x80 && c <= 0x9F {
			b.WriteRune(cp1252High[c-0x80])
			continue
		}
		b.WriteRune(rune(c))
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
