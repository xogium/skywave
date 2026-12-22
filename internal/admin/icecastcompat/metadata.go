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
	// shoutcast finds the mount of a Shoutcast title update without a
	// stream ID, or is nil.
	shoutcast ShoutcastMounts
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
	if f := h.svc.CheckMetadata(r, m, "A metadata update", observe.NewMessageID("SW-METADATA-AUTH-FAILED")); f != nil {
		// Failed checks are logged by CheckMetadata, and a backoff once by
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
	attrs := b.LogAttrs()
	if charset != "" {
		attrs = append(attrs, "charset", charset)
	}
	log.Info("The mount's metadata was updated.", attrs...)
	message := "The metadata was updated."
	if leftOut := api.WarnLeftOutArt(log, &fields); leftOut != "" {
		message = "The metadata was updated, but its image was left out. " + leftOut
	}
	respond(w, http.StatusOK, message)
}

// decode returns song as UTF-8. charset may name UTF-8, ISO-8859-1 or
// windows-1252, in any case, or be empty for UTF-8. Text labeled
// ISO-8859-1, and text that is not valid UTF-8 though not just cut
// inside its last character, is read as windows-1252, as the WHATWG Encoding Standard does for the
// iso-8859-1 label: older encoders send their system's code page, and
// labeled Latin-1 is in practice windows-1252. It reports false for
// any other charset.
func decode(song, charset string) (string, bool) {
	switch strings.ToLower(charset) {
	case "", "utf-8", "utf8":
		return meta.Text(song), true
	case "iso-8859-1", "latin1", "latin-1", "windows-1252", "cp1252":
		return meta.Windows1252(song), true
	}
	return "", false
}
