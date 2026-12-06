// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package mount

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/config"
)

// WakeInterval is the longest a waiting listener sleeps after new data
// arrives, so wake-ups are batched rather than sent per source read.
const WakeInterval = 25 * time.Millisecond

// ErrBusy is returned by Attach when the mount already has a source and
// its on_source_conflict is reject.
var ErrBusy = errors.New("the mount already has a source")

// ErrReplaced is the cause a replaced source's stop function is called
// with when another source takes over its mount.
var ErrReplaced = errors.New("another source took over the mount")

// Registry holds every configured mount by path. It is built once and
// not modified afterwards, so lookups take no lock.
type Registry struct {
	mounts map[string]*Mount
}

// NewRegistry builds a registry from validated mount configurations.
func NewRegistry(mounts []config.Mount) (*Registry, error) {
	r := &Registry{mounts: make(map[string]*Mount, len(mounts))}
	for _, mc := range mounts {
		hash, err := auth.ParseHash(mc.SourcePasswordHash)
		if err != nil {
			return nil, fmt.Errorf("mount %s has an invalid source password hash: %w", mc.Path, err)
		}
		r.mounts[mc.Path] = &Mount{cfg: mc, hash: hash}
	}
	return r, nil
}

// Lookup returns the mount at path, or nil.
func (r *Registry) Lookup(path string) *Mount {
	return r.mounts[path]
}

// Mount is one configured mount point.
type Mount struct {
	cfg  config.Mount
	hash *auth.Hash

	// mu guards source. It is never held during network I/O.
	mu     sync.Mutex
	source *Source

	// listeners counts connected listeners; it takes no lock.
	listeners atomic.Int64
}

// AddListener counts a new listener. It reports false, counting
// nothing, if the mount already has max_listeners listeners.
func (m *Mount) AddListener() bool {
	n := m.listeners.Add(1)
	if limit := m.cfg.MaxListeners; limit > 0 && n > int64(limit) {
		m.listeners.Add(-1)
		return false
	}
	return true
}

// RemoveListener uncounts a listener counted by AddListener.
func (m *Mount) RemoveListener() { m.listeners.Add(-1) }

// Listeners returns how many listeners are connected.
func (m *Mount) Listeners() int64 { return m.listeners.Load() }

// Path returns the mount's URL path.
func (m *Mount) Path() string { return m.cfg.Path }

// Config returns the mount's configuration.
func (m *Mount) Config() config.Mount { return m.cfg }

// SourceHash returns the hash a source's password must match.
func (m *Mount) SourceHash() *auth.Hash { return m.hash }

// Session is the stream of one source connection: its ring and the
// properties listeners need.
type Session struct {
	ring        *Ring
	contentType string
}

// Ring returns the session's ring.
func (s *Session) Ring() *Ring { return s.ring }

// ContentType returns the media type the source declared.
func (s *Session) ContentType() string { return s.contentType }

// Source is the handle a connected source writes through. Only one
// goroutine may use it.
type Source struct {
	mount    *Mount
	session  *Session
	stop     context.CancelCauseFunc
	replaced bool
}

// Attach starts a new session for a source sending contentType. stop
// is called with ErrReplaced if another source takes the mount over; the
// caller then ends the source's connection.
//
// When the mount already has a source, Attach returns ErrBusy if the
// mount's on_source_conflict is reject. If it is replace, the current
// source's stop function is called, its session ends so that its
// listeners receive what is buffered and then the end of the stream,
// and the new source takes the mount.
func (m *Mount) Attach(contentType string, stop context.CancelCauseFunc) (*Source, error) {
	slots := max(64, m.cfg.BufferSize/512)
	session := &Session{ring: NewRing(m.cfg.BufferSize, slots, WakeInterval), contentType: contentType}
	m.mu.Lock()
	old := m.source
	if old != nil && m.cfg.OnSourceConflict != config.ConflictReplace {
		m.mu.Unlock()
		return nil, ErrBusy
	}
	src := &Source{mount: m, session: session, stop: stop, replaced: old != nil}
	m.source = src
	m.mu.Unlock()
	if old != nil {
		old.stop(ErrReplaced)
		old.session.ring.Close()
	}
	return src, nil
}

// Current returns the session listeners should join, or nil when no
// source is attached.
func (m *Mount) Current() *Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.source == nil {
		return nil
	}
	return m.source.session
}

// ReplacedAnother reports whether this source took the mount over from
// another source.
func (s *Source) ReplacedAnother() bool { return s.replaced }

// Write publishes data to the session. The session takes ownership of
// data. After the source has been replaced, data is discarded.
func (s *Source) Write(data []byte) {
	s.session.ring.Append(data)
}

// Close detaches the source and ends its session: listeners receive what
// is buffered, then the end of the stream.
func (s *Source) Close() {
	s.mount.mu.Lock()
	if s.mount.source == s {
		s.mount.source = nil
	}
	s.mount.mu.Unlock()
	s.session.ring.Close()
}
