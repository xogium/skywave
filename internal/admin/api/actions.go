// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package api

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"unicode/utf8"

	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/mount"
)

// Paths of the endpoints that act on a mount.
const (
	KickListenerPath = "/api/v1/kick-listener"
	KillSourcePath   = "/api/v1/kill-source"
	MetadataPath     = "/api/v1/metadata"
	MovePath         = "/api/v1/move-listeners"
)

// Result is the body of a successful action: a sentence saying what was
// done.
type Result struct {
	Message string `json:"message"`
}

// SetTitle sets the title of m's current source to title, after
// meta.Clean, and returns the title set. It reports false when m has no
// source. Setting the title the source already has changes nothing.
func SetTitle(m *mount.Mount, title string) (string, bool) {
	feed := m.Feed()
	if feed == nil {
		return "", false
	}
	title = meta.Clean(title)
	if cur := feed.Metadata(); cur == nil || cur.Title() != title {
		feed.SetMetadata(meta.NewBlock(title))
	}
	return title, true
}

// action checks the method and credentials of a request to an endpoint
// acting on one mount and returns the mount, or answers and returns nil.
func (s *Service) action(w http.ResponseWriter, r *http.Request) *mount.Mount {
	if !allow(w, r, http.MethodPost) {
		return nil
	}
	m := s.mountParam(w, r)
	if m == nil || !s.Authorize(w, r, m) {
		return nil
	}
	return m
}

// Kick disconnects m's listener with the ID id at the request of the
// client at remote, and reports false when m has no such listener.
func (s *Service) Kick(m *mount.Mount, id uint64, remote string) bool {
	if !m.Kick(id) {
		return false
	}
	s.opt.Log.Info("A listener was disconnected at an administrator's request.", "mount", m.Path(), "listener", id, "remote", remote)
	return true
}

// KillSource disconnects m's source at the request of the client at
// remote, and reports false when m has no source.
func (s *Service) KillSource(m *mount.Mount, remote string) bool {
	if !m.KillSource() {
		return false
	}
	s.opt.Log.Info("A source was disconnected at an administrator's request.", "mount", m.Path(), "remote", remote)
	return true
}

// ServeKickListener answers POST /api/v1/kick-listener with the
// parameters mount and id, which disconnects the mount's listener with
// that ID.
func (s *Service) ServeKickListener(w http.ResponseWriter, r *http.Request) {
	m := s.action(w, r)
	if m == nil {
		return
	}
	id, err := strconv.ParseUint(r.Form.Get("id"), 10, 64)
	if err != nil {
		Error(w, http.StatusBadRequest, "The id parameter must be a listener ID, as GET /api/v1/listeners lists them.")
		return
	}
	if !s.Kick(m, id, r.RemoteAddr) {
		Error(w, http.StatusNotFound, fmt.Sprintf("The mount %s has no listener with the ID %d.", m.Path(), id))
		return
	}
	writeJSON(w, http.StatusOK, Result{Message: fmt.Sprintf("The listener %d was disconnected from %s.", id, m.Path())})
}

// ServeKillSource answers POST /api/v1/kill-source with the parameter
// mount, which disconnects the mount's source.
func (s *Service) ServeKillSource(w http.ResponseWriter, r *http.Request) {
	m := s.action(w, r)
	if m == nil {
		return
	}
	if !s.KillSource(m, r.RemoteAddr) {
		Error(w, http.StatusConflict, fmt.Sprintf("The mount %s has no source.", m.Path()))
		return
	}
	writeJSON(w, http.StatusOK, Result{Message: fmt.Sprintf("The source of %s was disconnected.", m.Path())})
}

// ServeMetadata answers POST /api/v1/metadata with the parameters mount
// and song, which sets the title of the mount's source.
func (s *Service) ServeMetadata(w http.ResponseWriter, r *http.Request) {
	m := s.action(w, r)
	if m == nil {
		return
	}
	song, ok := r.Form["song"]
	switch {
	case !ok:
		Error(w, http.StatusBadRequest, "The song parameter is missing.")
		return
	case !utf8.ValidString(song[0]):
		Error(w, http.StatusBadRequest, "The song parameter is not valid UTF-8.")
		return
	}
	title, ok := SetTitle(m, song[0])
	if !ok {
		Error(w, http.StatusConflict, fmt.Sprintf("The mount %s has no source, so it has no title to set.", m.Path()))
		return
	}
	s.opt.Log.Info("The mount's title was updated.", "mount", m.Path(), "remote", r.RemoteAddr, "title", title)
	writeJSON(w, http.StatusOK, Result{Message: fmt.Sprintf("The title of %s was updated.", m.Path())})
}

// MoveResult is the body of a successful POST /api/v1/move-listeners.
type MoveResult struct {
	Message string `json:"message"`
	Moved   int    `json:"moved"`
	Stayed  int    `json:"stayed"`
}

// Move moves the listeners of m to the mount at destination and returns
// what it did, or the status and sentence to refuse the request with,
// in which case message is not empty.
func (s *Service) Move(m *mount.Mount, destination string) (res mount.MoveResult, status int, message string) {
	if destination == "" {
		return res, http.StatusBadRequest, "The destination parameter is missing."
	}
	dest := s.opt.Mounts.Lookup(destination)
	if dest == nil {
		return res, http.StatusNotFound, fmt.Sprintf("There is no mount at %s.", destination)
	}
	res, err := m.MoveListeners(dest)
	if err != nil {
		var me *mount.MoveError
		if errors.As(err, &me) && me.Conflict {
			return res, http.StatusConflict, err.Error()
		}
		return res, http.StatusBadRequest, err.Error()
	}
	s.opt.Log.Info("Listeners were moved to another mount at an administrator's request.",
		"mount", m.Path(), "destination", dest.Path(), "moved", res.Moved, "stayed", res.Stayed)
	return res, http.StatusOK, ""
}

// ServeMove answers POST /api/v1/move-listeners with the parameters
// mount and destination, which moves the mount's listeners to the
// destination mount.
func (s *Service) ServeMove(w http.ResponseWriter, r *http.Request) {
	m := s.action(w, r)
	if m == nil {
		return
	}
	res, status, refusal := s.Move(m, r.Form.Get("destination"))
	if refusal != "" {
		Error(w, status, refusal)
		return
	}
	msg := fmt.Sprintf("%d listeners were moved from %s to %s.", res.Moved, m.Path(), r.Form.Get("destination"))
	if res.Stayed > 0 {
		msg += fmt.Sprintf(" %d stayed, because the destination reached its max_listeners.", res.Stayed)
	}
	writeJSON(w, http.StatusOK, MoveResult{Message: msg, Moved: res.Moved, Stayed: res.Stayed})
}
