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

// MetadataResult is the answer to a metadata update that was made.
type MetadataResult struct {
	Message string `json:"message"`
	// ArtLeftOut says why the update's cover art or artwork_url was left
	// out, and is absent when it was not.
	ArtLeftOut string `json:"art_left_out,omitempty"`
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
	leftOut, status, reason := s.metadataFromBody(r, m, log, nil)
	if status != 0 {
		refuse(status, reason)
		return
	}
	writeJSON(w, http.StatusOK, MetadataResult{Message: fmt.Sprintf("The metadata of %s was updated.", m.Path()), ArtLeftOut: leftOut})
}

// FormUpdate is the outcome of a metadata update from a web form.
type FormUpdate struct {
	// Status is 0 when the metadata was set. Otherwise it is the status
	// of the refusal, and Reason the sentence saying why.
	Status int
	Reason string
	// LeftOut is the sentence saying why the cover art of metadata that
	// was set was left out, or empty.
	LeftOut string
	// Typed holds the form's fields as they were typed, by name, or is
	// nil when they could not be read. FileSent is set when a file was
	// chosen, which a page cannot fill in again.
	Typed    map[string]string
	FileSent bool
	// Wrong is the name of the field that Reason or LeftOut is about, or
	// empty when it is about none.
	Wrong string
}

// SetMetadataFromForm sets m's metadata from the fields and cover art
// of a web form's body, form-encoded or multipart, which r's sender is
// already authorized to set, leaving out the fields left empty and an
// empty file field. It logs a refusal as SW-METADATA-REFUSED.
func (s *Service) SetMetadataFromForm(w http.ResponseWriter, r *http.Request, m *mount.Mount) FormUpdate {
	log := s.opt.Log.With("mount", m.Path(), "remote", r.RemoteAddr, "user_agent", r.UserAgent())
	s.limitBody(w, r, maxMetadataBody)
	var form webForm
	var up FormUpdate
	up.LeftOut, up.Status, up.Reason = s.metadataFromBody(r, m, log, &form)
	up.Typed, up.FileSent = form.typed, form.file
	switch {
	case up.LeftOut != "" && form.file:
		up.Wrong = fieldArt
	case up.LeftOut != "":
		up.Wrong = meta.FieldArtworkURL
	case up.Status == http.StatusBadRequest && form.typed != nil:
		// The fields could be read, so it is the song that is missing.
		up.Wrong = meta.FieldSong
	}
	if up.Status != 0 {
		log.Warn("A metadata update was refused.", observe.ID("SW-METADATA-REFUSED"), "status", up.Status, "reason", up.Reason)
	}
	return up
}

// WarnLeftOutArt logs to log that the cover art or artwork_url of an
// update was left out of f, and returns the sentence saying why, or
// returns an empty string when none was.
func WarnLeftOutArt(log *slog.Logger, f *meta.Fields) string {
	err := f.LeftOutArtwork()
	if err == nil {
		return ""
	}
	log.Warn("A metadata update was made, but its image was left out because it cannot be used.", observe.ID("SW-METADATA-ART-LEFT-OUT"), "reason", err)
	return sentence(err)
}

// metadataFromBody reads the fields and cover art of r's body, limited
// already, stores the art and sets m's metadata, logging the update to
// log. It returns a zero status and an empty reason when it set them, with
// the sentence saying why their cover art was left out, if it was, or the
// status and sentence of the refusal. form is readFormBody's.
func (s *Service) metadataFromBody(r *http.Request, m *mount.Mount, log *slog.Logger, form *webForm) (leftOut string, status int, reason string) {
	var fields meta.Fields
	data, err := readFormBody(&fields, r.Body, r.Header.Get("Content-Type"), s.opt.Art.Settings().MaxBytes, form)
	var be *bodyError
	if errors.As(err, &be) {
		return "", be.status, sentence(be.err)
	}
	var img *art.Image
	if data != nil {
		// Only the mount's metadata history, and metadata still in its
		// buffer or being replaced, can name its images.
		if img, err = s.opt.Art.Put(m.Path(), data, m.Config().MetadataHistory+2); err != nil {
			fields.LeaveOutArtwork(err)
		} else if err := fields.SetStoredArtwork(s.opt.Art.URL(img)); err != nil {
			img = nil
			fields.LeaveOutArtwork(err)
		}
	}
	b, err := UpdateMetadata(m, &fields, img)
	switch {
	case errors.Is(err, ErrNoSong):
		return "", http.StatusBadRequest, sentence(err)
	case errors.Is(err, ErrNoSource):
		return "", http.StatusConflict, fmt.Sprintf("The mount %s has no source, so its metadata cannot be updated.", m.Path())
	}
	attrs := b.LogAttrs()
	if img != nil {
		attrs = append(attrs, "art", img.Path(), "art_bytes", len(img.Data()))
	}
	log.Info("The mount's metadata was updated.", attrs...)
	return WarnLeftOutArt(log, &fields), 0, ""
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
