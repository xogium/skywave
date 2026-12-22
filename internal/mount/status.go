// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package mount

import (
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/mount/fallback"
)

// Status describes a mount at one moment, as the administration
// interfaces report it.
type Status struct {
	// Path is the mount's URL path.
	Path string
	// Listed reports whether a [[mount]] table lists the mount, rather
	// than a source having created it on the fly.
	Listed bool
	// Fallback is the path of the mount's fallback, or empty.
	Fallback string
	// MidrollFiles names the mount's mid-roll files in the same way, in
	// the order they play.
	MidrollFiles []string
	// FallbackFile is the name of the mount's fallback file without its
	// directory, or empty.
	FallbackFile string
	// ContentType is the type of the stream listeners receive, or empty
	// when no stream is running.
	ContentType string
	// Title is the newest title of that stream, or empty.
	Title string
	// Metadata is the newest metadata of that stream, which Title is
	// the song of, or nil.
	Metadata *meta.Block
	// Source describes the connected source, or is nil.
	Source *SourceStatus
	// PlayingFallback reports whether listeners receive the fallback's
	// stream or the fallback file, and PlayingFallbackFile whether it is
	// the file.
	PlayingFallback, PlayingFallbackFile bool
	// Listeners is how many listeners are connected; MaxListeners is the
	// mount's limit, 0 for none.
	Listeners    int64
	MaxListeners int
	// MediaTime is the length of the audio the mount has published,
	// from every source and fallback since it was made.
	MediaTime time.Duration
	// BufferBytes is the stream data the mount's ring holds, and
	// HLSBytes and HLSDiskBytes that of the HLS segments it keeps in
	// memory and on disk.
	BufferBytes, HLSBytes, HLSDiskBytes int64
}

// SourceStatus describes a mount's connected source.
type SourceStatus struct {
	// Remote is the source's address, as host:port, and UserAgent the
	// User-Agent header it sent.
	Remote    string
	UserAgent string
	// ContentType is the type the source declared.
	ContentType string
	// Since is when the source attached.
	Since time.Time
	// Timing is the latest measurement of the source's audio against
	// real time, or nil for a source whose format gives no durations.
	Timing *Timing
	// Dejitter describes the source's de-jitter buffer, or is nil when
	// it has none.
	Dejitter *Dejitter
	// Link describes the source's SRT link, or is nil for a source that
	// does not use SRT.
	Link *Link
}

// Link describes the SRT link a source streams over.
type Link struct {
	// RTT is the smoothed round-trip time, and Latency the time SRT
	// holds each packet, as source and server agreed.
	RTT     time.Duration
	Latency time.Duration
	// Received counts the data packets that arrived, resent ones
	// included; Lost those found missing, Retransmitted the resent ones
	// that arrived, and Dropped those thrown away on arrival: too late
	// to be played, received already, or not to be decrypted. A packet
	// that never arrives is not in Dropped.
	Received, Lost, Retransmitted, Dropped uint64
}

// SetLink makes the source's status describe its SRT link with what
// describe returns, which is called without any lock of the mount held.
func (s *Source) SetLink(describe func() Link) { s.link.Store(&describe) }

// Dejitter describes a source's de-jitter buffer.
type Dejitter struct {
	// Target is the audio the buffer holds before it releases any, and
	// Depth the audio it holds now ahead of what listeners receive.
	Target time.Duration
	Depth  time.Duration
	// Underruns counts the times it ran empty.
	Underruns int
}

// SetDejitter makes the source's status describe its de-jitter buffer
// with what describe returns, which is called without any lock of the
// mount held.
func (s *Source) SetDejitter(describe func() Dejitter) { s.dejitter.Store(&describe) }

// Timing describes how a source's audio has arrived against real time,
// as its handler last measured it.
type Timing struct {
	// Audio is the length of the audio received.
	Audio time.Duration
	// Speed is the audio received per unit of real time since it began.
	Speed float64
	// Burst is how far the audio is ahead of real time now, compared
	// with the least it has been, and PeakBurst the most Burst has been.
	Burst     time.Duration
	PeakBurst time.Duration
	// Estimated is set once enough audio has arrived to estimate the
	// source's clock drift, DriftPPM in parts per million, positive for
	// a clock that runs fast, and the jitter of its arrival times.
	Estimated bool
	DriftPPM  float64
	Jitter    time.Duration
	// Silence is how much of the latest audio is digital silence, every
	// sample zero, in a run up to the latest frame: 0 when that frame
	// was not silent, or when the format is one whose silence Skywave
	// cannot tell.
	Silence time.Duration
}

// SetTiming records the latest measurement of the source's audio.
func (s *Source) SetTiming(t Timing) { s.timing.Store(&t) }

// Identify records the address and user agent of the source's client,
// which the administration interfaces report.
func (s *Source) Identify(remote, userAgent string) {
	m := s.mount
	m.mu.Lock()
	s.remote, s.userAgent = remote, userAgent
	m.mu.Unlock()
}

// Status describes the mount now.
func (m *Mount) Status() Status {
	set := m.settings.Load()
	cfg := set.cfg
	hlsBytes, hlsDiskBytes := m.hls.Snapshot().Bytes()
	st := Status{
		Path:         m.path,
		Listed:       !m.onTheFly.Load(),
		Fallback:     cfg.Fallback,
		Listeners:    m.Listeners(),
		MaxListeners: cfg.MaxListeners,
		MediaTime:    m.out.MediaTime(),
		BufferBytes:  m.out.Buffered(),
		HLSBytes:     hlsBytes,
		HLSDiskBytes: hlsDiskBytes,
	}
	if set.file != nil {
		st.FallbackFile = set.file.Name
	}
	for _, r := range set.midrolls {
		st.MidrollFiles = append(st.MidrollFiles, r.File.Name)
	}
	st.ContentType, _ = m.out.ContentType()
	if b := m.out.Metadata(); b != nil {
		st.Title, st.Metadata = b.Title(), b
	}
	m.mu.Lock()
	var dejitter *func() Dejitter
	var link *func() Link
	if s := m.source; s != nil {
		st.Source = &SourceStatus{Remote: s.remote, UserAgent: s.userAgent, ContentType: s.contentType, Since: s.since, Timing: s.timing.Load()}
		dejitter = s.dejitter.Load()
		link = s.link.Load()
	}
	if m.standby != nil {
		var played fallback.Played
		played, st.PlayingFallback = m.standby.Playing()
		st.PlayingFallbackFile = played.File != ""
	}
	m.mu.Unlock()
	if dejitter != nil {
		d := (*dejitter)()
		st.Source.Dejitter = &d
	}
	if link != nil {
		l := (*link)()
		st.Source.Link = &l
	}
	return st
}

// Mounts returns every mount, listed or created on the fly, in order of
// path.
func (r *Registry) Mounts() []*Mount {
	r.mu.Lock()
	fixed := *r.fixed.Load()
	all := make([]*Mount, 0, len(fixed)+len(r.dynamic))
	all = slices.AppendSeq(all, maps.Values(r.dynamic))
	r.mu.Unlock()
	all = slices.AppendSeq(all, maps.Values(fixed))
	slices.SortFunc(all, func(a, b *Mount) int { return strings.Compare(a.path, b.path) })
	return all
}

// StreamInfo describes the stream that m's listeners receive now: what
// its source, or the fallback it plays, declares, with each stream_*
// key that m's configuration sets in its place. It is empty but for
// those keys while nothing plays.
func (m *Mount) StreamInfo() meta.StreamInfo {
	cfg := m.Config()
	info := meta.StreamInfo{
		Name: cfg.StreamName, Description: cfg.StreamDescription, Genre: cfg.StreamGenre, URL: cfg.StreamURL,
		Bitrate: cfg.StreamBitrate,
	}
	switch cfg.StreamPublic {
	case config.PublicYes:
		info.Public = "1"
	case config.PublicNo:
		info.Public = "0"
	}
	return m.out.StreamInfo().Override(info)
}

// Probe returns once it has taken, one after another, the registry's
// lock and the locks of every mount that sources and listeners take as
// they connect, leave and publish, and released each, which shows that
// nothing holds any of them.
func (r *Registry) Probe() {
	for _, m := range r.Mounts() {
		m.probe()
	}
}

// probe takes and releases m's lock, the lock of each shard of its
// listeners, and its Output's lock.
func (m *Mount) probe() {
	probeLock(&m.mu)
	for i := range m.listeners.shards {
		probeLock(&m.listeners.shards[i].mu)
	}
	m.out.Probe()
}

// probeLock takes mu and releases it, returning once nothing else holds
// it.
func probeLock(mu *sync.Mutex) {
	mu.Lock()
	defer mu.Unlock()
}
