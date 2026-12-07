// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package mount holds the mounts: the registry of mount paths, each
// mount's settings and listener count, and the source attached to it.
package mount

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/stream"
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

// ErrTooManyMounts is returned by Attach when a mount would be created
// on the fly while server.max_mounts such mounts already exist.
var ErrTooManyMounts = errors.New("the server already has as many mounts created on the fly as server.max_mounts allows")

// Registry holds every mount by path: those listed in [[mount]] tables,
// which never change, and those created on the fly when a source
// connects to any other valid path, which exist while they have a source.
type Registry struct {
	// fixed holds the listed mounts. It is built once and not modified
	// afterwards, so reading it takes no lock.
	fixed map[string]*Mount

	defaults    config.MountSettings
	defaultHash *auth.Hash
	maxDynamic  int

	// mu guards dynamic. It is taken before a Mount's mu, never after,
	// and never held during network I/O.
	mu      sync.Mutex
	dynamic map[string]*Mount
}

// NewRegistry builds a registry from a validated configuration: the
// mount defaults, the listed mounts, and the most mounts that may be
// created on the fly at once.
func NewRegistry(defaults config.MountSettings, mounts []config.Mount, maxDynamic int) (*Registry, error) {
	defaultHash, err := auth.ParseHash(defaults.SourcePasswordHash)
	if err != nil {
		return nil, fmt.Errorf("mount_defaults has an invalid source password hash: %w", err)
	}
	r := &Registry{
		fixed:       make(map[string]*Mount, len(mounts)),
		defaults:    defaults,
		defaultHash: defaultHash,
		maxDynamic:  maxDynamic,
		dynamic:     make(map[string]*Mount),
	}
	for _, mc := range mounts {
		hash, err := auth.ParseHash(mc.SourcePasswordHash)
		if err != nil {
			return nil, fmt.Errorf("mount %s has an invalid source password hash: %w", mc.Path, err)
		}
		r.fixed[mc.Path] = newMount(mc, hash, nil)
	}
	return r, nil
}

// Lookup returns the mount at path, listed or created on the fly, or
// nil if there is none.
func (r *Registry) Lookup(path string) *Mount {
	if m := r.fixed[path]; m != nil {
		return m
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.dynamic[path]
}

// ForSource returns the mount a source connecting to path would use: the
// existing mount, or a new one with the default settings that becomes
// part of the registry only when a source attaches to it. It returns
// nil if path is not usable as a mount path or mounts cannot be created
// on the fly.
func (r *Registry) ForSource(path string) *Mount {
	if m := r.Lookup(path); m != nil {
		return m
	}
	if r.maxDynamic == 0 || config.CheckMountPath(path) != "" {
		return nil
	}
	return newMount(config.Mount{Path: path, MountSettings: r.defaults}, r.defaultHash, r)
}

// Dynamic returns how many mounts created on the fly exist.
func (r *Registry) Dynamic() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.dynamic)
}

// Mount is one mount point.
type Mount struct {
	cfg  config.Mount
	hash *auth.Hash
	// registry is set for a mount created on the fly; it is removed
	// from the registry when its source leaves.
	registry *Registry

	// out is the stream listeners play, which outlives the sources that
	// write to it.
	out *stream.Output

	// mu guards source. It is taken after the registry's lock and
	// before the Output's, and is never held during network I/O.
	mu     sync.Mutex
	source *Source

	// listeners counts connected listeners; it takes no lock.
	listeners atomic.Int64
}

// newMount returns a mount with the settings cfg, whose sources must give
// a password matching hash, in registry if it is one created on the fly.
func newMount(cfg config.Mount, hash *auth.Hash, registry *Registry) *Mount {
	slots := max(64, cfg.BufferSize/512)
	return &Mount{cfg: cfg, hash: hash, registry: registry, out: stream.NewOutput(cfg.BufferSize, slots, WakeInterval)}
}

// Output returns the stream the mount's listeners play.
func (m *Mount) Output() *stream.Output { return m.out }

// Feed returns the Feed of the mount's current source, or nil when no
// source is attached.
func (m *Mount) Feed() *stream.Feed {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.source == nil {
		return nil
	}
	return m.source.feed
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

// Source is the handle a connected source writes through. Only one
// goroutine may use it.
type Source struct {
	mount    *Mount
	feed     *stream.Feed
	stop     context.CancelCauseFunc
	replaced bool
	created  bool
}

// Mount returns the mount the source is attached to.
func (s *Source) Mount() *Mount { return s.mount }

// CreatedMount reports whether attaching this source created its mount
// on the fly.
func (s *Source) CreatedMount() bool { return s.created }

// Attach starts a new Feed of the mount's Output for a source sending
// contentType and returns the source's handle. stop is called with ErrReplaced if
// another source takes the mount over; the caller then ends the source's
// connection.
//
// For a mount created on the fly, Attach adds the mount to its registry,
// or returns ErrTooManyMounts if the registry is full. If another source
// created the mount for the same path in the meantime, the source
// attaches to that mount instead; Source.Mount returns the mount used.
//
// When the mount already has a source, Attach returns ErrBusy if the
// mount's on_source_conflict is reject. If it is replace, the new source
// takes the mount and the current source's stop function is called; its
// writes are discarded from then on. Whether listeners keep playing
// through the change is up to the Output: see stream.Output.
func (m *Mount) Attach(contentType string, stop context.CancelCauseFunc) (*Source, error) {
	target, created := m, false
	if r := m.registry; r != nil {
		// The registry stays locked until the source is attached, so
		// that the mount cannot be removed in between.
		r.mu.Lock()
		defer r.mu.Unlock()
		if cur := r.dynamic[m.cfg.Path]; cur != nil {
			target = cur
		} else {
			if len(r.dynamic) >= r.maxDynamic {
				return nil, ErrTooManyMounts
			}
			r.dynamic[m.cfg.Path] = m
			created = true
		}
	}
	return target.attach(contentType, stop, created)
}

// attach makes a new source sending contentType the mount's current
// source.
func (m *Mount) attach(contentType string, stop context.CancelCauseFunc, created bool) (*Source, error) {
	m.mu.Lock()
	old := m.source
	if old != nil && m.cfg.OnSourceConflict != config.ConflictReplace {
		m.mu.Unlock()
		return nil, ErrBusy
	}
	src := &Source{mount: m, feed: m.out.Start(contentType), stop: stop, replaced: old != nil, created: created}
	m.source = src
	m.mu.Unlock()
	if old != nil {
		old.stop(ErrReplaced)
	}
	return src, nil
}

// ReplacedAnother reports whether this source took the mount over from
// another source.
func (s *Source) ReplacedAnother() bool { return s.replaced }

// Write publishes data through the source's Feed, as a chunk a new
// listener may start at. The Output takes ownership of data. After the
// source has been replaced, data is discarded.
func (s *Source) Write(data []byte) { s.feed.Write(data) }

// WriteContinuation publishes data like Write, as a chunk a new listener
// may not start at, because a decoder cannot begin with it.
func (s *Source) WriteContinuation(data []byte) { s.feed.WriteContinuation(data) }

// SetMetadata replaces the metadata of the source's Feed.
func (s *Source) SetMetadata(b *meta.Block) { s.feed.SetMetadata(b) }

// SetSetup sets the setup data that new listeners starting at data
// written from now on receive first.
func (s *Source) SetSetup(setup *stream.Setup) { s.feed.SetSetup(setup) }

// SetKey sets the key that says which running streams the source's stream
// can continue, as stream.Feed.SetKey does.
func (s *Source) SetKey(key string) { s.feed.SetKey(key) }

// Outcome returns what the source's first data did to the stream that
// listeners were playing, as stream.Feed.Outcome does.
func (s *Source) Outcome() stream.Outcome { return s.feed.Outcome() }

// Mismatches returns the fields in which the source's stream could not
// continue the running one, as stream.Feed.Mismatches does.
func (s *Source) Mismatches() []codec.Mismatch { return s.feed.Mismatches() }

// Settled returns a channel that is closed once Outcome is final.
func (s *Source) Settled() <-chan struct{} { return s.feed.Settled() }

// Close detaches the source and closes its Feed, as CloseWithEnd does
// with nothing to end the stream with.
func (s *Source) Close() (removed bool) { return s.CloseWithEnd(nil) }

// CloseWithEnd detaches the source and closes its Feed with end, what
// its stream needs to end cleanly, or nil: see stream.Feed.Close. When no
// other source has taken over, listeners receive what is buffered, then
// the end of the stream. It reports whether the mount, one created on the
// fly, was removed because it no longer has a source.
func (s *Source) CloseWithEnd(end []byte) (removed bool) {
	m := s.mount
	if r := m.registry; r != nil {
		r.mu.Lock()
		defer r.mu.Unlock()
	}
	m.mu.Lock()
	if m.source == s {
		m.source = nil
		if r := m.registry; r != nil && r.dynamic[m.cfg.Path] == m {
			delete(r.dynamic, m.cfg.Path)
			removed = true
		}
	}
	m.mu.Unlock()
	s.feed.Close(end)
	return removed
}
