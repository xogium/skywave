// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package httpstream

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/hls"
	"github.com/xogium/skywave/internal/mount"
)

// ServeHLSPlaylist handles a request for /{mount}/hls.m3u8. Without a
// session it applies the mount's access rules, as for a stream, admits
// the listener as a new session, and answers a multivariant playlist
// whose one variant is the media playlist of that session; with one, it
// answers the media playlist. With rewind, it does the same for
// /{mount}/hls-rewind.m3u8, whose playlist lists all that the mount's
// hls_rewind covers; a session may load both.
func (h *Handler) ServeHLSPlaylist(life context.Context, w http.ResponseWriter, r *http.Request, m *mount.Mount, rewind bool) {
	// Web players on other sites' pages, such as hls.js, read
	// playlists and segments with fetch, which needs this; browsers
	// send no cookies or logins with such requests.
	w.Header().Set("Access-Control-Allow-Origin", "*")
	if !IsListenerMethod(r.Method) {
		w.Header().Set("Allow", "GET, HEAD")
		reply(w, http.StatusMethodNotAllowed, "Use GET or HEAD for an HLS playlist.\n")
		return
	}
	h.startSweep(life)
	name, view := "hls.m3u8", m.HLS
	if rewind {
		name, view = "hls-rewind.m3u8", func() *hls.Snapshot { return m.HLS().Rewind() }
	}
	snap := view()
	id := r.URL.Query().Get(sessionParam)
	s, refusal := h.hls.get(id, m)
	switch {
	case refusal != "":
		reply(w, http.StatusForbidden, refusal)
		return
	case s != nil:
		if !m.Access().AllowsAddr(auth.ClientAddr(r)) {
			reply(w, http.StatusForbidden, "This address may not play this mount.\n")
			return
		}
		if snap == nil {
			reply(w, http.StatusNotFound, noRewind)
			return
		}
		s.touch(snap)
		h.extendDeadlineBy(w, longestWait(snap))
		waited := s.wait()
		snap, status, msg := awaitPlaylist(r, view, snap)
		waited()
		h.extendDeadline(w)
		if status != http.StatusOK {
			if msg != "" {
				reply(w, status, msg)
			}
			return
		}
		s.touch(snap)
		h.writeMedia(w, r, m, snap, s.id)
		return
	}
	// A new listener, or one whose session ended: it must be admitted
	// again. One that names a session it may resume keeps that ID, since
	// its player will go on reloading the URL that holds it; one that
	// names another is sent to the media playlist of a new session.
	asked := id
	id = h.hls.resumable(id, m)
	ctx, stop := context.WithCancelCause(life)
	rec := mount.NewListener(r.RemoteAddr, r.UserAgent(), stop)
	g := h.authorize(w, r, m, rec)
	if g == nil {
		stop(nil)
		return
	}
	if msg := unavailable(snap); msg != "" {
		stop(nil)
		h.leave(life, m, g)
		reply(w, http.StatusNotFound, msg)
		return
	}
	if r.Method == http.MethodHead {
		stop(nil)
		h.leave(life, m, g)
		h.writePlaylistHead(w, "no-store")
		return
	}
	s = h.startSession(ctx, life, w, r, m, rec, g, id, snap)
	if s == nil {
		return
	}
	q := r.URL.Query()
	q.Set(sessionParam, s.id)
	switch {
	case asked != "" && s.id == asked:
		h.writeMedia(w, r, m, snap, s.id)
		return
	case asked != "":
		w.Header().Set("Location", name+"?"+q.Encode())
		reply(w, http.StatusFound, "This HLS session has a new ID.\n")
		return
	}
	body := snap.AppendMultivariant(nil, name+"?"+q.Encode())
	h.writePlaylist(w, body, "no-store")
}

// noRewind answers a request for a rewind playlist of a mount without
// one.
const noRewind = "This mount keeps no HLS rewind.\n"

// unavailable returns why a mount whose segments snap describes has no
// HLS playlist to serve, or an empty string when it has one. A nil snap
// is that of a rewind playlist the mount does not have.
func unavailable(snap *hls.Snapshot) string {
	switch {
	case snap == nil:
		return noRewind
	case !snap.Enabled:
		return "HLS is turned off for this mount.\n"
	case snap.Running && !snap.Packaged:
		return "This mount's stream (" + snap.StreamType + ") cannot be served over HLS.\n"
	case snap.OffAir(time.Now()), len(snap.Listed()) == 0 && !snap.Running:
		return "This mount has no source.\n"
	case len(snap.Listed()) == 0:
		return "This mount has no HLS segment yet; try again in a few seconds.\n"
	}
	return ""
}

// segmentPrefix returns the relative URL, from the playlist of the mount
// at mountPath, of the directory that holds its segments: as many ../ as
// the playlist's directory is deep, then hls and the mount path.
func segmentPrefix(mountPath string) string {
	return strings.Repeat("../", strings.Count(mountPath, "/")) + "hls" + mountPath + "/"
}

// parseSegmentName parses the last element of a segment's URL: a
// segment's sequence number and extension; a part's segment number,
// index and extension, with index -1 for a whole segment; or an
// initialization segment's number and mp4.
func parseSegmentName(name string) (seq uint64, index int, ext string, ok bool) {
	seqText, ext, ok := strings.Cut(name, ".")
	if !ok {
		return 0, 0, "", false
	}
	seq, err := strconv.ParseUint(seqText, 10, 64)
	if err != nil {
		return 0, 0, "", false
	}
	indexText, partExt, isPart := strings.Cut(ext, ".")
	if !isPart {
		return seq, -1, ext, true
	}
	n, err := strconv.ParseUint(indexText, 10, 16)
	if err != nil {
		return 0, 0, "", false
	}
	return seq, int(n), partExt, true
}

// writeMedia answers with the media playlist of m, whose segments snap
// describes, for session id. On a mount whose access rules restrict
// listeners, segment URLs carry the session, which segment requests must
// show; only on one that anyone may play may shared caches keep the
// playlist.
func (h *Handler) writeMedia(w http.ResponseWriter, r *http.Request, m *mount.Mount, snap *hls.Snapshot, id string) {
	if msg := unavailable(snap); msg != "" {
		reply(w, http.StatusNotFound, msg)
		return
	}
	suffix, cache := "", "max-age=1"
	if m.Access().Restricted() {
		suffix = "?" + sessionParam + "=" + url.QueryEscape(id)
	}
	if msn, part, ok, _ := parseDirectives(r.URL.Query()); ok && snap.PartTarget > 0 && holds(snap, msn, part) {
		// A blocking reload's answer stays right for longer, which the
		// draft recommends caches keep for six target durations
		// (appendix B.1). One that resumes an ended session is answered
		// at once, and may lack what it asked for.
		cache = "max-age=" + strconv.Itoa(6*snap.Target)
	}
	if !m.Access().Open() {
		cache = "private, " + cache
	}
	if r.Method == http.MethodHead {
		h.writePlaylistHead(w, cache)
		return
	}
	playlist := snap.Shared(segmentPrefix(m.Path()), skips(r.URL.Query()))
	h.playlistHeaders(w, playlist.Size(suffix), cache)
	h.extendDeadline(w)
	w.WriteHeader(http.StatusOK)
	if err := playlist.WriteWith(w, suffix); err != nil {
		// The player went away; its next request, if any, starts over.
		h.log.Debug("An HLS playlist could not be written.", "error", err)
	}
}

// writePlaylistHead answers a HEAD request for a playlist.
func (h *Handler) writePlaylistHead(w http.ResponseWriter, cache string) {
	w.Header().Set("Content-Type", hls.PlaylistType)
	w.Header().Set("Cache-Control", cache)
	w.WriteHeader(http.StatusOK)
}

// writePlaylist answers with the playlist body.
func (h *Handler) writePlaylist(w http.ResponseWriter, body []byte, cache string) {
	h.playlistHeaders(w, len(body), cache)
	h.writeBody(w, body)
}

// playlistHeaders sets the headers of a playlist of size bytes.
func (h *Handler) playlistHeaders(w http.ResponseWriter, size int, cache string) {
	w.Header().Set("Content-Type", hls.PlaylistType)
	w.Header().Set("Cache-Control", cache)
	w.Header().Set("Content-Length", strconv.Itoa(size))
}

// extendDeadline gives the response listener_write_timeout from now,
// which also lets a response that waited for a part or a playlist
// outlast the server's own write timeout.
func (h *Handler) extendDeadline(w http.ResponseWriter) { h.extendDeadlineBy(w, 0) }

// extendDeadlineBy does what extendDeadline does for a response that may
// wait for up to wait first. Over HTTP/2, a stream whose write deadline
// passes is reset even when nothing is being written, so the deadline has
// to be moved before the wait.
func (h *Handler) extendDeadlineBy(w http.ResponseWriter, wait time.Duration) {
	rc := http.NewResponseController(w)
	// A writer without deadlines still gets the body; the server's own
	// timeouts then apply.
	if err := rc.SetWriteDeadline(time.Now().Add(wait + time.Duration(h.writeTimeout.Load()))); err != nil && !errors.Is(err, http.ErrNotSupported) {
		h.log.Debug("The write deadline of an HLS response could not be set.", "error", err)
	}
}

// writeBody writes body, giving the write listener_write_timeout.
func (h *Handler) writeBody(w http.ResponseWriter, body ...[]byte) {
	h.extendDeadline(w)
	w.WriteHeader(http.StatusOK)
	for _, b := range body {
		//nolint:gosec // Playlists and audio segments, sent with their own Content-Type.
		if _, err := w.Write(b); err != nil {
			// The player went away; its next request, if any, starts over.
			h.log.Debug("An HLS response could not be written.", "error", err)
			return
		}
	}
}

// writeFile writes the rest of file, giving the write
// listener_write_timeout. On a plain connection, the operating system
// sends it without copying it into Skywave.
func (h *Handler) writeFile(w http.ResponseWriter, file *os.File) {
	h.extendDeadline(w)
	w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(w, file); err != nil {
		// The player went away; its next request, if any, starts over.
		h.log.Debug("An HLS segment kept on disk could not be written to a listener.", "error", err)
	}
}

// ServeHLSSegment handles a request for /hls/{mount}/{name}, where name
// is a segment's sequence number and extension; for a partial segment,
// its segment's number, its index and the extension; or for an fMP4
// initialization segment, the number that names it and mp4. A request
// for the part a playlist hints at next waits until it is cut.
func (h *Handler) ServeHLSSegment(w http.ResponseWriter, r *http.Request, m *mount.Mount, name string) {
	// Web players on other sites' pages, such as hls.js, read
	// playlists and segments with fetch, which needs this; browsers
	// send no cookies or logins with such requests.
	w.Header().Set("Access-Control-Allow-Origin", "*")
	if !IsListenerMethod(r.Method) {
		w.Header().Set("Allow", "GET, HEAD")
		reply(w, http.StatusMethodNotAllowed, "Use GET or HEAD for an HLS segment.\n")
		return
	}
	access := m.Access()
	if !access.AllowsAddr(auth.ClientAddr(r)) {
		reply(w, http.StatusForbidden, "This address may not play this mount.\n")
		return
	}
	snap := m.HLS()
	s, refusal := h.hls.get(r.URL.Query().Get(sessionParam), m)
	switch {
	case refusal != "":
		reply(w, http.StatusForbidden, refusal)
		return
	case s == nil && access.Restricted():
		reply(w, http.StatusForbidden, "This HLS session has ended or is not valid; load the mount's playlist again.\n")
		return
	case s != nil:
		s.touch(snap)
	}
	seq, index, ext, ok := parseSegmentName(name)
	var head, data []byte // A partial segment's tags, if any, and the rest.
	var contentType string
	var size int
	var file *os.File // Holds the segment instead of data when it is on disk.
	switch {
	case !ok:
	case index >= 0:
		p := snap.Part(seq, index)
		if p == nil && ext == snap.Ext {
			h.extendDeadlineBy(w, longestWait(snap))
			p = awaitPart(r, m, snap, seq, index)
		}
		if p != nil && p.Ext == ext {
			head, data, contentType = p.Head, p.Body, p.ContentType
		}
		h.extendDeadline(w)
	case ext == hls.InitExt:
		if init := snap.Init(seq); init != nil {
			data, contentType = init.Data, hls.InitContentType
		}
	default:
		if seg := snap.Segment(seq); seg != nil && seg.Ext == ext {
			contentType = seg.ContentType
			if data = seg.Data; data == nil {
				release := h.openFile(auth.ClientAddr(r))
				if release == nil {
					w.Header().Set("Retry-After", "1")
					reply(w, http.StatusServiceUnavailable, "Too many HLS segments are being read from disk; try again in a moment.\n")
					return
				}
				defer release()
				// Errors other than that the segment is too old are
				// logged there.
				if f, err := seg.Open(); err == nil {
					file = f
					defer f.Close() //nolint:errcheck // It was only read.
				}
				size = seg.Size
			}
		}
	}
	if data == nil && file == nil {
		reply(w, http.StatusNotFound, "This HLS segment does not exist or is no longer kept.\n")
		return
	}
	if data != nil {
		size = len(head) + len(data)
	}
	cache := "public, max-age=" + strconv.Itoa(int(snap.Retention/time.Second))
	if !access.Open() {
		// A shared cache would not apply the mount's rules.
		cache = "private, max-age=" + strconv.Itoa(int(snap.Retention/time.Second))
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", cache)
	w.Header().Set("Content-Length", strconv.Itoa(size))
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	if file != nil {
		h.writeFile(w, file)
	} else {
		h.writeBody(w, head, data)
	}
	var hint uint64
	if s != nil {
		s.rec.AddSent(int64(size))
		hint = s.rec.ID()
	} else {
		hint = seq
	}
	h.counters.ListenerSentBytes.Add(hint, uint64(size))
}
