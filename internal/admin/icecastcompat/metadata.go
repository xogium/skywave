// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package icecastcompat serves the administration and status endpoints
// that Icecast-compatible sources, tools and players use, as described in
// Icecast's user documentation and observed in a stock Icecast server's
// responses: the metadata update, the lists of mounts and listeners, the
// statistics, the actions on mounts, and the public JSON status.
package icecastcompat

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/xogium/skywave/internal/admin/api"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/observe"
)

// MetadataPath is the path of the metadata update endpoint.
const MetadataPath = "/admin/metadata"

// Handler serves the Icecast-compatible administration endpoints.
type Handler struct {
	svc    *api.Service
	mounts *mount.Registry
	log    *slog.Logger
}

// NewHandler returns a Handler for the mounts in mounts that checks
// credentials with svc.
func NewHandler(svc *api.Service, mounts *mount.Registry, log *slog.Logger) *Handler {
	return &Handler{svc: svc, mounts: mounts, log: log}
}

// ServeMetadata handles GET /admin/metadata?mount=...&mode=updinfo&song=...,
// which sets the metadata of the mount's current source: the song, with
// the optional url parameter for the artwork_url field and json, a JSON
// object of other fields, as RSAS documents them. The request must carry
// the administrator's or the mount's source user name and password in
// Basic auth.
func (h *Handler) ServeMetadata(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		respond(w, http.StatusMethodNotAllowed, "Metadata updates use GET.")
		return
	}
	q := r.URL.Query()
	path := q.Get("mount")
	log := h.log.With("mount", path, "remote", r.RemoteAddr, "user_agent", r.UserAgent())
	refuse := func(status int, reason string) {
		log.Warn("A metadata update was refused.", observe.ID("SW-METADATA-REFUSED"), "status", status, "reason", reason)
		respond(w, status, reason)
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
	if f := h.svc.Check(r, m, "A metadata update", observe.NewMessageID("SW-METADATA-AUTH-FAILED")); f != nil {
		// Failed checks are logged by Check, and a backoff once by
		// Authenticate, not per request.
		f.SetHeaders(w.Header())
		respond(w, f.Status, f.Message)
		return
	}
	charset := q.Get("charset")
	title, ok := decode(song[0], charset)
	if !ok {
		refuse(http.StatusBadRequest, "The charset parameter names a character set Skywave does not support; send UTF-8, ISO-8859-1 or windows-1252.")
		return
	}
	var fields meta.Fields
	if js, ok := q["json"]; ok {
		text, _ := decode(js[0], charset)
		if err := meta.ParseJSON(&fields, []byte(text)); err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, meta.ErrTooLarge) {
				status = http.StatusRequestEntityTooLarge
			}
			refuse(status, fmt.Sprintf("The json parameter cannot be used: %v.", err))
			return
		}
	}
	if u, ok := q["url"]; ok {
		artwork, _ := decode(u[0], charset)
		if err := meta.CheckArtworkURL(artwork); err != nil {
			refuse(http.StatusBadRequest, fmt.Sprintf("The url parameter cannot be used: %v.", err))
			return
		}
		if err := fields.Set(meta.FieldArtworkURL, artwork); err != nil {
			refuse(http.StatusBadRequest, fmt.Sprintf("The url parameter cannot be used: %v.", err))
			return
		}
	}
	if err := fields.Set(meta.FieldSong, title); err != nil {
		refuse(http.StatusBadRequest, fmt.Sprintf("The song parameter cannot be used: %v.", err))
		return
	}
	b, err := api.UpdateMetadata(m, &fields, nil)
	if err != nil {
		refuse(http.StatusConflict, "The mount has no source, so its metadata cannot be updated.")
		return
	}
	attrs := []any{"title", b.Title(), "fields", len(b.Fields())}
	if charset != "" {
		attrs = append(attrs, "charset", charset)
	}
	log.Info("The mount's metadata was updated.", attrs...)
	respond(w, http.StatusOK, "The metadata was updated.")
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
