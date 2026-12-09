// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package icecastcompat

import (
	"fmt"
	"net/http"
	"strconv"
)

// Paths of the endpoints that act on a mount.
const (
	KillClientPath  = "/admin/killclient"
	KillSourcePath  = "/admin/killsource"
	MoveClientsPath = "/admin/moveclients"
)

// ServeKillClient answers GET /admin/killclient?mount=...&id=..., for an
// administrator or the mount's source, by disconnecting the mount's
// listener with that ID.
func (h *Handler) ServeKillClient(w http.ResponseWriter, r *http.Request) {
	m := h.mountParam(w, r)
	if m == nil || !h.authorize(w, r, m) {
		return
	}
	id, err := strconv.ParseUint(r.URL.Query().Get("id"), 10, 64)
	if err != nil {
		respond(w, http.StatusBadRequest, "The id parameter must be a listener ID, as /admin/listclients lists them.")
		return
	}
	if !h.svc.Kick(m, id, r.RemoteAddr) {
		respond(w, http.StatusNotFound, fmt.Sprintf("The mount %s has no listener with the ID %d.", m.Path(), id))
		return
	}
	respond(w, http.StatusOK, fmt.Sprintf("The listener %d was disconnected from %s.", id, m.Path()))
}

// ServeKillSource answers GET /admin/killsource?mount=..., for an
// administrator or the mount's source, by disconnecting the mount's
// source.
func (h *Handler) ServeKillSource(w http.ResponseWriter, r *http.Request) {
	m := h.mountParam(w, r)
	if m == nil || !h.authorize(w, r, m) {
		return
	}
	if !h.svc.KillSource(m, r.RemoteAddr) {
		respond(w, http.StatusConflict, fmt.Sprintf("The mount %s has no source.", m.Path()))
		return
	}
	respond(w, http.StatusOK, fmt.Sprintf("The source of %s was disconnected.", m.Path()))
}

// ServeMoveClients answers GET /admin/moveclients?mount=...&destination=...,
// for an administrator or the mount's source, by moving the mount's
// listeners to the destination mount.
func (h *Handler) ServeMoveClients(w http.ResponseWriter, r *http.Request) {
	m := h.mountParam(w, r)
	if m == nil || !h.authorize(w, r, m) {
		return
	}
	destination := r.URL.Query().Get("destination")
	res, status, refusal := h.svc.Move(r, m, destination)
	if refusal != "" {
		respond(w, status, refusal)
		return
	}
	msg := fmt.Sprintf("%d listeners were moved from %s to %s.", res.Moved, m.Path(), destination)
	if res.Stayed > 0 {
		msg += fmt.Sprintf(" %d stayed, because the destination reached its max_listeners.", res.Stayed)
	}
	if res.StayedHLS > 0 {
		msg += fmt.Sprintf(" %d HLS listeners stayed, because an HLS session cannot switch mounts.", res.StayedHLS)
	}
	respond(w, http.StatusOK, msg)
}
