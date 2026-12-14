// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package mount

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// listenerShards is how many independently locked sets a mount keeps its
// listeners in, so that listeners connecting and leaving at once rarely
// wait for each other.
const listenerShards = 16

// ErrKicked is the cause a listener's stop function is called with when
// an administrator disconnects it.
var ErrKicked = errors.New("an administrator disconnected the listener")

// Listener is the record of one connected listener: who it is and how
// much it has received, as the administration interfaces list it, and
// which mount it belongs to, which a move can change.
type Listener struct {
	id     uint64
	remote string
	agent  string
	since  time.Time
	// sent counts the bytes written to the listener.
	sent atomic.Int64
	// stop ends the listener's stream.
	stop context.CancelCauseFunc
	// moved receives a value when the listener is moved to another
	// mount.
	moved chan struct{}
	// stays is set for a listener that moves leave on its mount.
	stays bool

	// mu guards the fields below. It is taken before a shard's lock.
	mu sync.Mutex
	// mount is the mount the listener belongs to, nil once it has left.
	mount *Mount
	// target is the mount the listener was moved to and has not yet
	// switched to, or nil.
	target *Mount
	// targetKey is the key of the stream that the move was checked with.
	targetKey string
}

// NewListener returns the record of a listener connecting from remote
// with the user agent agent, whose stream stop ends. Its ID is assigned
// when a mount adds it.
func NewListener(remote, agent string, stop context.CancelCauseFunc) *Listener {
	return &Listener{remote: remote, agent: agent, since: time.Now(), stop: stop, moved: make(chan struct{}, 1)}
}

// Stop returns the function that ends the listener's stream.
func (l *Listener) Stop() context.CancelCauseFunc { return l.stop }

// StayOnMount makes moves leave the listener on the mount it belongs to,
// for a listener that cannot switch streams, such as an HLS session,
// whose playlist names its mount. Call it before a mount adds l.
func (l *Listener) StayOnMount() { l.stays = true }

// ID returns the listener's ID, unique among the listeners of a
// registry for as long as the process runs.
func (l *Listener) ID() uint64 { return l.id }

// Remote returns the listener's address, as host:port.
func (l *Listener) Remote() string { return l.remote }

// AddSent counts n more bytes written to the listener.
func (l *Listener) AddSent(n int64) { l.sent.Add(n) }

// Moved returns a channel that receives a value when the listener has
// been moved to another mount; TakeMove then returns that mount.
func (l *Listener) Moved() <-chan struct{} { return l.moved }

// TakeMove returns the mount the listener was last moved to, which it
// now belongs to and should switch its stream to, with the key of the
// stream it was receiving, which Mount.CanContinue takes, or nil when it
// has not been moved since the last call.
func (l *Listener) TakeMove() (*Mount, string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	m, key := l.target, l.targetKey
	l.target = nil
	return m, key
}

// Leave removes the listener from the mount it belongs to.
func (l *Listener) Leave() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if m := l.mount; m != nil {
		m.listeners.remove(l)
		l.mount = nil
	}
}

// ListenerInfo describes a connected listener at one moment.
type ListenerInfo struct {
	// ID identifies the listener among the registry's listeners.
	ID uint64
	// Remote is the listener's address, as host:port.
	Remote string
	// UserAgent is the User-Agent header the listener sent.
	UserAgent string
	// Since is when the listener connected.
	Since time.Time
	// Sent is how many bytes have been written to the listener.
	Sent int64
}

// listenerSet holds a mount's listeners in shards by ID.
type listenerSet struct {
	count  atomic.Int64
	shards [listenerShards]struct {
		mu sync.Mutex
		m  map[uint64]*Listener
	}
}

// reserve counts one more listener unless that would exceed limit, when
// limit is positive, and reports whether it did.
func (s *listenerSet) reserve(limit int) bool {
	n := s.count.Add(1)
	if limit > 0 && n > int64(limit) {
		s.count.Add(-1)
		return false
	}
	return true
}

// insert adds l, already counted by reserve, to its shard.
func (s *listenerSet) insert(l *Listener) {
	sh := &s.shards[l.id%listenerShards]
	sh.mu.Lock()
	if sh.m == nil {
		sh.m = make(map[uint64]*Listener)
	}
	sh.m[l.id] = l
	sh.mu.Unlock()
}

// remove removes l and uncounts it.
func (s *listenerSet) remove(l *Listener) {
	sh := &s.shards[l.id%listenerShards]
	sh.mu.Lock()
	delete(sh.m, l.id)
	sh.mu.Unlock()
	s.count.Add(-1)
}

// all returns every listener of the set, in the order they connected.
func (s *listenerSet) all() []*Listener {
	var out []*Listener
	for i := range s.shards {
		sh := &s.shards[i]
		sh.mu.Lock()
		for _, l := range sh.m {
			out = append(out, l)
		}
		sh.mu.Unlock()
	}
	slices.SortFunc(out, func(a, b *Listener) int { return cmp.Compare(a.id, b.id) })
	return out
}

// ReserveID assigns l its ID now, before a mount adds it, so that it can
// be named while it is being admitted. It does nothing if l has an ID.
func (m *Mount) ReserveID(l *Listener) {
	if l.id == 0 {
		l.id = m.registry.nextListener.Add(1)
	}
}

// AddListener adds l to the mount's listeners and assigns its ID unless
// ReserveID did. It reports false, adding nothing, if the mount already
// has max_listeners listeners. Listener.Leave removes it.
func (m *Mount) AddListener(l *Listener) bool {
	if !m.listeners.reserve(m.Config().MaxListeners) {
		return false
	}
	m.ReserveID(l)
	l.mu.Lock()
	l.mount = m
	l.mu.Unlock()
	m.listeners.insert(l)
	return true
}

// Kick disconnects the mount's listener with the given ID, by calling its
// stop function with ErrKicked, and reports whether the mount had it.
func (m *Mount) Kick(id uint64) bool {
	s := &m.listeners.shards[id%listenerShards]
	s.mu.Lock()
	l := s.m[id]
	s.mu.Unlock()
	if l == nil {
		return false
	}
	l.stop(ErrKicked)
	return true
}

// Listeners returns how many listeners are connected.
func (m *Mount) Listeners() int64 { return m.listeners.count.Load() }

// ListListeners describes every connected listener, in the order they
// connected.
func (m *Mount) ListListeners() []ListenerInfo {
	all := m.listeners.all()
	out := make([]ListenerInfo, 0, len(all))
	for _, l := range all {
		out = append(out, ListenerInfo{ID: l.id, Remote: l.remote, UserAgent: l.agent, Since: l.since, Sent: l.sent.Load()})
	}
	return out
}
