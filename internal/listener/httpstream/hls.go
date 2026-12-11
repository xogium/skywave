// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package httpstream

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/hls"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/observe"
)

// sessionParam is the query parameter that carries an HLS session's ID.
const sessionParam = "session"

// sessionIDLen is the length of the IDs rand.Text returns: 26 base32
// characters, 128 random bits.
const sessionIDLen = 26

// minSessionIdle is the shortest an HLS session may go without a request
// before it ends.
const minSessionIdle = 10 * time.Second

// kickedMemory is how long the ID of a session an administrator ended is
// refused, so that its player does not slip back in on its next reload.
const kickedMemory = time.Minute

// endedMemory is how long the ID of a session that ended on its own,
// such as by going idle, may be resumed on a mount whose access rules
// restrict listeners, and maxEnded how many such IDs are remembered.
const (
	endedMemory = 10 * time.Minute
	maxEnded    = 1 << 16
)

// sweepInterval is how often ended sessions are looked for.
const sweepInterval = time.Second

var errSessionIdle = errors.New("no request used the HLS session within its idle time")

// session is one HLS listener: the player that loaded a mount's
// playlist, from its first request until it stops asking.
type session struct {
	id    string
	mount *mount.Mount
	rec   *mount.Listener
	grant *grant
	// stop ends the session with a cause.
	stop context.CancelCauseFunc
	// last is when a request last used the session, in Unix
	// nanoseconds, and idle how long it may go without one, in
	// nanoseconds.
	last, idle atomic.Int64
	limit      *time.Timer
	agent      string
}

// touch records a request that used the session.
func (s *session) touch(snap *hls.Snapshot) {
	s.last.Store(time.Now().UnixNano())
	s.idle.Store(int64(sessionIdle(snap)))
}

// sessionIdle returns how long a session of a mount whose segments snap
// describes may go without a request: three target durations, enough
// for a player that reloads its playlist once per target duration to
// miss two, and at least minSessionIdle.
func sessionIdle(snap *hls.Snapshot) time.Duration {
	return max(3*time.Duration(snap.Target)*time.Second, minSessionIdle)
}

// sessions holds the HLS sessions of every mount a Handler serves.
type sessions struct {
	mu   sync.Mutex
	byID map[string]*session
	// kicked holds when each session an administrator ended was ended.
	kicked map[string]time.Time
	// ended holds the sessions this process issued that ended
	// otherwise, within endedMemory, by ID.
	ended map[string]endedSession
	// sweeping is set once the sweep goroutine has started.
	sweeping sync.Once
}

// endedSession is the mount of a session that ended, and when.
type endedSession struct {
	mount *mount.Mount
	at    time.Time
}

// resumable returns id when a returning player may keep it for a new
// session on m, or "" when the session must get a new ID: an ID that is
// live on another mount is never shared, and on a mount whose access
// rules restrict listeners only an ID this process issued for that
// mount, whose session ended within endedMemory, is resumed. Otherwise
// whoever chose the ID could use the session that a listener with the
// right to play the mount then opened under it.
func (ss *sessions) resumable(id string, m *mount.Mount) string {
	if len(id) != sessionIDLen || !validID(id) {
		return ""
	}
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if s := ss.byID[id]; s != nil && s.mount != m {
		return ""
	}
	if !m.Access().Restricted() {
		return id
	}
	if e, ok := ss.ended[id]; ok && e.mount == m {
		return id
	}
	return ""
}

// get returns the live session id of m, or nil, and whether an
// administrator ended a session of that ID within kickedMemory.
func (ss *sessions) get(id string, m *mount.Mount) (s *session, kicked bool) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if _, ok := ss.kicked[id]; ok {
		return nil, true
	}
	s = ss.byID[id]
	if s == nil || s.mount != m {
		return nil, false
	}
	return s, false
}

// ServeHLSPlaylist handles a request for /{mount}/hls.m3u8. Without a
// session it applies the mount's access rules, as for a stream, admits
// the listener as a new session, and answers a multivariant playlist
// whose one variant is the media playlist of that session; with one, it
// answers the media playlist.
func (h *Handler) ServeHLSPlaylist(life context.Context, w http.ResponseWriter, r *http.Request, m *mount.Mount) {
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
	snap := m.HLS()
	id := r.URL.Query().Get(sessionParam)
	s, kicked := h.hls.get(id, m)
	switch {
	case kicked:
		reply(w, http.StatusForbidden, "An administrator ended this HLS session.\n")
		return
	case s != nil:
		if !m.Access().AllowsAddr(auth.ClientAddr(r)) {
			reply(w, http.StatusForbidden, "This address may not play this mount.\n")
			return
		}
		s.touch(snap)
		snap, status, msg := awaitPlaylist(r, m, snap)
		h.extendDeadline(w)
		if status != http.StatusOK {
			if msg != "" {
				w.Header().Set("Cache-Control", "no-store")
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
		w.Header().Set("Location", "hls.m3u8?"+q.Encode())
		w.Header().Set("Cache-Control", "no-store")
		reply(w, http.StatusFound, "This HLS session has a new ID.\n")
		return
	}
	body := snap.AppendMultivariant(nil, "hls.m3u8?"+q.Encode())
	h.writePlaylist(w, body, "no-store")
}

// validID reports whether id is made only of the characters rand.Text
// uses.
func validID(id string) bool {
	for _, c := range []byte(id) {
		if (c < 'A' || c > 'Z') && (c < '2' || c > '7') {
			return false
		}
	}
	return true
}

// unavailable returns why a mount whose segments snap describes has no
// HLS playlist to serve, or an empty string when it has one.
func unavailable(snap *hls.Snapshot) string {
	switch {
	case !snap.Enabled:
		return "HLS is turned off for this mount.\n"
	case snap.Running && !snap.Packaged:
		return "This mount's stream (" + snap.StreamType + ") cannot be served over HLS.\n"
	case len(snap.Segments) == 0 && !snap.Running:
		return "This mount has no source.\n"
	case len(snap.Segments) == 0:
		return "This mount has no HLS segment yet; try again in a few seconds.\n"
	}
	return ""
}

// startSession admits the listener whose record is rec, which g allowed
// on m, as an HLS session with ID id, or a new random ID when id is
// empty, counted as used now, with the idle time snap gives. The
// session lasts until ctx, whose cancellation rec's stop function is,
// ends. It answers a refused listener and returns nil.
func (h *Handler) startSession(ctx, life context.Context, w http.ResponseWriter, r *http.Request, m *mount.Mount, rec *mount.Listener, g *grant, id string, snap *hls.Snapshot) *session {
	stop := rec.Stop()
	if id == "" {
		id = rand.Text()
	}
	rec.StayOnMount()
	if !h.admit(w, r, m, rec) {
		stop(nil)
		h.leave(life, m, g)
		return nil
	}
	h.counters.ListenerConnections.Add(1)
	s := &session{id: id, mount: m, rec: rec, grant: g, stop: stop, agent: r.UserAgent()}
	// Counted as used before the sweep can see it, which would otherwise
	// find it idle since time zero.
	s.touch(snap)
	if g.limit > 0 {
		s.limit = time.AfterFunc(g.limit, func() { stop(errTimeLimitEnded) })
	}
	h.hls.mu.Lock()
	if old := h.hls.byID[id]; old != nil {
		if old.mount != m {
			// Taken on another mount since resumable looked: never
			// end another mount's session.
			id = rand.Text()
		} else {
			// The same ID admitted twice at once: the newer session
			// replaces the older.
			old.stop(context.Canceled)
		}
	}
	s.id = id
	h.hls.byID[id] = s
	delete(h.hls.ended, id)
	h.hls.mu.Unlock()
	context.AfterFunc(ctx, func() { h.endSession(life, s, context.Cause(ctx)) })
	h.log.Info("An HLS listener started a session.", observe.ID("SW-HLS-SESSION-STARTED"), "mount", m.Path(), "remote", r.RemoteAddr,
		"user_agent", r.UserAgent(), "listener", rec.ID())
	return s
}

// endSession removes the session s once it has ended because of cause,
// uncounts it, tells the webhook that admitted it, and logs why.
func (h *Handler) endSession(life context.Context, s *session, cause error) {
	h.hls.mu.Lock()
	if h.hls.byID[s.id] == s {
		delete(h.hls.byID, s.id)
	}
	if errors.Is(cause, mount.ErrKicked) {
		h.hls.kicked[s.id] = time.Now()
	} else if len(h.hls.ended) < maxEnded {
		h.hls.ended[s.id] = endedSession{mount: s.mount, at: time.Now()}
	}
	h.hls.mu.Unlock()
	if s.limit != nil {
		s.limit.Stop()
	}
	h.release(s.rec)
	h.leave(life, s.mount, s.grant)
	attrs := []any{"mount", s.mount.Path(), "remote", s.rec.Remote(), "user_agent", s.agent, "listener", s.rec.ID()}
	switch {
	case errors.Is(cause, mount.ErrKicked):
		h.log.Info("An HLS listener's session was ended by an administrator.", attrs...)
	case errors.Is(cause, errTimeLimitEnded):
		h.log.Info("An HLS listener's session ended because the time the mount's webhook allowed it has passed.", attrs...)
	case errors.Is(cause, errSessionIdle):
		h.log.Info("An HLS listener's session ended because its player stopped asking for the playlist.", attrs...)
	case life.Err() != nil:
		h.log.Info("An HLS listener's session ended because Skywave is shutting down.", attrs...)
	default:
		h.log.Info("An HLS listener's session ended.", append(attrs, "reason", cause)...)
	}
}

// startSweep starts, once, the goroutine that ends idle sessions and
// forgets the IDs of kicked ones, until life ends; Wait waits for it.
func (h *Handler) startSweep(life context.Context) {
	h.hls.sweeping.Do(func() {
		h.active.Go(func() {
			t := time.NewTicker(sweepInterval)
			defer t.Stop()
			for {
				select {
				case <-life.Done():
					return
				case now := <-t.C:
					h.sweep(now)
				}
			}
		})
	})
}

// sweep ends the sessions that have gone without a request for longer
// than their idle time and forgets kicked IDs older than kickedMemory.
func (h *Handler) sweep(now time.Time) {
	var idle []*session
	h.hls.mu.Lock()
	for _, s := range h.hls.byID {
		if now.UnixNano()-s.last.Load() > s.idle.Load() {
			idle = append(idle, s)
		}
	}
	for id, at := range h.hls.kicked {
		if now.Sub(at) > kickedMemory {
			delete(h.hls.kicked, id)
		}
	}
	for id, e := range h.hls.ended {
		if now.Sub(e.at) > endedMemory {
			delete(h.hls.ended, id)
		}
	}
	h.hls.mu.Unlock()
	// Stopping runs endSession, which takes the lock.
	for _, s := range idle {
		s.stop(errSessionIdle)
	}
}

// Sessions returns how many HLS sessions are open on every mount.
func (h *Handler) Sessions() int {
	h.hls.mu.Lock()
	defer h.hls.mu.Unlock()
	return len(h.hls.byID)
}

// segmentPrefix returns the relative URL, from the playlist of the mount
// at mountPath, of the directory that holds its segments: as many ../ as
// the playlist's directory is deep, then hls and the mount path.
func segmentPrefix(mountPath string) string {
	return strings.Repeat("../", strings.Count(mountPath, "/")) + "hls" + mountPath + "/"
}

// Delivery directives of a blocking playlist reload
// (draft-pantos-hls-rfc8216bis section 6.2.5).
const (
	msnParam  = "_HLS_msn"
	partParam = "_HLS_part"
)

// awaitPlaylist waits, for a request with delivery directives, until
// the playlist of m holds the segment or part they ask for, starting
// from snap, as section 6.2.5.2 describes, and returns the snapshot to
// answer with and 200. A request without directives, or for a mount
// that cuts no parts and so offers no blocking reloads, is answered at
// once. Otherwise it returns 400 for directives that are malformed or
// ask too far ahead, 503 when three target durations pass first, with
// a message; and 0 with none when the player went away.
func awaitPlaylist(r *http.Request, m *mount.Mount, snap *hls.Snapshot) (*hls.Snapshot, int, string) {
	if snap.PartTarget <= 0 {
		return snap, http.StatusOK, ""
	}
	msn, part, ok, msg := parseDirectives(r.URL.Query())
	switch {
	case msg != "":
		return nil, http.StatusBadRequest, msg
	case !ok:
		return snap, http.StatusOK, ""
	}
	// The last segment or part the playlist holds is in segment last.
	last := snap.Next
	if len(snap.Current) == 0 && last > 0 {
		last--
	}
	if msn > last && msn-last > 2 {
		return nil, http.StatusBadRequest, "_HLS_msn is more than two segments ahead of the playlist.\n"
	}
	// The advance part limit: three parts, or three seconds of shorter
	// parts. A part of a later segment counts from the first part of the
	// one after the segment being cut.
	limit := 3
	if snap.PartTarget < time.Second {
		limit = int((3*time.Second + snap.PartTarget - 1) / snap.PartTarget)
	}
	switch {
	case part < 0 || msn < snap.Next:
	case msn == snap.Next && part > len(snap.Current)-1+limit, msn > snap.Next && part >= limit:
		return nil, http.StatusBadRequest, "_HLS_part is too far ahead of the playlist's last part.\n"
	}
	ready := func(snap *hls.Snapshot) bool {
		if part < 0 {
			return msn < snap.Next
		}
		return snap.HasPart(msn, part)
	}
	if ready(snap) {
		return snap, http.StatusOK, ""
	}
	timer := time.NewTimer(3 * time.Duration(snap.Target) * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-r.Context().Done():
			return nil, 0, ""
		case <-timer.C:
			return nil, http.StatusServiceUnavailable, "The playlist did not reach the segment or part asked for within three target durations.\n"
		case <-snap.Changed():
			snap = m.HLS()
			if ready(snap) {
				return snap, http.StatusOK, ""
			}
		}
	}
}

// parseDirectives parses the delivery directives of q: the media
// sequence number of _HLS_msn and the part index of _HLS_part, or -1
// without one, and whether there are any. It returns a message for the
// player when they are not valid.
func parseDirectives(q url.Values) (msn uint64, part int, ok bool, msg string) {
	msnText, partText := q.Get(msnParam), q.Get(partParam)
	if msnText == "" {
		if partText != "" {
			return 0, 0, false, "_HLS_part needs _HLS_msn.\n"
		}
		return 0, 0, false, ""
	}
	msn, err := strconv.ParseUint(msnText, 10, 64)
	if err != nil {
		return 0, 0, false, "_HLS_msn is not a media sequence number.\n"
	}
	if partText == "" {
		return msn, -1, true, ""
	}
	n, err := strconv.ParseUint(partText, 10, 16)
	if err != nil {
		return 0, 0, false, "_HLS_part is not a part index.\n"
	}
	return msn, int(n), true, ""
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

// awaitPart waits until part index of segment seq of m exists, when it
// is the part the playlist hints at next, and returns it, or nil when
// it never will, or when three target durations pass, the player goes
// away, or the mount's stream ends first.
func awaitPart(r *http.Request, m *mount.Mount, snap *hls.Snapshot, seq uint64, index int) *hls.Part {
	if p := snap.Part(seq, index); p != nil || snap.PartTarget <= 0 || !snap.Running || seq != snap.Next || index != len(snap.Current) {
		return p
	}
	timer := time.NewTimer(3 * time.Duration(snap.Target) * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-r.Context().Done():
			return nil
		case <-timer.C:
			return nil
		case <-snap.Changed():
			snap = m.HLS()
			if p := snap.Part(seq, index); p != nil || !snap.Running || seq != snap.Next {
				return p
			}
		}
	}
}

// writeMedia answers with the media playlist of m, whose segments snap
// describes, for session id. On a mount whose access rules restrict
// listeners, segment URLs carry the session, which segment requests must
// show.
func (h *Handler) writeMedia(w http.ResponseWriter, r *http.Request, m *mount.Mount, snap *hls.Snapshot, id string) {
	if msg := unavailable(snap); msg != "" {
		reply(w, http.StatusNotFound, msg)
		return
	}
	prefix := segmentPrefix(m.Path())
	suffix, cache := "", "max-age=1"
	if m.Access().Restricted() {
		suffix, cache = "?"+sessionParam+"="+url.QueryEscape(id), "private, max-age=1"
	}
	if r.URL.Query().Get(msnParam) != "" && snap.PartTarget > 0 {
		// A blocking reload's answer stays right for longer, which the
		// draft recommends caches keep for six target durations
		// (appendix B.1).
		cache = "max-age=" + strconv.Itoa(6*snap.Target)
		if m.Access().Restricted() {
			cache = "private, " + cache
		}
	}
	body := snap.AppendLowLatency(nil, func(dst []byte, seq uint64, ext string) []byte {
		dst = append(dst, prefix...)
		dst = strconv.AppendUint(dst, seq, 10)
		dst = append(dst, '.')
		dst = append(dst, ext...)
		return append(dst, suffix...)
	}, func(dst []byte, seq uint64, index int, ext string) []byte {
		dst = append(dst, prefix...)
		dst = strconv.AppendUint(dst, seq, 10)
		dst = append(dst, '.')
		dst = strconv.AppendInt(dst, int64(index), 10)
		dst = append(dst, '.')
		dst = append(dst, ext...)
		return append(dst, suffix...)
	})
	if r.Method == http.MethodHead {
		h.writePlaylistHead(w, cache)
		return
	}
	h.writePlaylist(w, body, cache)
}

// writePlaylistHead answers a HEAD request for a playlist.
func (h *Handler) writePlaylistHead(w http.ResponseWriter, cache string) {
	w.Header().Set("Content-Type", hls.PlaylistType)
	w.Header().Set("Cache-Control", cache)
	w.WriteHeader(http.StatusOK)
}

// writePlaylist answers with the playlist body.
func (h *Handler) writePlaylist(w http.ResponseWriter, body []byte, cache string) {
	w.Header().Set("Content-Type", hls.PlaylistType)
	w.Header().Set("Cache-Control", cache)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	h.writeBody(w, body)
}

// extendDeadline gives the response listener_write_timeout from now,
// which also lets a response that waited for a part or a playlist
// outlast the server's own write timeout.
func (h *Handler) extendDeadline(w http.ResponseWriter) {
	rc := http.NewResponseController(w)
	// A writer without deadlines still gets the body; the server's own
	// timeouts then apply.
	if err := rc.SetWriteDeadline(time.Now().Add(time.Duration(h.writeTimeout.Load()))); err != nil && !errors.Is(err, http.ErrNotSupported) {
		h.log.Debug("The write deadline of an HLS response could not be set.", "error", err)
	}
}

// writeBody writes body, giving the write listener_write_timeout.
func (h *Handler) writeBody(w http.ResponseWriter, body []byte) {
	h.extendDeadline(w)
	w.WriteHeader(http.StatusOK)
	//nolint:gosec // Playlists and audio segments, sent with their own Content-Type.
	if _, err := w.Write(body); err != nil {
		// The player went away; its next request, if any, starts over.
		h.log.Debug("An HLS response could not be written.", "error", err)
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
	s, kicked := h.hls.get(r.URL.Query().Get(sessionParam), m)
	switch {
	case kicked:
		reply(w, http.StatusForbidden, "An administrator ended this HLS session.\n")
		return
	case s == nil && access.Restricted():
		reply(w, http.StatusForbidden, "This HLS session has ended or is not valid; load the mount's playlist again.\n")
		return
	case s != nil:
		s.touch(snap)
	}
	seq, index, ext, ok := parseSegmentName(name)
	var data []byte
	switch {
	case !ok:
	case index >= 0:
		if ext == snap.Ext {
			if p := awaitPart(r, m, snap, seq, index); p != nil {
				data = p.Data
			}
			h.extendDeadline(w)
		}
	case ext == snap.Ext:
		if seg := snap.Segment(seq); seg != nil {
			data = seg.Data
		}
	case ext == hls.InitExt:
		if init := snap.Init(seq); init != nil {
			data = init.Data
		}
	}
	if data == nil {
		reply(w, http.StatusNotFound, "This HLS segment does not exist or is no longer kept.\n")
		return
	}
	cache := "public, max-age=" + strconv.Itoa(int(snap.Retention/time.Second))
	if access.Restricted() {
		cache = "private, max-age=" + strconv.Itoa(int(snap.Retention/time.Second))
	}
	w.Header().Set("Content-Type", snap.ContentType)
	w.Header().Set("Cache-Control", cache)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	h.writeBody(w, data)
	var hint uint64
	if s != nil {
		s.rec.AddSent(int64(len(data)))
		hint = s.rec.ID()
	} else {
		hint = seq
	}
	h.counters.ListenerSentBytes.Add(hint, uint64(len(data)))
}
