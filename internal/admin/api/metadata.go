// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package api

import (
	"errors"
	"fmt"
	"net/http"
	"unicode"
	"unicode/utf8"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/observe"
)

// MountMetadata is the body of GET /{mount}/metadata, in the shape of
// RSAS's metadata API: the song, the display string, and the extended
// fields, which repeat the song.
type MountMetadata struct {
	Metadata    string            `json:"metadata"`
	MetadataExt map[string]string `json:"metadata_ext"`
}

// HistoryEntry is one entry of GET /{mount}/metadata-history: the
// metadata, and when listeners began to receive it, in milliseconds
// since the Unix epoch.
type HistoryEntry struct {
	Metadata  HistoryMetadata `json:"metadata"`
	Timestamp int64           `json:"timestamp"`
}

// HistoryMetadata is the metadata of a HistoryEntry.
type HistoryMetadata struct {
	Song        string            `json:"song"`
	MetadataExt map[string]string `json:"metadata_ext"`
}

// extended returns b's extended fields as a map, with the song under
// "song" when it is not empty. A nil b gives an empty map.
func extended(b *meta.Block) map[string]string {
	ext := make(map[string]string)
	if b == nil {
		return ext
	}
	for _, f := range b.Fields() {
		ext[f.Name] = f.Value
	}
	if b.Title() != "" {
		ext[meta.FieldSong] = b.Title()
	}
	return ext
}

// song returns b's song, or an empty string for a nil b.
func song(b *meta.Block) string {
	if b == nil {
		return ""
	}
	return b.Title()
}

// publicMount answers a public GET for the mount at mountPath: it
// checks the method, sets the headers that let any web page read the
// answer, and returns the mount, or answers and returns nil when there
// is no such mount or the mount's listener address lists refuse the
// client. Logins, signed links and the webhook are not asked for, since
// players read metadata without them.
func (s *Service) publicMount(w http.ResponseWriter, r *http.Request, mountPath string) *mount.Mount {
	if !allow(w, r, http.MethodGet) {
		return nil
	}
	return s.readableMount(w, r, mountPath)
}

// readableMount is publicMount without the method check.
func (s *Service) readableMount(w http.ResponseWriter, r *http.Request, mountPath string) *mount.Mount {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	m := s.opt.Mounts.Lookup(mountPath)
	if m == nil {
		Error(w, http.StatusNotFound, fmt.Sprintf("There is no mount at %s.", mountPath))
		return nil
	}
	if !m.Access().AllowsAddr(auth.ClientAddr(r)) {
		Error(w, http.StatusForbidden, fmt.Sprintf("This address may not read the metadata of %s.", mountPath))
		return nil
	}
	return m
}

// ServeMountMetadata answers GET /{mount}/metadata, which needs no
// credentials, with the metadata the mount's listeners receive now, and
// POST /{mount}/metadata, which updates it.
func (s *Service) ServeMountMetadata(w http.ResponseWriter, r *http.Request, mountPath, _ string) {
	switch r.Method {
	case http.MethodGet:
	case http.MethodPost:
		s.updateMountMetadata(w, r, mountPath)
		return
	default:
		w.Header().Set("Allow", "GET, POST")
		Error(w, http.StatusMethodNotAllowed, "This endpoint answers GET and POST requests.")
		return
	}
	m := s.readableMount(w, r, mountPath)
	if m == nil {
		return
	}
	b := m.Output().Metadata()
	writeJSON(w, http.StatusOK, MountMetadata{Metadata: song(b), MetadataExt: extended(b)})
}

// ServeMetadataHistory answers GET /{mount}/metadata-history, which
// needs no credentials, with the mount's latest distinct metadata,
// newest first, as many as its metadata_history keeps.
func (s *Service) ServeMetadataHistory(w http.ResponseWriter, r *http.Request, mountPath, _ string) {
	m := s.publicMount(w, r, mountPath)
	if m == nil {
		return
	}
	entries := m.Output().History().Entries()
	out := make([]HistoryEntry, 0, len(entries))
	for _, e := range entries {
		out = append(out, HistoryEntry{
			Metadata:  HistoryMetadata{Song: song(e.Block), MetadataExt: extended(e.Block)},
			Timestamp: e.At.UnixMilli(),
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// updateMountMetadata answers POST /{mount}/metadata, RSAS's metadata
// update, with the administrator's or the mount's source credentials:
// the song and any other fields, form-encoded or multipart. Cover art is
// read and discarded.
func (s *Service) updateMountMetadata(w http.ResponseWriter, r *http.Request, mountPath string) {
	log := s.opt.Log.With("mount", mountPath, "remote", r.RemoteAddr, "user_agent", r.UserAgent())
	refuse := func(status int, reason string) {
		log.Warn("A metadata update was refused.", observe.ID("SW-METADATA-REFUSED"), "status", status, "reason", reason)
		Error(w, status, reason)
	}
	m := s.opt.Mounts.Lookup(mountPath)
	if m == nil {
		refuse(http.StatusNotFound, fmt.Sprintf("There is no mount at %s.", mountPath))
		return
	}
	if f := s.Check(r, m, "A metadata update", observe.NewMessageID("SW-METADATA-AUTH-FAILED")); f != nil {
		// Failed checks are logged by Check, and a backoff once by
		// Authenticate, not per request.
		f.SetHeaders(w.Header())
		Error(w, f.Status, f.Message)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxMetadataBody)
	var fields meta.Fields
	art, err := readBody(&fields, r.Body, r.Header.Get("Content-Type"))
	var be *bodyError
	if errors.As(err, &be) {
		refuse(be.status, sentence(be.err))
		return
	}
	b, err := UpdateMetadata(m, &fields)
	switch {
	case errors.Is(err, ErrNoSong):
		refuse(http.StatusBadRequest, sentence(err))
		return
	case errors.Is(err, ErrNoSource):
		refuse(http.StatusConflict, fmt.Sprintf("The mount %s has no source, so its metadata cannot be updated.", m.Path()))
		return
	}
	if art {
		log.Info("The metadata update's cover art was ignored, because this version of Skywave does not store cover art.")
	}
	log.Info("The mount's metadata was updated.", "title", b.Title(), "fields", len(b.Fields()))
	writeJSON(w, http.StatusOK, Result{Message: fmt.Sprintf("The metadata of %s was updated.", m.Path())})
}

// sentence returns err's message as a sentence: capitalised, with a
// full stop.
func sentence(err error) string {
	msg := err.Error()
	if msg == "" {
		return msg
	}
	r, n := utf8.DecodeRuneInString(msg)
	return string(unicode.ToUpper(r)) + msg[n:] + "."
}
