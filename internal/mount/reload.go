// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package mount

import (
	"fmt"
	"slices"

	"github.com/xogium/skywave/internal/audiofile"
	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/mount/fallback"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/stream"
)

// Update is a new mount configuration, checked and ready for Apply.
type Update struct {
	dynamic  dynamicSettings
	mounts   []config.Mount
	settings map[string]*settings
}

// Prepare checks a validated configuration's mount settings for a
// reload: the mount defaults, the listed mounts and the most mounts that
// may be created on the fly at once. It parses every source password
// hash, reusing the parsed hash of a setting that has not changed, and
// reads every listener users file, URL key file and audio file, each
// once, and every SRT passphrase file, so that Apply cannot fail. It
// changes nothing.
func (r *Registry) Prepare(defaults config.MountSettings, mounts []config.Mount, maxDynamic int) (*Update, error) {
	parse := func(where, text string, old *settings) (*auth.Hash, error) {
		if old != nil && old.cfg.SourcePasswordHash == text {
			return old.hash, nil
		}
		h, err := auth.ParseHash(text)
		if err != nil {
			return nil, fmt.Errorf("%s has an invalid source password hash: %w", where, err)
		}
		return h, nil
	}
	userFiles := make(map[string]auth.Users)
	keyFiles := make(map[string][]byte)
	audioFiles := make(map[string]*audiofile.File)
	methods := func(where string, s config.MountSettings) (auth.Methods, error) {
		var m auth.Methods
		if path := s.ListenerUsersFile; path != "" {
			u, ok := userFiles[path]
			if !ok {
				var err error
				if u, err = auth.LoadUsers(path); err != nil {
					return m, fmt.Errorf("%s has a listener_users_file that cannot be used: %w", where, err)
				}
				userFiles[path] = u
			}
			m.Users = u
		}
		if path := s.ListenerURLKeyFile; path != "" {
			k, ok := keyFiles[path]
			if !ok {
				var err error
				if k, err = auth.LoadURLKey(path); err != nil {
					return m, fmt.Errorf("%s has a listener_url_key_file that cannot be used: %w", where, err)
				}
				keyFiles[path] = k
			}
			m.URLKey = k
		}
		m.Webhook = s.ListenerWebhookURL
		return m, nil
	}
	// audio reads the file that key of the mount at mount names, or takes
	// one of had, the files the mount has now, when it has not changed,
	// so that memory holds one copy. An empty path gives nil. A file that
	// is a postroll_file too has a second copy: a listener may hear the
	// first before the stream, and two links of one Ogg chain must not
	// have the same serial number.
	audio := func(mount, key, path string, had []*audiofile.File) (*audiofile.File, error) {
		if path == "" {
			return nil, nil
		}
		name := path
		if key == "postroll_file" {
			name += "\x00" + key
		}
		if f, ok := audioFiles[name]; ok {
			return f, nil
		}
		f, err := loadAudioFile(path)
		if err != nil {
			return nil, fmt.Errorf("mount %s has a %s that cannot be used: %w", mount, key, err)
		}
		if i := slices.IndexFunc(had, f.Same); i >= 0 {
			f = had[i]
		}
		audioFiles[name] = f
		return f, nil
	}
	defaultHash, err := parse("mount_defaults", defaults.SourcePasswordHash, r.dynamicSettings.Load().defaults)
	if err != nil {
		return nil, err
	}
	defaultMethods, err := methods("mount_defaults", defaults)
	if err != nil {
		return nil, err
	}
	u := &Update{
		dynamic:  dynamicSettings{defaults: newSettings(config.Mount{MountSettings: defaults}, defaultHash, defaultMethods), max: maxDynamic},
		mounts:   slices.Clone(mounts),
		settings: make(map[string]*settings, len(mounts)),
	}
	for _, mc := range mounts {
		var old *settings
		if m := r.Lookup(mc.Path); m != nil {
			old = m.settings.Load()
		}
		h, err := parse("mount "+mc.Path, mc.SourcePasswordHash, old)
		if err != nil {
			return nil, err
		}
		ms, err := methods("mount "+mc.Path, mc.MountSettings)
		if err != nil {
			return nil, err
		}
		st := newSettings(mc, h, ms)
		if path := mc.SRTPassphraseFile; path != "" {
			if st.srtPassphrase, err = auth.LoadPassphrase(path); err != nil {
				return nil, fmt.Errorf("mount %s has an srt_passphrase_file that cannot be used: %w", mc.Path, err)
			}
		}
		had := old.audioFiles()
		if st.file, err = audio(mc.Path, "fallback_file", mc.FallbackFile, had); err != nil {
			return nil, err
		}
		preroll, err := audio(mc.Path, "preroll_file", mc.PrerollFile, had)
		if err != nil {
			return nil, err
		}
		st.preroll = newRoll(preroll, mc.PrerollTitle)
		for _, path := range mc.MidrollFiles {
			f, err := audio(mc.Path, "midroll_files entry", path, had)
			if err != nil {
				return nil, err
			}
			st.midrolls = append(st.midrolls, newRoll(f, mc.MidrollTitle))
		}
		postroll, err := audio(mc.Path, "postroll_file", mc.PostrollFile, old.postrollFiles())
		if err != nil {
			return nil, err
		}
		st.postroll = newRoll(postroll, mc.PostrollTitle)
		u.settings[mc.Path] = st
	}
	return u, nil
}

// loadAudioFile reads the audio file at path and checks that a mount can
// switch its listeners to it.
func loadAudioFile(path string) (*audiofile.File, error) {
	f, err := audiofile.Load(path)
	if err != nil {
		return nil, err
	}
	if reason := fallback.Unsupported(f.Key); reason != "" {
		return nil, fmt.Errorf("the audio file %s cannot be used: %s", path, reason)
	}
	return f, nil
}

// Reloaded says what Apply did to the mounts. Each list holds mount
// paths in the order of the configuration.
type Reloaded struct {
	// Added lists the mounts that a [[mount]] table now lists and that
	// did not exist.
	Added []string
	// Listed lists mounts created on the fly that a [[mount]] table now
	// lists, which keep their source and listeners.
	Listed []string
	// Removed lists the listed mounts that no table lists any more and
	// that had no source, so they were removed.
	Removed []string
	// Kept lists the listed mounts that no table lists any more but whose
	// source was streaming: they stay, with their own settings and as
	// mounts created on the fly, until the source leaves, and take no
	// new source.
	Kept []string
	// PendingBuffer lists the mounts whose buffer_size changed while
	// their stream runs: the new size applies when their next stream
	// starts.
	PendingBuffer []string
	// Fallback lists the mounts without a source whose fallback changed,
	// whose listeners switched to the new fallback at once.
	Fallback []string
}

// Apply replaces the mounts' configuration with u. Mounts keep their
// sources and listeners, and every setting applies from then on, with
// two exceptions: buffer_size applies to the mount's next stream, and a
// changed fallback applies at once only on a mount without a source,
// whose listeners switch to it. A mount with a source keeps playing it
// and uses the new fallback once the source leaves.
//
// A listed mount that is no longer listed is removed, ending its stream
// if it plays a fallback, unless a source streams to it: it then stays
// as a mount created on the fly until the source leaves, keeping its own
// settings so that removing its table never loosens its source password
// or listener access, and taking no new source. Other mounts created on
// the fly take the new mount defaults; one whose path is now listed
// becomes a listed mount.
func (r *Registry) Apply(u *Update) Reloaded {
	var done Reloaded
	// What the reload finds is logged once the locks are released, so
	// that a log that cannot be written holds up no request.
	var checks []func()
	defer func() {
		for _, check := range checks {
			check()
		}
	}()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.dynamicSettings.Store(&u.dynamic)
	old := *r.fixed.Load()
	fixed := make(map[string]*Mount, len(u.mounts))
	for _, mc := range u.mounts {
		set := u.settings[mc.Path]
		m := old[mc.Path]
		switch {
		case m != nil:
		case r.dynamic[mc.Path] != nil:
			m = r.dynamic[mc.Path]
			delete(r.dynamic, mc.Path)
			m.onTheFly.Store(false)
			m.mu.Lock()
			m.kept.Store(false)
			m.mu.Unlock()
			done.Listed = append(done.Listed, mc.Path)
		default:
			m = newMount(set, r, false)
			fixed[mc.Path] = m
			done.Added = append(done.Added, mc.Path)
			if set.hasFallback() {
				m.mu.Lock()
				m.startStandby("")
				m.mu.Unlock()
			}
			continue
		}
		fixed[mc.Path] = m
		checks = m.reconfigure(set, &done, checks)
	}
	for path, m := range old {
		if fixed[path] != nil {
			continue
		}
		m.mu.Lock()
		if m.source != nil {
			m.onTheFly.Store(true)
			m.kept.Store(true)
			r.dynamic[path] = m
			done.Kept = append(done.Kept, path)
		} else {
			m.removed.Store(true)
			if m.standby != nil {
				// Stopping the Standby ends the stream it holds or plays.
				m.fallbackReloaded(m.standby, "A reload removed the mount, so its listeners no longer receive its fallback's stream.")
				m.standby.Stop()
				m.standby = nil
			}
			m.hls.Close()
			done.Removed = append(done.Removed, path)
		}
		m.mu.Unlock()
	}
	for path, m := range r.dynamic {
		if m.kept.Load() {
			continue
		}
		checks = m.reconfigure(u.dynamic.defaults.at(path), &done, checks)
	}
	r.fixed.Store(&fixed)
	r.notifyChanged()
	slices.Sort(done.Kept)
	slices.Sort(done.Removed)
	return done
}

// reconfigure gives the mount the settings set, recording in done what
// does not apply as usual. It returns checks with what is to be called
// once every lock is released, to log which of the new files do not fit
// the stream playing. The registry's lock is held.
func (m *Mount) reconfigure(set *settings, done *Reloaded, checks []func()) []func() {
	prev := m.settings.Swap(set)
	cfg := set.cfg
	m.out.History().SetSize(cfg.MetadataHistory)
	m.out.SetSongLog(cfg.SongLog.Std())
	m.hls.SetSettings(hlsSettings(cfg))
	if m.out.SetLimits(cfg.BufferSize, ringSlots(cfg.BufferSize)) {
		done.PendingBuffer = append(done.PendingBuffer, m.path)
	}
	if !prev.preroll.same(set.preroll) || !prev.postroll.same(set.postroll) || !slices.EqualFunc(prev.midrolls, set.midrolls, (*Roll).same) {
		m.mu.Lock()
		if m.source != nil && m.source.feed.Outcome() != stream.Unpublished {
			key := m.source.feed.Key()
			checks = append(checks, func() { m.checkRolls(key, m.registry.log.With("mount", m.path)) })
		}
		m.mu.Unlock()
	}
	if prev.cfg.Fallback == cfg.Fallback && prev.file.Same(set.file) && prev.cfg.FallbackFileTitle == cfg.FallbackFileTitle {
		return checks
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.source != nil && m.standby == nil {
		if feed := m.source.feed; feed.Outcome() != stream.Unpublished {
			key := feed.Key()
			checks = append(checks, func() { m.checkFallbackFile(key, m.registry.log.With("mount", m.path)) })
		}
		return checks
	}
	done.Fallback = append(done.Fallback, m.path)
	old := m.standby
	announced := old != nil && m.fallbackReloaded(old, "A reload changed the mount's fallback, so its listeners no longer receive the one they had.")
	contentType, _ := m.out.ContentType()
	if contentType == "" && !set.hasFallback() {
		// Nothing plays and nothing is to be played.
		if old != nil {
			old.Stop()
			m.standby = nil
		}
		return checks
	}
	// A Standby still within its grace time, waiting for a source to come
	// back, starts a full grace time again; otherwise the listeners
	// switch to the new fallback, or their stream ends, at once.
	grace := cfg.ReconnectGrace.Std()
	if old == nil || announced {
		grace = 0
	}
	m.startStandbyFor(contentType, grace)
	if old != nil {
		old.Stop()
	}
	return checks
}

// fallbackReloaded takes sb, the mount's Standby, off what its listeners
// receive, as a source does, because a reload replaces or ends it. If
// fallback_started was emitted for that, it emits fallback_ended with
// the sentence msg, and returns true. m.mu is held.
func (m *Mount) fallbackReloaded(sb *fallback.Standby, msg string) bool {
	played, announced := sb.Take()
	if announced && m.registry.events != nil {
		m.registry.events.Emit(observe.Event{
			Name: observe.EventFallbackEnded, Mount: m.path, Message: msg,
			Fields: []observe.Field{played.Field(), {Name: "reason", Value: "reload"}},
		})
	}
	return announced
}
