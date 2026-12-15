// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package icecastcompat

import (
	"encoding/json"
	"net/http"

	"github.com/xogium/skywave/internal/admin/api"
	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/mount"
)

// StatusJSONPath is the path of the public status in JSON.
const StatusJSONPath = "/status-json.xsl"

// statusJSON is the body of GET /status-json.xsl.
type statusJSON struct {
	Icestats statusServer `json:"icestats"`
}

// statusServer describes the server in /status-json.xsl. Source is left
// out when no mount is described, is one statusMount for one mount, and
// a list of them for more, as Icecast-compatible players expect.
type statusServer struct {
	Host               string `json:"host"`
	ServerID           string `json:"server_id"`
	ServerStart        string `json:"server_start"`
	ServerStartISO8601 string `json:"server_start_iso8601"`
	Source             any    `json:"source,omitempty"`
}

// statusMount describes one mount in /status-json.xsl.
type statusMount struct {
	Listeners          int64  `json:"listeners"`
	ListenURL          string `json:"listenurl"`
	ServerType         string `json:"server_type,omitempty"`
	StreamStart        string `json:"stream_start,omitempty"`
	StreamStartISO8601 string `json:"stream_start_iso8601,omitempty"`
	Title              string `json:"title,omitempty"`
}

// ServeStatusJSON answers GET /status-json.xsl, which needs no
// credentials, with the server's public status and that of the mounts
// that have a source, play their fallback or have listeners, and may
// have a public page: a mount that public_page leaves off the station
// index, or whose listeners must sign in, is left out too, and so is a
// mount whose listener address lists refuse the client. The mount
// query parameter limits the answer to that mount. The server's version
// is left out, as from the Server header, since it would tell anyone
// which known bugs the build has.
func (h *Handler) ServeStatusJSON(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		api.Error(w, http.StatusMethodNotAllowed, "/status-json.xsl accepts only GET.")
		return
	}
	sv := h.svc.Status()
	out := statusServer{
		Host: host(r), ServerID: "Skywave",
		ServerStart: sv.Started.Format(startFormat), ServerStartISO8601: sv.Started.Format(startISOFormat),
	}
	only := r.URL.Query().Get("mount")
	addr := auth.ClientAddr(r)
	var mounts []statusMount
	for _, m := range h.mounts.Mounts() {
		if only != "" && m.Path() != only || !api.Public(m) || !m.Access().AllowsAddr(addr) {
			continue
		}
		if st := m.Status(); isActive(st) {
			mounts = append(mounts, describeStatus(r, st))
		}
	}
	switch len(mounts) {
	case 0:
	case 1:
		out.Source = mounts[0]
	default:
		out.Source = mounts
	}
	hd := w.Header()
	hd.Set("Content-Type", "application/json; charset=utf-8")
	hd.Set("Cache-Control", "no-store")
	hd.Set("X-Content-Type-Options", "nosniff")
	// The status is public, so web players on other sites may read it.
	hd.Set("Access-Control-Allow-Origin", "*")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(statusJSON{Icestats: out}) // The client may already be gone; nothing to do.
}

// describeStatus returns the public description of st, for a request r.
func describeStatus(r *http.Request, st mount.Status) statusMount {
	out := statusMount{Listeners: st.Listeners, ListenURL: listenURL(r, st.Path), ServerType: st.ContentType, Title: st.Title}
	if src := st.Source; src != nil {
		start := src.Since.UTC()
		out.StreamStart, out.StreamStartISO8601 = start.Format(startFormat), start.Format(startISOFormat)
	}
	return out
}
