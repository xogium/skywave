// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package mount

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/formats"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/mount/fallback"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/stream"
)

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
// [[mount]] table: while a source streamed to it, so that the mount
// stays only until that source leaves and takes no other, or while it
// had none, after the caller had looked the mount up. It is returned
// too when a reload changed the source user or password of the path
// after the caller checked the source's against the mount.
var ErrRemoved = errors.New("the mount's [[mount]] table was removed by a reload, so the mount takes no new source")

// ErrTooManyMounts is returned by Attach when a mount would be created
// on the fly while server.max_mounts such mounts already exist.
var ErrTooManyMounts = errors.New("the server already has as many mounts created on the fly as server.max_mounts allows")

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
	// login is how the source logged in once LoggedIn has been called,
	// or nil; the mount's mu guards it.
	login *auth.SourceLogin
	// timing is the latest measurement SetTiming recorded, or nil.
	timing atomic.Pointer[Timing]
	// dejitter describes the source's de-jitter buffer, or is nil.
	dejitter atomic.Pointer[func() Dejitter]
	// link describes the network link of an SRT source, or is nil.
	link atomic.Pointer[func() Link]
	// metadata takes the metadata SetMetadata sets for the source's
	// stream when the source's handler holds the stream back, or is nil.
	metadata atomic.Pointer[func(*meta.Block)]
	// midroll puts audio files in the place of the source's stream.
	midroll midroll
}

// RouteMetadata makes the mount's SetMetadata hand metadata for the
// source's stream to set, which the source's handler calls when it
// holds the stream back, so that metadata applies to the audio the
// source sends after it rather than to audio already held.
func (s *Source) RouteMetadata(set func(*meta.Block)) { s.metadata.Store(&set) }

// LoggedIn records the credentials the source logged in with, which
// SourceLogin returns while the source is connected.
func (s *Source) LoggedIn(l auth.SourceLogin) {
	s.mount.mu.Lock()
	s.login = &l
	s.mount.mu.Unlock()
}

// SourceLogin returns how the mount's source logged in, which a reload
// that changes the mount's source user or password leaves as it was, or
// nil when the mount has no source or one that gave no password, such as
// a relay or an SRT source.
func (m *Mount) SourceLogin() *auth.SourceLogin {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.source == nil {
		return nil
	}
	return m.source.login
}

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
	if !src.midroll.metadata().Equal(b) {
		src.SetMetadata(b)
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
// So it does to a new mount for the path when the mount left the
// registry after the caller looked it up, as when its reconnect_grace
// ended meanwhile, and to the listed mount when a reload gave the path a
// [[mount]] table meanwhile, provided that mount asks for the same
// source user and password; otherwise it returns ErrRemoved. A mount
// that left is never put back, and no mount is added at a listed path.
//
// A mount whose table a reload removed returns ErrRemoved, whether it
// was kept for its source or removed outright after the caller looked
// it up.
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
		// The caller checked the source's credentials against m's
		// settings: another mount takes the source only if it asks for
		// the same.
		if cur := r.dynamic[m.path]; cur != nil {
			target = cur
		} else if listed := (*r.fixed.Load())[m.path]; listed != nil {
			// A reload listed the path after the caller looked it up.
			if !sameSourceCredentials(listed.Config(), m.Config()) {
				return nil, ErrRemoved
			}
			return listed.attach(contentType, stop, false, false)
		} else {
			ds := r.dynamicSettings.Load()
			if m.gone.Load() {
				set := ds.defaults.at(m.path)
				if ds.max == 0 || !sameSourceCredentials(set.cfg, m.Config()) {
					return nil, ErrRemoved
				}
				target = newMount(set, r, true)
			}
			if len(r.dynamic) >= ds.max {
				return nil, ErrTooManyMounts
			}
			r.dynamic[m.path] = target
			r.notifyChanged()
			created = true
		}
	}
	return target.attach(contentType, stop, created, false)
}

// sameSourceCredentials reports whether a and b ask a source for the
// same user name and password.
func sameSourceCredentials(a, b config.Mount) bool {
	return a.SourceUser == b.SourceUser && a.SourcePasswordHash == b.SourcePasswordHash
}

// AttachRelay attaches the relay of a mount with a relay_url, as Attach
// does for other sources, except that it always takes the mount: a
// source that streamed to it before a reload gave it its relay_url is
// replaced.
func (m *Mount) AttachRelay(contentType string, stop context.CancelCauseFunc) (*Source, error) {
	return m.attach(contentType, stop, false, true)
}

// attach makes a new source sending contentType the mount's current
// source. While the mount's listeners receive its fallback, they go on
// receiving it until the source has sent audio they can start at, which
// takeOver then switches them to.
func (m *Mount) attach(contentType string, stop context.CancelCauseFunc, created, relay bool) (*Source, error) {
	m.mu.Lock()
	if m.kept.Load() || m.removed.Load() {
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
	src := &Source{mount: m, stop: stop, contentType: contentType, replaced: old != nil, created: created, since: time.Now()}
	src.feed = m.out.StartNext(contentType, func() { m.takeOver(src) })
	format, _ := formats.ByContentType(contentType)
	src.midroll.src, src.midroll.format = src, format.Name
	m.source = src
	playing := false
	if m.standby != nil {
		_, playing = m.standby.Playing()
		src.resumed, src.fromFallback = true, m.standby.Announced()
	}
	if !playing {
		m.endStandby(src)
	}
	m.mu.Unlock()
	if old != nil {
		old.stop(ErrReplaced)
	}
	return src, nil
}

// takeOver switches the mount's listeners from its fallback to src, which
// has sent the first audio they can start at, unless src has left or been
// replaced.
func (m *Mount) takeOver(src *Source) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.source == src {
		m.endStandby(src)
	}
}

// endStandby puts src's Feed in the place of the mount's Standby's, if
// there is one, and stops the Standby. m.mu is held.
func (m *Mount) endStandby(src *Source) {
	// announced is whether fallback_started was emitted for the
	// fallback the listeners receive; a fallback played only within
	// reconnect_grace was not, and ends without fallback_ended.
	var announced bool
	var played fallback.Played
	if m.standby != nil {
		played, announced = m.standby.Take()
	}
	m.out.Activate(src.feed)
	if m.standby != nil {
		m.standby.Stop()
		m.standby = nil
	}
	if announced && m.registry.events != nil {
		m.registry.events.Emit(observe.Event{
			Name: observe.EventFallbackEnded, Mount: m.path,
			Message: "The mount's source sends audio, so its listeners no longer receive its fallback's stream.",
			Fields:  []observe.Field{played.Field(), {Name: "reason", Value: "source"}},
		})
	}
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
func (s *Source) Write(data []byte) { s.WriteMedia(data, true, stream.Media{}) }

// WriteContinuation publishes data like Write, as a chunk a new listener
// may not start at, because a decoder cannot begin with it.
func (s *Source) WriteContinuation(data []byte) { s.WriteMedia(data, false, stream.Media{}) }

// WriteMedia publishes data through the source's Feed like Write when
// join is set and like WriteContinuation when it is not, as a chunk
// holding m audio. While a mid-roll plays, what plays of it in place of
// data is published instead.
func (s *Source) WriteMedia(data []byte, join bool, m stream.Media) { s.midroll.write(data, join, m) }

// SetMetadata replaces the metadata of the source's stream. Listeners
// receive it once they hear that stream: after the mid-roll that plays,
// if that has a title of its own.
func (s *Source) SetMetadata(b *meta.Block) { s.midroll.setMetadata(b) }

// SetSetup sets the setup data that new listeners starting at data
// written from now on receive first.
func (s *Source) SetSetup(setup *stream.Setup) { s.midroll.setSetup(setup) }

// SetInfo sets what the source declares about its stream, as
// stream.Feed.SetInfo does.
func (s *Source) SetInfo(info meta.StreamInfo) { s.feed.SetInfo(info) }

// SetKey sets the key that says which running streams the source's stream
// can continue, as stream.Feed.SetKey does.
func (s *Source) SetKey(key string) { s.feed.SetKey(key) }

// StartStream says that what the source writes from now on is another
// stream, whose key is key, as stream.Feed.StartStream does. A mid-roll
// that plays, or was asked for, is given up when it cannot follow.
func (s *Source) StartStream(key string) []codec.Mismatch { return s.midroll.startStream(key) }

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
// removed its table is removed at once instead, and its stream ends. A
// source that sent no audio while the mount played its fallback changes
// nothing for the listeners.
func (s *Source) CloseWithEnd(end []byte) {
	s.midroll.uncover()
	m := s.mount
	r := m.registry
	r.mu.Lock()
	m.mu.Lock()
	removed := false
	// Listeners still receive s's stream while a source that replaced it
	// has published nothing, which it may never do.
	if s.feed.Outcome() != stream.Unpublished && (m.source == nil || m.source == s || m.source.feed.Outcome() == stream.Unpublished) {
		if key, ok := m.out.Key(); ok {
			m.liveKey = key
		}
	}
	if m.source == s {
		m.source = nil
		if m.kept.Load() {
			// What connects to the path next follows the current
			// configuration, not the removed table.
			if r.dynamic[m.path] == m {
				delete(r.dynamic, m.path)
				m.gone.Store(true)
				r.notifyChanged()
			}
			removed = true
			if m.standby != nil {
				m.fallbackReloaded(m.standby, "The mount, whose table a reload removed, has lost its source, so its listeners no longer receive its fallback's stream.")
				m.standby.Stop()
				m.standby = nil
			}
		} else if m.standby == nil {
			m.startStandby(s.contentType)
		}
	}
	m.mu.Unlock()
	r.mu.Unlock()
	s.feed.Close(s.midroll.end(end))
	if removed {
		m.hls.Close()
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
