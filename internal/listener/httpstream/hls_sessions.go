// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package httpstream

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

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
