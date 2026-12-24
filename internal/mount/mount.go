// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package mount holds the mounts: the registry of mount paths, each
// mount's settings and listener count, and the source attached to it.
package mount

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xogium/skywave/internal/audiofile"
	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/hls"
	"github.com/xogium/skywave/internal/mount/fallback"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/stream"
)

// WakeInterval is the longest a waiting listener sleeps after new data
// arrives, so that several frames go out in one write. Nearly all the CPU
// time of a server with many listeners goes to waking them and writing to
// them, whatever the size of the write, and an MP3 or AAC frame lasts only
// 20 to 30 milliseconds. Audio reaches a listener later by as much, which
// the burst on connecting makes up for in its player's buffer.
const WakeInterval = 100 * time.Millisecond

// Registry holds every mount by path: those listed in [[mount]] tables,
// which never change, and those created on the fly when a source
// connects to any other valid path, which exist while they have a source
// and for their reconnect grace time after it leaves.
type Registry struct {
	// hlsCache holds the HLS segments mounts keep on disk.
	hlsCache *hls.Cache
	// fixed holds the listed mounts. A map is never modified once
	// stored, so reading it takes no lock; a replacement is stored with
	// mu held, and Lookup reads it with mu held to see it together with
	// dynamic.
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
		hlsCache: hls.NewCache(),
		dynamic:  make(map[string]*Mount),
		ctx:      context.Background(),
		log:      slog.New(slog.DiscardHandler),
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
		if !m.settings.Load().hasFallback() {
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

// HLSCache returns the cache that holds the HLS segments mounts keep on
// disk. It keeps nothing until it is opened.
func (r *Registry) HLSCache() *hls.Cache { return r.hlsCache }

// Lookup returns the mount at path, listed or created on the fly, or
// nil if there is none.
func (r *Registry) Lookup(path string) *Mount {
	// Apply moves mounts between fixed and dynamic with mu held, so
	// reading both under mu sees each mount in exactly one of them.
	r.mu.Lock()
	defer r.mu.Unlock()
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
	// removed is set for a listed mount whose [[mount]] table a reload
	// removed while it had no source, so that a source handler that
	// looked it up before the reload, and was checking the password
	// meanwhile, cannot attach to a mount no listener can reach. It is
	// set with mu held and never cleared: a table added back later
	// makes a new mount.
	removed atomic.Bool
	// gone is set for a mount created on the fly once it leaves the
	// registry, when its grace time ends or, kept, when its source
	// leaves: its HLS segmenter is closed, so it must never be put back.
	// It is set with the registry's lock held and never cleared.
	gone atomic.Bool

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
	// or from startup for a listed mount with a fallback, and goes on
	// while a source that connected has not sent audio yet.
	standby *fallback.Standby
	// liveKey is the key of the stream the mount's last source that
	// published played, or empty if none has; the fallback's stream
	// must have the same key to play.
	liveKey string

	// nextMidroll is the place in the settings' midrolls of the next one
	// to play. mu guards it.
	nextMidroll int

	// largerBlocksLogged is when reportLargerBlocks last logged, in Unix
	// nanoseconds, or 0.
	largerBlocksLogged atomic.Int64

	// listeners holds the connected listeners.
	listeners listenerSet
}

// newMount returns a mount of registry with the settings set.
func newMount(set *settings, registry *Registry, onTheFly bool) *Mount {
	cfg := set.cfg
	m := &Mount{path: cfg.Path, registry: registry, out: stream.NewOutput(cfg.BufferSize, ringSlots(cfg.BufferSize), WakeInterval)}
	m.out.History().SetSize(cfg.MetadataHistory)
	m.out.SetSongLog(cfg.SongLog.Std())
	// Numbering segments from the Unix time keeps their numbers rising
	// across restarts.
	m.hls = hls.NewSegmenter(hlsSettings(cfg), uint64(max(time.Now().Unix(), 0)))
	m.hls.SetCache(registry.hlsCache, cfg.Path)
	m.out.SetTap(m.hls)
	m.out.OnLargerBlocks(m.reportLargerBlocks)
	m.settings.Store(set)
	m.onTheFly.Store(onTheFly)
	return m
}

// largerBlocksInterval is the least time between two warnings that a
// mount's stream goes on with larger FLAC blocks.
const largerBlocksInterval = time.Minute

// reportLargerBlocks logs that the mount's stream, FLAC in Ogg, goes on
// with blocks of up to after samples, where they were of up to before. The
// stream is right, but ffmpeg's decoder keeps the first limit it was
// given, so a listener who hears nothing would seem to be Skywave's
// fault.
func (m *Mount) reportLargerBlocks(before, after int) {
	log := m.registry.log
	now := time.Now().UnixNano()
	last := m.largerBlocksLogged.Load()
	if log == nil || last != 0 && now-last < int64(largerBlocksInterval) || !m.largerBlocksLogged.CompareAndSwap(last, now) {
		return
	}
	log.Warn("The mount's Ogg FLAC stream goes on with larger blocks than before, which the format allows. Skywave sends it whole, but players built on ffmpeg, such as mpv, cannot decode it and stay silent until they connect again.",
		observe.ID("SW-FLAC-LARGER-BLOCKS"), "mount", m.path, "block_size", after, "previous_block_size", before)
}

// settings is a mount's configuration, the parsed hash of its source
// password and its listener access rules.
type settings struct {
	cfg    config.Mount
	hash   *auth.Hash
	access *auth.Access
	// srtPassphrase is the passphrase SRT sources encrypt with, read
	// from cfg's srt_passphrase_file, or empty when the mount takes no
	// SRT source. Only listed mounts have one.
	srtPassphrase string
	// file is cfg's fallback_file, read into memory, or nil for none.
	// Only listed mounts have one.
	file *audiofile.File
	// preroll is what cfg's preroll_file and preroll_title give, or nil
	// for none. Only listed mounts have one.
	preroll *Roll
	// midrolls are the same of midroll_files and midroll_title, in order.
	midrolls []*Roll
	// postroll is the same of postroll_file and postroll_title.
	postroll *Roll
}

// hasFallback reports whether the mount has something to play while it
// has no source.
func (s *settings) hasFallback() bool { return s.cfg.Fallback != "" || s.file != nil }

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
	return hls.Settings{Enabled: cfg.HLS, Segment: cfg.HLSSegment.Std(), Window: cfg.HLSWindow, Part: cfg.HLSPart.Std(),
		Rewind: cfg.HLSRewind.Std(), OnDisk: cfg.HLSRewindStorage == config.StorageDisk}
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

// SRTPassphrase returns the passphrase an SRT source must encrypt its
// stream with, or an empty string when the mount takes no SRT source.
func (m *Mount) SRTPassphrase() string { return m.settings.Load().srtPassphrase }

// Access returns the rules that decide which listeners may play the
// mount.
func (m *Mount) Access() *auth.Access { return m.settings.Load().access }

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
	set := m.settings.Load()
	cfg := set.cfg
	if grace == 0 && !set.hasFallback() {
		contentType = "" // Nothing to hold: the stream ends at once.
	}
	m.standby = fallback.Start(r.ctx, &r.wg, fallback.Options{
		Output:    m.out,
		Hold:      contentType,
		Grace:     grace,
		Fallback:  cfg.Fallback,
		File:      set.file,
		Title:     cfg.FallbackFileTitle,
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

// CheckFiles logs a warning for each audio file of the mount's that does
// not fit the stream with key that its source plays.
func (m *Mount) CheckFiles(key string, log *slog.Logger) {
	m.checkFallbackFile(key, log)
	m.checkRolls(key, log)
}

// checkFallbackFile logs a warning when the mount's fallback file cannot
// continue the stream with key that its source plays, so that whoever
// runs the server learns of it while the source is connected rather
// than when the file is needed.
func (m *Mount) checkFallbackFile(key string, log *slog.Logger) {
	f := m.settings.Load().file
	if f == nil {
		return
	}
	if d := codec.Mismatches(key, f.Key); len(d) > 0 {
		log.Warn("The mount's fallback_file cannot continue the stream its source plays, so the mount will have nothing of its own to play once the source leaves.",
			observe.ID("SW-FALLBACK-FILE-MISMATCH"), "fallback_file", f.Name, "differences", codec.Describe(d))
	}
}

// expired runs when sb, the mount's Standby, held the mount's listeners
// for the whole reconnect grace time without a source connecting.
func (m *Mount) expired(sb *fallback.Standby) {
	r := m.registry
	r.mu.Lock()
	m.mu.Lock()
	current := m.standby == sb && m.source == nil
	removed := false
	if m.standby == sb {
		m.standby = nil
	}
	if current {
		if m.onTheFly.Load() && r.dynamic[m.path] == m {
			delete(r.dynamic, m.path)
			m.gone.Store(true)
			r.notifyChanged()
			removed = true
		}
	}
	m.mu.Unlock()
	r.mu.Unlock()
	grace := m.Config().ReconnectGrace
	switch {
	case removed:
		m.hls.Close()
		r.log.Info("No source connected to the mount within its reconnect_grace, so its stream ended and the mount, created on the fly, was removed.",
			"mount", m.path, "reconnect_grace", grace.Std())
	case current && grace > 0:
		r.log.Info("No source connected to the mount within its reconnect_grace, so its stream ended.",
			"mount", m.path, "reconnect_grace", grace.Std())
	}
}
