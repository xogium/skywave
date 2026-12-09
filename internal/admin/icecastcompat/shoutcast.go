// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package icecastcompat

import (
	"fmt"
	"net"
	"net/http"
	"strconv"

	"github.com/xogium/skywave/internal/admin/api"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/observe"
)

// ShoutcastTitlePath is the path at which Shoutcast encoders set their
// stream's title.
const ShoutcastTitlePath = "/admin.cgi"

// ShoutcastMounts finds the mount path a Shoutcast title update is for,
// given the address the request arrived on, when the update gives no
// stream ID or stream ID 1 and no mount has that ID. It returns false when
// it cannot tell.
type ShoutcastMounts func(local net.Addr) (string, bool)

// SetShoutcastMounts sets how ServeShoutcastTitle finds the mount of an
// update without a stream ID. It must be called before the handler
// serves requests.
func (h *Handler) SetShoutcastMounts(find ShoutcastMounts) { h.shoutcast = find }

// ServeShoutcastTitle handles GET /admin.cgi?mode=updinfo&pass=...&song=...,
// which Shoutcast encoders send to the server's HTTP port to set their
// stream's title, with sid naming the stream ID when they stream to
// one. pass holds the mount's source password, or a user name and a
// password joined by a colon, the administrator's included.
func (h *Handler) ServeShoutcastTitle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		respond(w, http.StatusMethodNotAllowed, "Title updates use GET.")
		return
	}
	q := r.URL.Query()
	log := h.log.With("remote", r.RemoteAddr, "user_agent", r.UserAgent())
	refuse := func(status int, reason string) {
		log.Warn("A Shoutcast title update was refused.", observe.ID("SW-METADATA-REFUSED"), "status", status, "reason", reason)
		respond(w, status, reason)
	}
	song, hasSong := q["song"]
	pass, hasPass := q["pass"]
	switch {
	case q.Get("mode") != "updinfo":
		refuse(http.StatusBadRequest, "The mode parameter must be updinfo.")
		return
	case !hasSong:
		refuse(http.StatusBadRequest, "The song parameter is missing.")
		return
	case !hasPass:
		refuse(http.StatusUnauthorized, "The pass parameter is missing.")
		return
	}
	id := 0
	if sid := q.Get("sid"); sid != "" {
		n, err := strconv.Atoi(sid)
		if err != nil || n < 1 || n > config.MaxShoutcastID {
			refuse(http.StatusBadRequest, fmt.Sprintf("The sid parameter must be a stream ID between 1 and %d.", config.MaxShoutcastID))
			return
		}
		id = n
	}
	m := h.shoutcastMount(r, id)
	if m == nil {
		refuse(http.StatusNotFound, "No mount takes Shoutcast sources with this stream ID on this address.")
		return
	}
	log = log.With("mount", m.Path())
	if f := h.svc.CheckPass(r, m, pass[0], "A Shoutcast title update", observe.NewMessageID("SW-METADATA-AUTH-FAILED")); f != nil {
		// Failed checks are logged by CheckPass, and a backoff once by
		// Authenticate, not per request.
		f.SetHeaders(w.Header())
		respond(w, f.Status, f.Message)
		return
	}
	title, _ := decode(song[0], "")
	var fields meta.Fields
	if err := fields.Set(meta.FieldSong, title); err != nil {
		refuse(http.StatusBadRequest, fmt.Sprintf("The song parameter cannot be used: %v.", err))
		return
	}
	b, err := api.UpdateMetadata(m, &fields, nil)
	if err != nil {
		refuse(http.StatusConflict, "The mount has no source, so its title cannot be updated.")
		return
	}
	log.Info("The mount's metadata was updated.", b.LogAttrs()...)
	respond(w, http.StatusOK, "The metadata was updated.")
}

// shoutcastMount returns the mount a title update with stream ID id is
// for, or nil: the listed mount whose shoutcast_id is id, or for no ID,
// or ID 1 when no mount has it, the mount that h.shoutcast finds for the
// address the request arrived on.
func (h *Handler) shoutcastMount(r *http.Request, id int) *mount.Mount {
	if id != 0 {
		for _, m := range h.mounts.Mounts() {
			if m.Config().ShoutcastID == id {
				return m
			}
		}
		if id != 1 {
			return nil
		}
	}
	if h.shoutcast == nil {
		return nil
	}
	local, _ := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	path, ok := h.shoutcast(local)
	if !ok {
		return nil
	}
	return h.mounts.Lookup(path)
}
