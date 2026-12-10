// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package mount holds the mounts: the registry of mount paths, each
// mount's settings and listener count, and the source attached to it.
package mount

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/hls"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/mount/fallback"
	"github.com/xogium/skywave/internal/observe"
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

// ErrKilled is the cause a source's stop function is called with when an
// administrator disconnects it.
var ErrKilled = errors.New("an administrator disconnected the source")

// ErrRelayed is returned by Attach when the mount has a relay_url: its
// stream comes from the relay alone.
var ErrRelayed = errors.New("the mount relays a stream from another server and takes no sources")

// ErrRemoved is returned by Attach when a reload removed the mount's
// [[mount]] table while a source streamed to it: the mount stays only
// until that source leaves and takes no other.
var ErrRemoved = errors.New("the mount's [[mount]] table was removed by a reload, so the mount takes no new source and ends when its current source leaves")

// ErrTooManyMounts is returned by Attach when a mount would be created
// on the fly while server.max_mounts such mounts already exist.
var ErrTooManyMounts = errors.New("the server already has as many mounts created on the fly as server.max_mounts allows")

// Registry holds every mount by path: those listed in [[mount]] tables,
// which never change, and those created on the fly when a source
// connects to any other valid path, which exist while they have a source
// and for their reconnect grace time after it leaves.
type Registry struct {
	// fixed holds the listed mounts. A map is never modified once
	// stored, so reading it takes no lock; a replacement is stored with
	// mu held.
	fixed atomic.Pointer[map[string]*Mount]
	// dynamicSettings is what mounts created on the fly are made with.
	dynamicSettings atomic.Pointer[dynamicSettings]

	// mu guards dynamic. It is taken before a Mount's mu, never after,
	// and never held during network I/O.
	mu      sync.Mutex
	dynamic map[string]*Mount
	// changed is closed and replaced whenever a mount is added to
	// dynamic or removed from it.
	changed atomic.Pointer[chan struct{}]

	// ctx ends the mounts' background work, which wg tracks, log
	// receives what it reports, and events is told when a mount's
	// listeners start or stop receiving its fallback. Start sets them
	// before any source connects.
	ctx    context.Context
	log    *slog.Logger
	events observe.Emitter
	wg     sync.WaitGroup

	// nextListener is the ID of the last listener added to any mount.
	nextListener atomic.Uint64
}

// NewRegistry builds a registry from a validated configuration: the
// mount defaults, the listed mounts, and the most mounts that may be
// created on the fly at once.
func NewRegistry(defaults config.MountSettings, mounts []config.Mount, maxDynamic int) (*Registry, error) {
	r := &Registry{
		dynamic: make(map[string]*Mount),
		ctx:     context.Background(),
		log:     slog.New(slog.DiscardHandler),
	}
	ch := make(chan struct{})
	r.changed.Store(&ch)
	empty := make(map[string]*Mount)
	r.fixed.Store(&empty)
	r.dynamicSettings.Store(&dynamicSettings{})
	u, err := r.Prepare(defaults, mounts, maxDynamic)
	if err != nil {
		return nil, err
	}
	r.dynamicSettings.Store(&u.dynamic)
	fixed := make(map[string]*Mount, len(mounts))
	for _, mc := range u.mounts {
		fixed[mc.Path] = newMount(u.settings[mc.Path], r, false)
	}
	r.fixed.Store(&fixed)
	return r, nil
}

// dynamicSettings is what mounts created on the fly are made with: the
// settings made from the mount defaults, and the most such mounts that
// may exist at once.
type dynamicSettings struct {
	defaults *settings
	max      int
}

// Start sets the context that ends the mounts' background work, such as
// holding listeners for a source to come back, the logger that work
// logs to, and the Emitter told when a mount's listeners start or stop
// receiving its fallback. It must be called before any source connects. Wait waits for
// the work to end once ctx has ended.
func (r *Registry) Start(ctx context.Context, log *slog.Logger, events observe.Emitter) {
	r.ctx, r.log, r.events = ctx, log, events
	// A listed mount with a fallback plays it until a source connects.
	for _, m := range *r.fixed.Load() {
		if m.Config().Fallback == "" {
			continue
		}
		m.mu.Lock()
		if m.source == nil && m.standby == nil {
			m.startStandby("")
		}
		m.mu.Unlock()
	}
}

// find returns the Output of the mount at path, or nil, and a channel
// that is closed when a mount created on the fly is added or removed.
func (r *Registry) find(path string) (*stream.Output, <-chan struct{}) {
	changed := *r.changed.Load()
	if m := r.Lookup(path); m != nil {
		return m.out, changed
	}
	return nil, changed
}

// notifyChanged wakes those waiting for mounts to be added or removed.
// r.mu is held.
func (r *Registry) notifyChanged() {
	ch := make(chan struct{})
	close(*r.changed.Swap(&ch))
}

// Wait waits until the mounts' background work has ended, which it does
// soon after the context given to Start ends.
func (r *Registry) Wait() { r.wg.Wait() }

// Lookup returns the mount at path, listed or created on the fly, or
// nil if there is none.
func (r *Registry) Lookup(path string) *Mount {
	if m := (*r.fixed.Load())[path]; m != nil {
		return m
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	// A replacement of fixed may have moved the mount there meanwhile.
	if m := (*r.fixed.Load())[path]; m != nil {
		return m
	}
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
	ds := r.dynamicSettings.Load()
	if ds.max == 0 || config.CheckMountPath(path) != "" {
		return nil
	}
	return newMount(ds.defaults.at(path), r, true)
}

// Dynamic returns how many mounts created on the fly exist.
func (r *Registry) Dynamic() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.dynamic)
}

// Mount is one mount point.
type Mount struct {
	// path is the mount's URL path, which never changes.
	path string
	// settings holds the mount's configuration, which a reload may
	// replace; readers load it once per decision.
	settings atomic.Pointer[settings]
	// registry is the registry the mount belongs to, or will once a
	// source attaches for a mount created on the fly.
	registry *Registry
	// onTheFly is set for a mount created on the fly, which is removed
	// from the registry once it has no source and its grace time ends.
	// It changes only with the registry's lock held.
	onTheFly atomic.Bool
	// kept is set for a listed mount whose [[mount]] table a reload
	// removed while a source streamed to it. It keeps its own settings,
	// takes no new source, and is removed as soon as its source leaves.
	// It changes only with both the registry's lock and mu held.
	kept atomic.Bool

	// out is the stream listeners play, which outlives the sources that
	// write to it.
	out *stream.Output
	// hls cuts out's streams into HLS segments.
	hls *hls.Segmenter

	// mu guards source and standby. It is taken after the registry's
	// lock and before the Output's, and is never held during network
	// I/O.
	mu     sync.Mutex
	source *Source
	// standby runs while the mount has no source, after one has left,
	// or from startup for a listed mount with a fallback.
	standby *fallback.Standby
	// liveKey is the key of the stream the mount's last source that
	// published played, or empty if none has; the fallback's stream
	// must have the same key to play.
	liveKey string

	// listeners holds the connected listeners.
	listeners listenerSet
}

// newMount returns a mount of registry with the settings set.
func newMount(set *settings, registry *Registry, onTheFly bool) *Mount {
	cfg := set.cfg
	m := &Mount{path: cfg.Path, registry: registry, out: stream.NewOutput(cfg.BufferSize, ringSlots(cfg.BufferSize), WakeInterval)}
	m.out.History().SetSize(cfg.MetadataHistory)
	// Numbering segments from the Unix time keeps their numbers rising
	// across restarts.
	m.hls = hls.NewSegmenter(hlsSettings(cfg), uint64(max(time.Now().Unix(), 0)))
	m.out.SetTap(m.hls)
	m.settings.Store(set)
	m.onTheFly.Store(onTheFly)
	return m
}

// settings is a mount's configuration, the parsed hash of its source
// password and its listener access rules.
type settings struct {
	cfg    config.Mount
	hash   *auth.Hash
	access *auth.Access
}

// newSettings returns the settings of a mount configured by cfg, whose
// sources must give a password matching hash and whose listeners may
// prove who they are with methods.
func newSettings(cfg config.Mount, hash *auth.Hash, methods auth.Methods) *settings {
	allow, deny := cfg.ListenerPrefixes()
	return &settings{cfg: cfg, hash: hash, access: auth.NewAccess(allow, deny, methods)}
}

// at returns the settings s for a mount at path, sharing s's parsed
// hash and access rules.
func (s *settings) at(path string) *settings {
	cfg := s.cfg
	cfg.Path = path
	return &settings{cfg: cfg, hash: s.hash, access: s.access}
}

// minChunk is the size of the smallest chunk for which a mount's ring is
// limited by its buffer_size rather than by its slots. Sources write one
// frame or Ogg page per chunk; MP3 and AAC frames at 32 kbit/s are about
// 100 bytes, and Ogg pages that carry one 20 ms Opus packet at 32 kbit/s
// about 150.
const minChunk = 64

// ringSlots returns how many chunks the ring of a mount whose
// buffer_size is bufferSize holds at most: enough that chunks of
// minChunk bytes or more fill buffer_size before the slots run out. Each
// slot costs a pointer, an eighth of minChunk.
func ringSlots(bufferSize int) int { return bufferSize / minChunk }

// Output returns the stream the mount's listeners play.
func (m *Mount) Output() *stream.Output { return m.out }

// HLS returns the mount's HLS segments and playlists.
func (m *Mount) HLS() *hls.Snapshot { return m.hls.Snapshot() }

// hlsSettings returns the HLS settings of a mount configured by cfg.
func hlsSettings(cfg config.Mount) hls.Settings {
	return hls.Settings{Enabled: cfg.HLS, Segment: cfg.HLSSegment.Std(), Window: cfg.HLSWindow}
}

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

// Path returns the mount's URL path.
func (m *Mount) Path() string { return m.path }

// Config returns the mount's configuration.
func (m *Mount) Config() config.Mount { return m.settings.Load().cfg }

// SourceHash returns the hash a source's password must match.
func (m *Mount) SourceHash() *auth.Hash { return m.settings.Load().hash }

// Access returns the rules that decide which listeners may play the
// mount.
func (m *Mount) Access() *auth.Access { return m.settings.Load().access }

// Source is the handle a connected source writes through. Only one
// goroutine may use it.
type Source struct {
	mount *Mount
	feed  *stream.Feed
	stop  context.CancelCauseFunc
	// contentType is the content type the source declared.
	contentType string
	replaced    bool
	created     bool
	resumed     bool
	// fromFallback is set when the mount's listeners were receiving its
	// fallback's stream when the source connected, after its
	// reconnect_grace had passed.
	fromFallback bool
	// since is when the source attached. remote and userAgent identify
	// its client once Identify has been called; the mount's mu guards
	// them.
	since     time.Time
	remote    string
	userAgent string
	// timing is the latest measurement SetTiming recorded, or nil.
	timing atomic.Pointer[Timing]
	// dejitter describes the source's de-jitter buffer, or is nil.
	dejitter atomic.Pointer[func() Dejitter]
	// metadata takes the metadata SetMetadata sets for the source's
	// stream when the source's handler holds the stream back, or is nil.
	metadata atomic.Pointer[func(*meta.Block)]
}

// RouteMetadata makes the mount's SetMetadata hand metadata for the
// source's stream to set, which the source's handler calls when it
// holds the stream back, so that metadata applies to the audio the
// source sends after it rather than to audio already held.
func (s *Source) RouteMetadata(set func(*meta.Block)) { s.metadata.Store(&set) }

// SetMetadata sets the metadata of the mount's source's stream to b and
// reports false when the mount has no source. Metadata equal to what the
// stream already has changes nothing, unless the source's handler holds
// the stream back, as RouteMetadata describes.
func (m *Mount) SetMetadata(b *meta.Block) bool {
	m.mu.Lock()
	src := m.source
	m.mu.Unlock()
	if src == nil {
		return false
	}
	if set := src.metadata.Load(); set != nil {
		// The released metadata may differ from what is still held, so
		// b is passed on even when it equals the released metadata.
		(*set)(b)
		return true
	}
	if !src.feed.Metadata().Equal(b) {
		src.feed.SetMetadata(b)
	}
	return true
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
// A mount kept after a reload removed its table returns ErrRemoved.
//
// When the mount already has a source, Attach returns ErrBusy if the
// mount's on_source_conflict is reject. If it is replace, the new source
// takes the mount and the current source's stop function is called; its
// writes are discarded from then on. Whether listeners keep playing
// through the change is up to the Output: see stream.Output.
//
// A mount with a relay_url returns ErrRelayed: only AttachRelay attaches
// to it.
func (m *Mount) Attach(contentType string, stop context.CancelCauseFunc) (*Source, error) {
	target, created := m, false
	if r := m.registry; m.onTheFly.Load() {
		// The registry stays locked until the source is attached, so
		// that the mount cannot be removed in between.
		r.mu.Lock()
		defer r.mu.Unlock()
		if cur := r.dynamic[m.path]; cur != nil {
			target = cur
		} else {
			if len(r.dynamic) >= r.dynamicSettings.Load().max {
				return nil, ErrTooManyMounts
			}
			r.dynamic[m.path] = m
			r.notifyChanged()
			created = true
		}
	}
	return target.attach(contentType, stop, created, false)
}

// AttachRelay attaches the relay of a mount with a relay_url, as Attach
// does for other sources, except that it always takes the mount: a
// source that streamed to it before a reload gave it its relay_url is
// replaced.
func (m *Mount) AttachRelay(contentType string, stop context.CancelCauseFunc) (*Source, error) {
	return m.attach(contentType, stop, false, true)
}

// attach makes a new source sending contentType the mount's current
// source.
func (m *Mount) attach(contentType string, stop context.CancelCauseFunc, created, relay bool) (*Source, error) {
	m.mu.Lock()
	if m.kept.Load() {
		m.mu.Unlock()
		return nil, ErrRemoved
	}
	if !relay && m.Config().RelayURL != "" {
		m.mu.Unlock()
		return nil, ErrRelayed
	}
	old := m.source
	if old != nil && !relay && m.Config().OnSourceConflict != config.ConflictReplace {
		m.mu.Unlock()
		return nil, ErrBusy
	}
	// announced is whether fallback_started was emitted for the
	// fallback the listeners receive; a fallback played only within
	// reconnect_grace was not, and ends without fallback_ended.
	var announced bool
	if m.standby != nil {
		_, announced = m.standby.Take()
	}
	src := &Source{mount: m, feed: m.out.Start(contentType), stop: stop, contentType: contentType, replaced: old != nil, created: created,
		resumed: m.standby != nil, fromFallback: announced, since: time.Now()}
	m.source = src
	if m.standby != nil {
		// The source's Feed has replaced the Standby's.
		m.standby.Stop()
		m.standby = nil
	}
	m.mu.Unlock()
	if old != nil {
		old.stop(ErrReplaced)
	}
	if announced && m.registry.events != nil {
		m.registry.events.Emit(observe.Event{
			Name: observe.EventFallbackEnded, Mount: m.path,
			Message: "A source connected to the mount, so its listeners no longer receive its fallback's stream.",
			Fields:  []observe.Field{{Name: "fallback", Value: m.Config().Fallback}, {Name: "reason", Value: "source"}},
		})
	}
	return src, nil
}

// ReplacedAnother reports whether this source took the mount over from
// another source.
func (s *Source) ReplacedAnother() bool { return s.replaced }

// Resumed reports whether this source connected while the mount had no
// source and kept its listeners: waiting, within its reconnect grace
// time, or playing its fallback.
func (s *Source) Resumed() bool { return s.resumed }

// FromFallback reports whether this source connected while the mount's
// listeners were receiving its fallback's stream once its reconnect_grace
// had passed. A source that comes back within reconnect_grace is only
// Resumed, whether its listeners were waiting or hearing the fallback.
func (s *Source) FromFallback() bool { return s.fromFallback }

// Write publishes data through the source's Feed, as a chunk a new
// listener may start at. The Output takes ownership of data. After the
// source has been replaced, data is discarded.
func (s *Source) Write(data []byte) { s.feed.Write(data) }

// WriteContinuation publishes data like Write, as a chunk a new listener
// may not start at, because a decoder cannot begin with it.
func (s *Source) WriteContinuation(data []byte) { s.feed.WriteContinuation(data) }

// WriteMedia publishes data through the source's Feed like Write when
// join is set and like WriteContinuation when it is not, as a chunk
// holding m audio.
func (s *Source) WriteMedia(data []byte, join bool, m stream.Media) { s.feed.WriteMedia(data, join, m) }

// SetMetadata replaces the metadata of the source's Feed.
func (s *Source) SetMetadata(b *meta.Block) { s.feed.SetMetadata(b) }

// SetSetup sets the setup data that new listeners starting at data
// written from now on receive first.
func (s *Source) SetSetup(setup *stream.Setup) { s.feed.SetSetup(setup) }

// SetInfo sets what the source declares about its stream, as
// stream.Feed.SetInfo does.
func (s *Source) SetInfo(info meta.StreamInfo) { s.feed.SetInfo(info) }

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
func (s *Source) Close() { s.CloseWithEnd(nil) }

// CloseWithEnd detaches the source and closes its Feed with end, what
// its stream needs to end cleanly, or nil: see stream.Feed.Close. When no
// other source has taken over, listeners receive what is buffered, then
// the end of the source's stream, and wait for the mount's reconnect
// grace time for a source to continue it. After that the stream ends,
// and a mount created on the fly is removed. A mount kept after a reload
// removed its table is removed at once instead, and its stream ends.
func (s *Source) CloseWithEnd(end []byte) {
	m := s.mount
	r := m.registry
	r.mu.Lock()
	m.mu.Lock()
	removed := false
	if m.source == s {
		m.source = nil
		if s.feed.Outcome() != stream.Unpublished {
			m.liveKey = s.feed.Key()
		}
		if m.kept.Load() {
			// What connects to the path next follows the current
			// configuration, not the removed table.
			if r.dynamic[m.path] == m {
				delete(r.dynamic, m.path)
				r.notifyChanged()
			}
			removed = true
		} else {
			m.startStandby(s.contentType)
		}
	}
	m.mu.Unlock()
	r.mu.Unlock()
	s.feed.Close(end)
	if removed {
		r.log.Info("The source of a mount whose [[mount]] table a reload removed has left, so the mount's stream ended and the mount was removed.", "mount", m.path)
	}
}

// KillSource disconnects the mount's source, by calling its stop function
// with ErrKilled, and reports whether the mount had one. The source's
// handler then closes it as when it disconnects on its own.
func (m *Mount) KillSource() bool {
	m.mu.Lock()
	src := m.source
	m.mu.Unlock()
	if src == nil {
		return false
	}
	src.stop(ErrKilled)
	return true
}

// startStandby starts what the mount does without a source, holding the
// stream of contentType its listeners play, if any, for the mount's
// reconnect_grace. m.mu is held.
func (m *Mount) startStandby(contentType string) {
	m.startStandbyFor(contentType, m.Config().ReconnectGrace.Std())
}

// startStandbyFor starts what the mount does without a source, holding
// the stream of contentType its listeners play, if any, for grace. m.mu
// is held.
func (m *Mount) startStandbyFor(contentType string, grace time.Duration) {
	r := m.registry
	cfg := m.Config()
	if grace == 0 && cfg.Fallback == "" {
		contentType = "" // Nothing to hold: the stream ends at once.
	}
	m.standby = fallback.Start(r.ctx, &r.wg, fallback.Options{
		Output:    m.out,
		Hold:      contentType,
		Grace:     grace,
		Fallback:  cfg.Fallback,
		Find:      r.find,
		Accept:    m.accepts,
		StartFeed: m.standbyFeed,
		Expired:   m.expired,
		Log:       r.log.With("mount", m.path),
		Events:    r.events,
		Mount:     m.path,
	})
}

// standbyFeed starts a Feed on the mount's Output for sb, if sb is still
// the mount's Standby, and returns nil otherwise. Taking m.mu orders it
// with attach, which replaces the Standby with a source's Feed.
func (m *Mount) standbyFeed(sb *fallback.Standby, contentType string) *stream.Feed {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.standby != sb {
		return nil
	}
	return m.out.Start(contentType)
}

// accepts returns the fields in which a fallback's stream with key
// cannot continue the stream the mount's last source played, or nil
// when it may play on the mount; any may if no source has played on it
// yet.
func (m *Mount) accepts(key string) []codec.Mismatch {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.liveKey == "" {
		return nil
	}
	return codec.Mismatches(m.liveKey, key)
}

// expired runs when sb, the mount's Standby, held the mount's listeners
// for the whole reconnect grace time without a source connecting.
func (m *Mount) expired(sb *fallback.Standby) {
	r := m.registry
	r.mu.Lock()
	m.mu.Lock()
	current := m.standby == sb && m.source == nil
	removed := false
	if current {
		m.standby = nil
		if m.onTheFly.Load() && r.dynamic[m.path] == m {
			delete(r.dynamic, m.path)
			r.notifyChanged()
			removed = true
		}
	}
	m.mu.Unlock()
	r.mu.Unlock()
	grace := m.Config().ReconnectGrace
	switch {
	case removed:
		r.log.Info("No source connected to the mount within its reconnect_grace, so its stream ended and the mount, created on the fly, was removed.",
			"mount", m.path, "reconnect_grace", grace.Std())
	case current && grace > 0:
		r.log.Info("No source connected to the mount within its reconnect_grace, so its stream ended.",
			"mount", m.path, "reconnect_grace", grace.Std())
	}
}
