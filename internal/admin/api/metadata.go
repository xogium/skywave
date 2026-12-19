// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package api

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/xogium/skywave/internal/art"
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
// credentials, with the metadata the mount's listeners receive now, or
// a stream of its changes when the client asks for Server-Sent Events,
// and POST /{mount}/metadata, which updates it.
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
	if wantsEvents(r) {
		s.serveMetadataEvents(w, r, m)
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
// the song and any other fields, form-encoded or multipart, and in a
// multipart body the cover art, which is stored and named by the
// artwork_url field.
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
	if f := s.CheckMetadata(r, m, "A metadata update", observe.NewMessageID("SW-METADATA-AUTH-FAILED")); f != nil {
		// Failed checks are logged by CheckMetadata, and a backoff once by
		// Authenticate, not per request.
		f.SetHeaders(w.Header())
		Error(w, f.Status, f.Message)
		return
	}
	s.limitBody(w, r, maxMetadataBody)
	if status, reason := s.metadataFromBody(r, m, log, false); status != 0 {
		refuse(status, reason)
		return
	}
	writeJSON(w, http.StatusOK, Result{Message: fmt.Sprintf("The metadata of %s was updated.", m.Path())})
}

// SetMetadataFromForm sets m's metadata from the fields and cover art
// of a web form's body, form-encoded or multipart, which r's sender is
// already authorized to set, leaving out the fields left empty and an
// empty file field. It returns 0 and an empty reason when it set them,
// or the status and sentence of the refusal, which it logs as
// SW-METADATA-REFUSED.
func (s *Service) SetMetadataFromForm(w http.ResponseWriter, r *http.Request, m *mount.Mount) (status int, reason string) {
	log := s.opt.Log.With("mount", m.Path(), "remote", r.RemoteAddr, "user_agent", r.UserAgent())
	s.limitBody(w, r, maxMetadataBody)
	status, reason = s.metadataFromBody(r, m, log, true)
	if status != 0 {
		log.Warn("A metadata update was refused.", observe.ID("SW-METADATA-REFUSED"), "status", status, "reason", reason)
	}
	return status, reason
}

// metadataFromBody reads the fields and cover art of r's body, limited
// already, stores the art and sets m's metadata, logging the update to
// log. It returns 0 and an empty reason on success, or the status and
// sentence to refuse the update with. skipEmpty is readFormBody's.
func (s *Service) metadataFromBody(r *http.Request, m *mount.Mount, log *slog.Logger, skipEmpty bool) (status int, reason string) {
	var fields meta.Fields
	data, err := readFormBody(&fields, r.Body, r.Header.Get("Content-Type"), s.opt.Art.Settings().MaxBytes, skipEmpty)
	var be *bodyError
	if errors.As(err, &be) {
		return be.status, sentence(be.err)
	}
	var img *art.Image
	if data != nil {
		// Only the mount's metadata history, and metadata still in its
		// buffer or being replaced, can name its images.
		if img, err = s.opt.Art.Put(m.Path(), data, m.Config().MetadataHistory+2); err != nil {
			return artStatus(err), sentence(err)
		}
		if err := fields.SetStoredArtwork(s.opt.Art.URL(img)); err != nil {
			return http.StatusBadRequest, sentence(err)
		}
	}
	b, err := UpdateMetadata(m, &fields, img)
	switch {
	case errors.Is(err, ErrNoSong):
		return http.StatusBadRequest, sentence(err)
	case errors.Is(err, ErrNoSource):
		return http.StatusConflict, fmt.Sprintf("The mount %s has no source, so its metadata cannot be updated.", m.Path())
	}
	attrs := b.LogAttrs()
	if img != nil {
		attrs = append(attrs, "art", img.Path(), "art_bytes", len(img.Data()))
	}
	log.Info("The mount's metadata was updated.", attrs...)
	return 0, ""
}

// artStatus returns the status that answers an error from art.Store.Put.
func artStatus(err error) int {
	switch {
	case errors.Is(err, art.ErrTooLarge):
		return http.StatusRequestEntityTooLarge
	case errors.Is(err, art.ErrKind):
		return http.StatusUnsupportedMediaType
	case errors.Is(err, art.ErrFull), errors.Is(err, art.ErrMountFull):
		return http.StatusInsufficientStorage
	}
	return http.StatusInternalServerError
}

// Stored cover art may be kept for a year, since its URL names its hash
// and its bytes never change: by browsers and proxies, or by browsers
// alone when its mount is not open to everyone, as a proxy would give it
// to addresses that the mount refuses.
const (
	artCacheControl        = "public, max-age=31536000, immutable"
	artCacheControlPrivate = "private, max-age=31536000, immutable"
)

// ServeArt answers GET and HEAD /art/{mount}/{hash}.{ext}, which needs
// no credentials, with the stored cover art of the mount at mountPath
// that name gives, while some metadata of the mount still names it.
// The mount's listener address lists apply, as for its metadata.
func (s *Service) ServeArt(w http.ResponseWriter, r *http.Request, mountPath, name string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		Error(w, http.StatusMethodNotAllowed, "This endpoint answers GET and HEAD requests.")
		return
	}
	m := s.readableMount(w, r, mountPath)
	if m == nil {
		return
	}
	hash, ext, _ := strings.Cut(name, ".")
	img := s.opt.Art.Get(mountPath, hash)
	if img == nil || img.Kind().Ext() != ext {
		Error(w, http.StatusNotFound, fmt.Sprintf("The mount %s has no cover art named %s.", mountPath, name))
		return
	}
	h := w.Header()
	h.Set("Content-Type", img.Kind().ContentType())
	cache := artCacheControl
	if !m.Access().Open() {
		cache = artCacheControlPrivate
	}
	h.Set("Cache-Control", cache)
	h.Set("ETag", `"`+img.Hash()+`"`)
	h.Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(img.Data()))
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
