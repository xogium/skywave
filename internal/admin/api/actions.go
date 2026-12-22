// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"unicode/utf8"

	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/observe"
)

// Paths of the endpoints that act on a mount.
const (
	KickListenerPath = "/api/v1/kick-listener"
	KillSourcePath   = "/api/v1/kill-source"
	MidrollPath      = "/api/v1/midroll"
	MetadataPath     = "/api/v1/metadata"
	MovePath         = "/api/v1/move-listeners"
)

// Result is the body of a successful action: a sentence saying what was
// done.
type Result struct {
	Message string `json:"message"`
}

// action checks the method and credentials of a request to an endpoint
// acting on one mount and returns the mount, or answers and returns nil.
// When the query string names the mount, the credentials are checked
// before the body is read, so that nobody without them can make Skywave
// wait for one; the body may then not name another mount.
func (s *Service) action(w http.ResponseWriter, r *http.Request) *mount.Mount {
	if !allow(w, r, http.MethodPost) {
		return nil
	}
	if path := r.URL.Query().Get("mount"); path != "" {
		m := s.opt.Mounts.Lookup(path)
		if m == nil {
			Error(w, http.StatusNotFound, fmt.Sprintf("There is no mount at %s.", path))
			return nil
		}
		if !s.Authorize(w, r, m) || !s.parseForm(w, r) {
			return nil
		}
		if other := r.PostForm.Get("mount"); other != "" && other != path {
			Error(w, http.StatusBadRequest, "The query string and the body name different mounts.")
			return nil
		}
		return m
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

// PlayMidroll puts the next of m's mid-roll files in the place of its
// source's stream, at the request of the client at remote, and returns
// the sentence that says so, or the one that says why no file starts and
// false.
func (s *Service) PlayMidroll(m *mount.Mount, remote string) (string, bool) {
	roll, err := m.PlayMidroll()
	if err != nil {
		return fmt.Sprintf("No file was started on %s, because %v.", m.Path(), err), false
	}
	s.opt.Log.Info("A mid-roll was asked for at an administrator's request.", "mount", m.Path(), "midroll_file", roll.File.Name, "remote", remote)
	return fmt.Sprintf("The file %s takes the place of the stream of %s for %.1f seconds.", roll.File.Name, m.Path(), roll.File.Duration.Seconds()), true
}

// ServeMidroll answers POST /api/v1/midroll with the parameter mount,
// which plays the mount's next mid-roll file.
func (s *Service) ServeMidroll(w http.ResponseWriter, r *http.Request) {
	m := s.action(w, r)
	if m == nil {
		return
	}
	message, ok := s.PlayMidroll(m, r.RemoteAddr)
	if !ok {
		Error(w, http.StatusConflict, message)
		return
	}
	writeJSON(w, http.StatusOK, Result{Message: message})
}

// ServeMetadata answers POST /api/v1/metadata with the parameter mount
// and the fields to set, song and any others, which sets the metadata of
// the mount's source.
func (s *Service) ServeMetadata(w http.ResponseWriter, r *http.Request) {
	m := s.action(w, r)
	if m == nil {
		return
	}
	for name, values := range r.Form {
		if !utf8.ValidString(name) || len(values) > 0 && !utf8.ValidString(values[0]) {
			Error(w, http.StatusBadRequest, "The parameters are not valid UTF-8.")
			return
		}
	}
	var fields meta.Fields
	if err := formFields(&fields, r.Form, "mount"); err != nil {
		be := fieldsError(err)
		Error(w, be.status, sentence(be.err))
		return
	}
	b, err := UpdateMetadata(m, &fields, nil)
	switch {
	case errors.Is(err, ErrNoSong):
		Error(w, http.StatusBadRequest, sentence(err))
		return
	case errors.Is(err, ErrNoSource):
		Error(w, http.StatusConflict, fmt.Sprintf("The mount %s has no source, so its metadata cannot be updated.", m.Path()))
		return
	}
	s.opt.Log.Info("The mount's metadata was updated.", append([]any{"mount", m.Path(), "remote", r.RemoteAddr}, b.LogAttrs()...)...)
	writeJSON(w, http.StatusOK, Result{Message: fmt.Sprintf("The metadata of %s was updated.", m.Path())})
}

// MoveResult is the body of a successful POST /api/v1/move-listeners.
type MoveResult struct {
	Message string `json:"message"`
	Moved   int    `json:"moved"`
	Stayed  int    `json:"stayed"`
	// StayedHLS is how many HLS listeners stayed, since an HLS session
	// cannot switch mounts.
	StayedHLS int `json:"stayed_hls"`
}

// Move moves the listeners of m to the mount at destination, for r,
// which passed Check for m, and returns what it did, or the status and
// sentence to refuse the request with, in which case message is not
// empty. Unless r carries the administrator's credentials, they must
// also be the destination's source credentials: the listeners join the
// destination without passing its own access rules, so the credentials
// of the mount they leave are not enough.
func (s *Service) Move(r *http.Request, m *mount.Mount, destination string) (res mount.MoveResult, status int, message string) {
	dest, status, message := s.destination(destination)
	if message != "" {
		return res, status, message
	}
	if dest != m && !s.byAdmin(r) {
		if f := s.Check(r, dest, "A request to move listeners", observe.NewMessageID("SW-ADMIN-AUTH-FAILED")); f != nil {
			if f.Status == http.StatusTooManyRequests {
				return res, f.Status, f.Message
			}
			return res, http.StatusForbidden, fmt.Sprintf("Moving listeners to %s needs the administrator's credentials or the source credentials of %s.", dest.Path(), dest.Path())
		}
	}
	return s.move(m, dest)
}

// MoveTo moves the listeners of m to the mount at destination for a
// caller that has already found the administrator signed in, and
// returns what it did, or the status and sentence to refuse the move
// with, in which case message is not empty.
func (s *Service) MoveTo(m *mount.Mount, destination string) (res mount.MoveResult, status int, message string) {
	dest, status, message := s.destination(destination)
	if message != "" {
		return res, status, message
	}
	return s.move(m, dest)
}

// destination returns the mount at path, or the status and sentence to
// refuse a move with when path is empty or names no mount.
func (s *Service) destination(path string) (*mount.Mount, int, string) {
	if path == "" {
		return nil, http.StatusBadRequest, "The destination parameter is missing."
	}
	dest := s.opt.Mounts.Lookup(path)
	if dest == nil {
		return nil, http.StatusNotFound, fmt.Sprintf("There is no mount at %s.", path)
	}
	return dest, 0, ""
}

// move moves the listeners of m to dest, as Move describes.
func (s *Service) move(m, dest *mount.Mount) (res mount.MoveResult, status int, message string) {
	res, err := m.MoveListeners(dest)
	if err != nil {
		var me *mount.MoveError
		if errors.As(err, &me) && me.Conflict {
			return res, http.StatusConflict, err.Error()
		}
		return res, http.StatusBadRequest, err.Error()
	}
	s.opt.Log.Info("Listeners were moved to another mount at an administrator's request.",
		"mount", m.Path(), "destination", dest.Path(), "moved", res.Moved, "stayed", res.Stayed, "stayed_hls", res.StayedHLS)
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
	res, status, refusal := s.Move(r, m, r.Form.Get("destination"))
	if refusal != "" {
		Error(w, status, refusal)
		return
	}
	msg := fmt.Sprintf("%d listeners were moved from %s to %s.", res.Moved, m.Path(), r.Form.Get("destination"))
	if res.Stayed > 0 {
		msg += fmt.Sprintf(" %d stayed, because the destination reached its max_listeners.", res.Stayed)
	}
	if res.StayedHLS > 0 {
		msg += fmt.Sprintf(" %d HLS listeners stayed, because an HLS session cannot switch mounts.", res.StayedHLS)
	}
	writeJSON(w, http.StatusOK, MoveResult{Message: msg, Moved: res.Moved, Stayed: res.Stayed, StayedHLS: res.StayedHLS})
}

// ReloadPath is the path of the endpoint that reloads the configuration.
const ReloadPath = "/api/v1/reload"

// Reloaded is the body of a successful POST /api/v1/reload: a sentence,
// the mount paths and listen addresses the reload changed, and what waits
// for the next start.
type Reloaded struct {
	Message          string   `json:"message"`
	MountsAdded      []string `json:"mounts_added"`
	MountsListed     []string `json:"mounts_listed"`
	MountsRemoved    []string `json:"mounts_removed"`
	MountsKept       []string `json:"mounts_kept"`
	BufferPending    []string `json:"buffer_pending"`
	FallbackSwitched []string `json:"fallback_switched"`
	ListenAdded      []string `json:"listen_added"`
	ListenRemoved    []string `json:"listen_removed"`
	RestartPending   []string `json:"restart_pending"`
}

// ReloadRejected is the body of a rejected POST /api/v1/reload.
type ReloadRejected struct {
	Error    string   `json:"error"`
	Problems []string `json:"problems"`
}

// Reloader reloads the configuration and returns what changed, or the
// problems for which the reload was rejected, with nothing changed, or
// another error when the reload could not be attempted.
type Reloader func(ctx context.Context) (done Reloaded, problems []string, err error)

// ServeReload answers POST /api/v1/reload for an administrator by
// reloading the configuration file, as SIGHUP does.
func (s *Service) ServeReload(w http.ResponseWriter, r *http.Request) {
	if !allow(w, r, http.MethodPost) || !s.Authorize(w, r, nil) {
		return
	}
	done, problems, err := s.Reload(r.Context(), r.RemoteAddr)
	switch {
	case errors.Is(err, ErrCannotReload):
		Error(w, http.StatusServiceUnavailable, "This server cannot reload its configuration.")
		return
	case len(problems) > 0:
		writeJSON(w, http.StatusUnprocessableEntity, ReloadRejected{
			Error:    "The configuration was not reloaded; the running configuration stays in effect.",
			Problems: problems,
		})
		return
	case err != nil:
		Error(w, http.StatusServiceUnavailable, fmt.Sprintf("The configuration could not be reloaded: %v.", err))
		return
	}
	writeJSON(w, http.StatusOK, done)
}

// ErrCannotReload reports a Service made without a Reloader.
var ErrCannotReload = errors.New("this server cannot reload its configuration")

// Reload reloads the configuration at the request of the client at
// remote, as SIGHUP does, and returns what changed, with its message
// set and no nil lists, or the problems for which the reload was
// rejected, or an error: ErrCannotReload, or one saying why the reload
// could not be attempted.
func (s *Service) Reload(ctx context.Context, remote string) (done Reloaded, problems []string, err error) {
	if s.opt.Reload == nil {
		return done, nil, ErrCannotReload
	}
	s.opt.Log.Info("An administrator asked to reload the configuration.", "remote", remote)
	done, problems, err = s.opt.Reload(ctx)
	if len(problems) > 0 || err != nil {
		return done, problems, err
	}
	for _, l := range []*[]string{&done.MountsAdded, &done.MountsListed, &done.MountsRemoved, &done.MountsKept,
		&done.BufferPending, &done.FallbackSwitched, &done.ListenAdded, &done.ListenRemoved, &done.RestartPending} {
		if *l == nil {
			*l = []string{}
		}
	}
	done.Message = "The configuration was reloaded."
	return done, nil, nil
}
