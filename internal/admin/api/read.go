// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package api

import (
	"net/http"
	"time"

	"github.com/xogium/skywave/internal/mount"
)

// Health is the body of GET /health.
type Health struct {
	Status string `json:"status"`
}

// ServerStatus is the body of GET /api/v1/status.
type ServerStatus struct {
	Version       string    `json:"version"`
	Started       time.Time `json:"started"`
	UptimeSeconds int64     `json:"uptime_seconds"`
	Listeners     int64     `json:"listeners"`
	MaxListeners  int       `json:"max_listeners"`
	Mounts        int       `json:"mounts"`
}

// Mount describes one mount in the API.
type Mount struct {
	Path            string  `json:"path"`
	Listed          bool    `json:"listed"`
	Fallback        string  `json:"fallback"`
	ContentType     string  `json:"content_type"`
	Title           string  `json:"title"`
	Source          *Source `json:"source"`
	PlayingFallback bool    `json:"playing_fallback"`
	Listeners       int64   `json:"listeners"`
	MaxListeners    int     `json:"max_listeners"`
}

// Source describes a mount's connected source in the API.
type Source struct {
	Remote           string    `json:"remote"`
	UserAgent        string    `json:"user_agent"`
	ContentType      string    `json:"content_type"`
	Connected        time.Time `json:"connected"`
	ConnectedSeconds int64     `json:"connected_seconds"`
}

// MountList is the body of GET /api/v1/mounts.
type MountList struct {
	Mounts []Mount `json:"mounts"`
}

// Listener describes one connected listener in the API.
type Listener struct {
	ID               uint64    `json:"id"`
	Remote           string    `json:"remote"`
	UserAgent        string    `json:"user_agent"`
	Connected        time.Time `json:"connected"`
	ConnectedSeconds int64     `json:"connected_seconds"`
	BytesSent        int64     `json:"bytes_sent"`
}

// ListenerList is the body of GET /api/v1/listeners.
type ListenerList struct {
	Mount     string     `json:"mount"`
	Listeners []Listener `json:"listeners"`
}

// seconds returns the whole seconds from t to now.
func seconds(t, now time.Time) int64 { return int64(now.Sub(t) / time.Second) }

// describe returns the API's description of st at now.
func describe(st mount.Status, now time.Time) Mount {
	out := Mount{
		Path: st.Path, Listed: st.Listed, Fallback: st.Fallback, ContentType: st.ContentType, Title: st.Title,
		PlayingFallback: st.PlayingFallback, Listeners: st.Listeners, MaxListeners: st.MaxListeners,
	}
	if src := st.Source; src != nil {
		out.Source = &Source{Remote: src.Remote, UserAgent: src.UserAgent, ContentType: src.ContentType,
			Connected: src.Since.UTC().Truncate(time.Millisecond), ConnectedSeconds: seconds(src.Since, now)}
	}
	return out
}

// ServeHealth answers GET /health, which needs no credentials, with
// {"status": "ok"} while the server is running.
func (s *Service) ServeHealth(w http.ResponseWriter, r *http.Request) {
	if !allow(w, r, http.MethodGet) {
		return
	}
	writeJSON(w, http.StatusOK, Health{Status: "ok"})
}

// ServeStatus answers GET /api/v1/status for an administrator.
func (s *Service) ServeStatus(w http.ResponseWriter, r *http.Request) {
	if !allow(w, r, http.MethodGet) || !s.Authorize(w, r, nil) {
		return
	}
	now := time.Now()
	writeJSON(w, http.StatusOK, ServerStatus{
		Version: s.version, Started: s.started.UTC().Truncate(time.Second), UptimeSeconds: seconds(s.started, now),
		Listeners: s.opt.Listeners(), MaxListeners: s.opt.MaxListeners, Mounts: len(s.opt.Mounts.Mounts()),
	})
}

// ServeMounts answers GET /api/v1/mounts for an administrator.
func (s *Service) ServeMounts(w http.ResponseWriter, r *http.Request) {
	if !allow(w, r, http.MethodGet) || !s.Authorize(w, r, nil) {
		return
	}
	now := time.Now()
	list := MountList{Mounts: []Mount{}}
	for _, m := range s.opt.Mounts.Mounts() {
		list.Mounts = append(list.Mounts, describe(m.Status(), now))
	}
	writeJSON(w, http.StatusOK, list)
}

// ServeMount answers GET /api/v1/mount?mount=..., for an administrator
// or the mount's source.
func (s *Service) ServeMount(w http.ResponseWriter, r *http.Request) {
	if !allow(w, r, http.MethodGet) {
		return
	}
	m := s.mountParam(w, r)
	if m == nil || !s.Authorize(w, r, m) {
		return
	}
	writeJSON(w, http.StatusOK, describe(m.Status(), time.Now()))
}

// ServeListeners answers GET /api/v1/listeners?mount=..., for an
// administrator or the mount's source.
func (s *Service) ServeListeners(w http.ResponseWriter, r *http.Request) {
	if !allow(w, r, http.MethodGet) {
		return
	}
	m := s.mountParam(w, r)
	if m == nil || !s.Authorize(w, r, m) {
		return
	}
	now := time.Now()
	list := ListenerList{Mount: m.Path(), Listeners: []Listener{}}
	for _, l := range m.ListListeners() {
		list.Listeners = append(list.Listeners, Listener{ID: l.ID, Remote: l.Remote, UserAgent: l.UserAgent,
			Connected: l.Since.UTC().Truncate(time.Millisecond), ConnectedSeconds: seconds(l.Since, now), BytesSent: l.Sent})
	}
	writeJSON(w, http.StatusOK, list)
}
