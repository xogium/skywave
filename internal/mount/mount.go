// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package mount

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/config"
)

// WakeInterval is the longest a waiting listener sleeps after new data
// arrives, so wake-ups are batched rather than sent per source read.
const WakeInterval = 25 * time.Millisecond

// ErrBusy is returned by Attach when the mount already has a source.
var ErrBusy = errors.New("the mount already has a source")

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

	// mu guards session. It is never held during network I/O.
	mu      sync.Mutex
	session *Session
}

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
	mount   *Mount
	session *Session
}

// Attach starts a new session for a source sending contentType. It
// returns ErrBusy if a source is already attached.
func (m *Mount) Attach(contentType string) (*Source, error) {
	slots := max(64, m.cfg.BufferSize/512)
	s := &Session{ring: NewRing(m.cfg.BufferSize, slots, WakeInterval), contentType: contentType}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.session != nil {
		return nil, ErrBusy
	}
	m.session = s
	return &Source{mount: m, session: s}, nil
}

// Current returns the session listeners should join, or nil when no
// source is attached.
func (m *Mount) Current() *Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.session
}

// Write publishes data to the session. The session takes ownership of
// data.
func (s *Source) Write(data []byte) {
	s.session.ring.Append(data)
}

// Close detaches the source and ends its session: listeners receive what
// is buffered, then the end of the stream.
func (s *Source) Close() {
	s.mount.mu.Lock()
	if s.mount.session == s.session {
		s.mount.session = nil
	}
	s.mount.mu.Unlock()
	s.session.ring.Close()
}
