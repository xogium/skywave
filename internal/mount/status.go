// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package mount

import (
	"maps"
	"slices"
	"strings"
	"time"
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
	// ContentType is the type of the stream listeners receive, or empty
	// when no stream is running.
	ContentType string
	// Title is the newest title of that stream, or empty.
	Title string
	// Source describes the connected source, or is nil.
	Source *SourceStatus
	// PlayingFallback reports whether listeners receive the fallback's
	// stream.
	PlayingFallback bool
	// Listeners is how many listeners are connected; MaxListeners is the
	// mount's limit, 0 for none.
	Listeners    int64
	MaxListeners int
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
}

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
	st := Status{
		Path:         m.cfg.Path,
		Listed:       !m.onTheFly,
		Fallback:     m.cfg.Fallback,
		Listeners:    m.Listeners(),
		MaxListeners: m.cfg.MaxListeners,
	}
	st.ContentType, _ = m.out.ContentType()
	if b := m.out.Metadata(); b != nil {
		st.Title = b.Title()
	}
	m.mu.Lock()
	if s := m.source; s != nil {
		st.Source = &SourceStatus{Remote: s.remote, UserAgent: s.userAgent, ContentType: s.contentType, Since: s.since}
	}
	st.PlayingFallback = m.standby != nil && m.standby.Playing()
	m.mu.Unlock()
	return st
}

// Mounts returns every mount, listed or created on the fly, in order of
// path.
func (r *Registry) Mounts() []*Mount {
	r.mu.Lock()
	all := make([]*Mount, 0, len(r.fixed)+len(r.dynamic))
	all = slices.AppendSeq(all, maps.Values(r.dynamic))
	r.mu.Unlock()
	all = slices.AppendSeq(all, maps.Values(r.fixed))
	slices.SortFunc(all, func(a, b *Mount) int { return strings.Compare(a.cfg.Path, b.cfg.Path) })
	return all
}
