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
// much it has received, as the administration interfaces list it.
type Listener struct {
	id     uint64
	remote string
	agent  string
	since  time.Time
	// sent counts the bytes written to the listener.
	sent atomic.Int64
	// stop ends the listener's stream.
	stop context.CancelCauseFunc
}

// NewListener returns the record of a listener connecting from remote
// with the user agent agent, whose stream stop ends. Its ID is assigned
// when a mount adds it.
func NewListener(remote, agent string, stop context.CancelCauseFunc) *Listener {
	return &Listener{remote: remote, agent: agent, since: time.Now(), stop: stop}
}

// ID returns the listener's ID, unique among the listeners of a
// registry for as long as the process runs.
func (l *Listener) ID() uint64 { return l.id }

// AddSent counts n more bytes written to the listener.
func (l *Listener) AddSent(n int64) { l.sent.Add(n) }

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

// AddListener adds l to the mount's listeners and assigns its ID. It
// reports false, adding nothing, if the mount already has max_listeners
// listeners.
func (m *Mount) AddListener(l *Listener) bool {
	n := m.listeners.count.Add(1)
	if limit := m.cfg.MaxListeners; limit > 0 && n > int64(limit) {
		m.listeners.count.Add(-1)
		return false
	}
	l.id = m.registry.nextListener.Add(1)
	s := &m.listeners.shards[l.id%listenerShards]
	s.mu.Lock()
	if s.m == nil {
		s.m = make(map[uint64]*Listener)
	}
	s.m[l.id] = l
	s.mu.Unlock()
	return true
}

// RemoveListener removes l, added by AddListener, from the mount's
// listeners.
func (m *Mount) RemoveListener(l *Listener) {
	s := &m.listeners.shards[l.id%listenerShards]
	s.mu.Lock()
	delete(s.m, l.id)
	s.mu.Unlock()
	m.listeners.count.Add(-1)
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
	var out []ListenerInfo
	for i := range m.listeners.shards {
		s := &m.listeners.shards[i]
		s.mu.Lock()
		for _, l := range s.m {
			out = append(out, ListenerInfo{ID: l.id, Remote: l.remote, UserAgent: l.agent, Since: l.since, Sent: l.sent.Load()})
		}
		s.mu.Unlock()
	}
	slices.SortFunc(out, func(a, b ListenerInfo) int { return cmp.Compare(a.ID, b.ID) })
	return out
}
