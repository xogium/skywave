// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package icecastcompat

import (
	"encoding/xml"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/observe"
)

// Paths of the endpoints that describe the server, its mounts and their
// listeners.
const (
	ListMountsPath  = "/admin/listmounts"
	ListClientsPath = "/admin/listclients"
	StatsPath       = "/admin/stats"
	StatsXMLPath    = "/admin/stats.xml"
)

// Time formats of the start times in the statistics.
const (
	startFormat    = "Mon, 02 Jan 2006 15:04:05 -0700"
	startISOFormat = "2006-01-02T15:04:05-0700"
)

// authorize checks that r uses GET and carries the administrator's
// credentials, or m's source credentials when m is not nil, and reports
// whether r may go on. When it may not, authorize has answered it.
func (h *Handler) authorize(w http.ResponseWriter, r *http.Request, m *mount.Mount) bool {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		respond(w, http.StatusMethodNotAllowed, fmt.Sprintf("%s accepts only GET.", r.URL.Path))
		return false
	}
	if f := h.svc.Check(r, m, "An administration request", observe.NewMessageID("SW-ADMIN-AUTH-FAILED")); f != nil {
		f.SetHeaders(w.Header())
		respond(w, f.Status, f.Message)
		return false
	}
	return true
}

// mountParam returns the mount named by r's mount query parameter, or
// answers 400 or 404 and returns nil.
func (h *Handler) mountParam(w http.ResponseWriter, r *http.Request) *mount.Mount {
	path := r.URL.Query().Get("mount")
	if path == "" {
		respond(w, http.StatusBadRequest, "The mount parameter is missing.")
		return nil
	}
	m := h.mounts.Lookup(path)
	if m == nil {
		respond(w, http.StatusNotFound, fmt.Sprintf("There is no mount at %s.", path))
	}
	return m
}

// active returns the status of every mount that has a source, plays its
// fallback or has listeners, in order of path: the mounts the
// Icecast-compatible lists describe.
func (h *Handler) active() []mount.Status {
	var out []mount.Status
	for _, m := range h.mounts.Mounts() {
		if st := m.Status(); isActive(st) {
			out = append(out, st)
		}
	}
	return out
}

// isActive reports whether a mount of status st has a source, plays its
// fallback or has listeners.
func isActive(st mount.Status) bool {
	return st.Source != nil || st.PlayingFallback || st.Listeners > 0
}

// host returns the host name in r's Host header, without a port.
func host(r *http.Request) string {
	if name, _, err := net.SplitHostPort(r.Host); err == nil {
		return name
	}
	return r.Host
}

// listenURL returns the URL a listener reaches path at, through the
// address r was sent to.
func listenURL(r *http.Request, path string) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host + path
}

// addrHost returns the address in a host:port remote address.
func addrHost(remote string) string {
	if name, _, err := net.SplitHostPort(remote); err == nil {
		return name
	}
	return remote
}

// mountList is the body of GET /admin/listmounts.
type mountList struct {
	XMLName xml.Name     `xml:"icestats"`
	Mounts  []mountEntry `xml:"source"`
}

// mountEntry describes one mount in /admin/listmounts.
type mountEntry struct {
	Mount       string `xml:"mount,attr"`
	Fallback    string `xml:"fallback"`
	Listeners   int64  `xml:"listeners"`
	Connected   int64  `xml:"Connected"`
	ContentType string `xml:"content-type"`
}

// ServeListMounts answers GET /admin/listmounts for an administrator with
// the mounts that have a source, play their fallback or have listeners.
func (h *Handler) ServeListMounts(w http.ResponseWriter, r *http.Request) {
	if !h.authorize(w, r, nil) {
		return
	}
	now := time.Now()
	list := mountList{}
	for _, st := range h.active() {
		e := mountEntry{Mount: st.Path, Fallback: st.Fallback, Listeners: st.Listeners, ContentType: st.ContentType}
		if st.Source != nil {
			e.Connected = seconds(st.Source.Since, now)
		}
		list.Mounts = append(list.Mounts, e)
	}
	writeXML(w, http.StatusOK, list)
}

// clientList is the body of GET /admin/listclients.
type clientList struct {
	XMLName xml.Name    `xml:"icestats"`
	Mount   clientMount `xml:"source"`
}

// clientMount is the mount whose listeners /admin/listclients lists.
type clientMount struct {
	Mount     string        `xml:"mount,attr"`
	Count     int           `xml:"Listeners"`
	Listeners []clientEntry `xml:"listener"`
}

// clientEntry describes one listener in /admin/listclients.
type clientEntry struct {
	IP        string `xml:"IP"`
	UserAgent string `xml:"UserAgent"`
	Connected int64  `xml:"Connected"`
	ID        uint64 `xml:"ID"`
}

// ServeListClients answers GET /admin/listclients?mount=... for an
// administrator or the mount's source with the mount's listeners.
func (h *Handler) ServeListClients(w http.ResponseWriter, r *http.Request) {
	m := h.mountParam(w, r)
	if m == nil || !h.authorize(w, r, m) {
		return
	}
	now := time.Now()
	listeners := m.ListListeners()
	list := clientList{Mount: clientMount{Mount: m.Path(), Count: len(listeners)}}
	for _, l := range listeners {
		list.Mount.Listeners = append(list.Mount.Listeners, clientEntry{
			IP: addrHost(l.Remote), UserAgent: l.UserAgent, Connected: seconds(l.Since, now), ID: l.ID,
		})
	}
	writeXML(w, http.StatusOK, list)
}

// stats is the body of GET /admin/stats.
type stats struct {
	XMLName            xml.Name     `xml:"icestats"`
	Host               string       `xml:"host"`
	Listeners          int64        `xml:"listeners"`
	ServerID           string       `xml:"server_id"`
	ServerStart        string       `xml:"server_start"`
	ServerStartISO8601 string       `xml:"server_start_iso8601"`
	Sources            int          `xml:"sources"`
	Mounts             []statsMount `xml:"source"`
}

// statsMount describes one mount in /admin/stats.
type statsMount struct {
	Mount              string `xml:"mount,attr"`
	Listeners          int64  `xml:"listeners"`
	ListenURL          string `xml:"listenurl"`
	MaxListeners       string `xml:"max_listeners"`
	ServerType         string `xml:"server_type,omitempty"`
	SourceIP           string `xml:"source_ip,omitempty"`
	StreamStart        string `xml:"stream_start,omitempty"`
	StreamStartISO8601 string `xml:"stream_start_iso8601,omitempty"`
	Title              string `xml:"title,omitempty"`
	UserAgent          string `xml:"user_agent,omitempty"`
}

// ServeStats answers GET /admin/stats and GET /admin/stats.xml for an
// administrator with the server's statistics and those of the mounts
// that have a source, play their fallback or have listeners.
func (h *Handler) ServeStats(w http.ResponseWriter, r *http.Request) {
	if !h.authorize(w, r, nil) {
		return
	}
	sv := h.svc.Status()
	out := stats{
		Host: host(r), Listeners: sv.Listeners, ServerID: "Skywave " + sv.Version,
		ServerStart: sv.Started.Format(startFormat), ServerStartISO8601: sv.Started.Format(startISOFormat),
	}
	for _, st := range h.active() {
		e := statsMount{
			Mount: st.Path, Listeners: st.Listeners, ListenURL: listenURL(r, st.Path),
			MaxListeners: "unlimited", ServerType: st.ContentType, Title: st.Title,
		}
		if st.MaxListeners > 0 {
			e.MaxListeners = strconv.Itoa(st.MaxListeners)
		}
		if src := st.Source; src != nil {
			out.Sources++
			start := src.Since.UTC()
			e.SourceIP, e.UserAgent = addrHost(src.Remote), src.UserAgent
			e.StreamStart, e.StreamStartISO8601 = start.Format(startFormat), start.Format(startISOFormat)
		}
		out.Mounts = append(out.Mounts, e)
	}
	writeXML(w, http.StatusOK, out)
}

// seconds returns the whole seconds from t to now.
func seconds(t, now time.Time) int64 { return int64(now.Sub(t) / time.Second) }
