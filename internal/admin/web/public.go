// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package web

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/xogium/skywave/internal/admin/api"
)

// Paths of the public pages, which need no sign-in.
const (
	// StationsPath is the station index.
	StationsPath = "/"
	// ListenName is the last segment of a mount's public page, as in
	// /live/listen.
	ListenName = "listen"
)

// listenURL returns the address of the public page of the mount at
// path.
func listenURL(path string) string { return path + "/" + ListenName }

// listenPage is the content of a mount's public page.
type listenPage struct {
	Station api.Station
	// ArtBase is what the script takes off the addresses of cover art
	// stored here, as ownArt does, or empty.
	ArtBase string
	// Format names the stream's format for people, such as MP3.
	Format string
	// Songs lists the songs the mount played, or is nil when its page
	// does not.
	Songs *songList
}

// ServeStations answers GET / with the station index: every public
// mount on air, with what it plays and a link to its page.
func (h *Handler) ServeStations(w http.ResponseWriter, r *http.Request) {
	if !h.allow(w, r, http.MethodGet, http.MethodHead) {
		return
	}
	list := h.svc.Stations(r)
	for i := range list {
		list[i].ArtworkURL = h.ownArt(list[i].ArtworkURL)
	}
	h.render(w, r, http.StatusOK, "stations", view{Title: "Stations on air", Public: true, Script: true, Refresh: true, Data: list})
}

// ServeListen answers GET /{mount}/listen with the mount's public page:
// a player, what plays, and the station's details.
func (h *Handler) ServeListen(w http.ResponseWriter, r *http.Request, mountPath, _ string) {
	if !h.allow(w, r, http.MethodGet, http.MethodHead) {
		return
	}
	st, ok := h.svc.Station(r, mountPath)
	if !ok {
		h.render(w, r, http.StatusNotFound, "problem", view{Title: "No such station", Public: true,
			Data: fmt.Sprintf("There is no station at %s.", mountPath)})
		return
	}
	title := st.Name
	if title == "" {
		title = st.Path
	}
	st.ArtworkURL = h.ownArt(st.ArtworkURL)
	data := listenPage{Station: st, Format: format(st.ContentType)}
	if base := h.artBase.Load(); base != nil {
		data.ArtBase = *base
	}
	if st.ListsSongs {
		list := listSongs(st.Songs, r.URL.Query().Get(songsQuery) == "all", st.RewindType)
		data.Songs = &list
	}
	h.render(w, r, http.StatusOK, "listen", view{Title: title, Public: true, Script: true, Refresh: true, Replay: st.HLSType != "" || st.Rewinds && st.ListsSongs, Data: data})
}

// format names the stream format of contentType for people.
func format(contentType string) string {
	ct, _, _ := strings.Cut(contentType, ";")
	switch strings.ToLower(strings.TrimSpace(ct)) {
	case "audio/mpeg", "audio/mp3", "audio/x-mpeg", "audio/x-mp3", "audio/mpeg3":
		return "MP3"
	case "audio/aac", "audio/aacp", "audio/x-aac":
		return "AAC"
	case "audio/ogg", "application/ogg", "application/x-ogg", "audio/x-ogg", "audio/vorbis", "audio/speex":
		return "Ogg"
	case "audio/opus":
		return "Opus"
	case "audio/flac", "audio/x-flac":
		return "FLAC"
	case "audio/webm":
		return "WebM"
	}
	return ""
}
