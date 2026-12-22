// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package api

import (
	"math"
	"net/http"
	"time"

	"github.com/xogium/skywave/internal/mount"
)

// Health is the body of GET /health.
type Health struct {
	Status string `json:"status"`
}

// ServerStatus is the body of GET /api/v1/status.
type ServerStatus struct {
	Version       string    `json:"version"`
	Started       time.Time `json:"started"`
	UptimeSeconds int64     `json:"uptime_seconds"`
	Listeners     int64     `json:"listeners"`
	MaxListeners  int       `json:"max_listeners"`
	Mounts        int       `json:"mounts"`
}

// Mount describes one mount in the API.
type Mount struct {
	Path            string  `json:"path"`
	Listed          bool    `json:"listed"`
	Fallback        string  `json:"fallback"`
	FallbackFile    string  `json:"fallback_file"`
	ContentType     string  `json:"content_type"`
	Title           string  `json:"title"`
	Source          *Source `json:"source"`
	PlayingFallback bool    `json:"playing_fallback"`
	// PlayingFallbackFile says that what listeners receive instead of a
	// source is the file FallbackFile names, not Fallback's stream.
	PlayingFallbackFile bool    `json:"playing_fallback_file"`
	Listeners           int64   `json:"listeners"`
	MaxListeners        int     `json:"max_listeners"`
	MediaSeconds        float64 `json:"media_seconds"`
	// MidrollFiles names the files POST /api/v1/midroll plays in turn,
	// without their directories.
	MidrollFiles []string `json:"midroll_files"`
	// MetadataExt holds the extended fields of the metadata listeners
	// receive now, with the song, as GET /{mount}/metadata gives them.
	MetadataExt map[string]string `json:"metadata_ext"`
	// Rewinds says that the mount keeps an HLS rewind of its stream. Only
	// the web admin shows it.
	Rewinds bool `json:"-"`
}

// Source describes a mount's connected source in the API.
type Source struct {
	Remote           string    `json:"remote"`
	UserAgent        string    `json:"user_agent"`
	ContentType      string    `json:"content_type"`
	Connected        time.Time `json:"connected"`
	ConnectedSeconds int64     `json:"connected_seconds"`
	Timing           *Timing   `json:"timing"`
	Dejitter         *Dejitter `json:"dejitter"`
	SRT              *SRT      `json:"srt"`
}

// SRT describes the link of a source that streams over SRT: its
// round-trip time, the latency agreed with the source, and counts of
// the data packets that arrived, were found missing, arrived after being
// sent again, and were dropped on arrival.
type SRT struct {
	RTTMS                float64 `json:"rtt_ms"`
	LatencyMS            int64   `json:"latency_ms"`
	PacketsReceived      uint64  `json:"packets_received"`
	PacketsLost          uint64  `json:"packets_lost"`
	PacketsRetransmitted uint64  `json:"packets_retransmitted"`
	PacketsDropped       uint64  `json:"packets_dropped"`
}

// Dejitter describes a source's de-jitter buffer: the depth it aims
// for, the audio it holds now, and how often it has run empty.
type Dejitter struct {
	TargetSeconds float64 `json:"target_seconds"`
	DepthSeconds  float64 `json:"depth_seconds"`
	Underruns     int     `json:"underruns"`
}

// Timing describes how a source's audio has arrived against real time,
// and how much of its latest audio is digital silence. DriftPPM and
// JitterMS are nil until enough audio has arrived to estimate them.
// SilenceSeconds is 0 when the latest audio is not silent or its format
// is not checked.
type Timing struct {
	AudioSeconds     float64  `json:"audio_seconds"`
	Speed            float64  `json:"speed"`
	BurstSeconds     float64  `json:"burst_seconds"`
	PeakBurstSeconds float64  `json:"peak_burst_seconds"`
	DriftPPM         *float64 `json:"drift_ppm"`
	JitterMS         *float64 `json:"jitter_ms"`
	SilenceSeconds   float64  `json:"silence_seconds"`
}

// round returns v rounded to places decimal places.
func round(v float64, places int) float64 {
	p := math.Pow(10, float64(places))
	return math.Round(v*p) / p
}

// describeTiming returns the API's description of t, or nil.
func describeTiming(t *mount.Timing) *Timing {
	if t == nil {
		return nil
	}
	out := &Timing{AudioSeconds: round(t.Audio.Seconds(), 3), Speed: round(t.Speed, 3),
		BurstSeconds: round(t.Burst.Seconds(), 3), PeakBurstSeconds: round(t.PeakBurst.Seconds(), 3), SilenceSeconds: round(t.Silence.Seconds(), 3)}
	if t.Estimated {
		ppm, jitter := round(t.DriftPPM, 1), round(float64(t.Jitter)/float64(time.Millisecond), 1)
		out.DriftPPM, out.JitterMS = &ppm, &jitter
	}
	return out
}

// MountList is the body of GET /api/v1/mounts.
type MountList struct {
	Mounts []Mount `json:"mounts"`
}

// Listener describes one connected listener in the API.
type Listener struct {
	ID               uint64    `json:"id"`
	Remote           string    `json:"remote"`
	UserAgent        string    `json:"user_agent"`
	Connected        time.Time `json:"connected"`
	ConnectedSeconds int64     `json:"connected_seconds"`
	BytesSent        int64     `json:"bytes_sent"`
}

// ListenerList is the body of GET /api/v1/listeners.
type ListenerList struct {
	Mount     string     `json:"mount"`
	Listeners []Listener `json:"listeners"`
}

// seconds returns the whole seconds from t to now.
func seconds(t, now time.Time) int64 { return int64(now.Sub(t) / time.Second) }

// describe returns the API's description of m at now.
func describe(m *mount.Mount, now time.Time) Mount {
	st := m.Status()
	out := Mount{
		Path: st.Path, Listed: st.Listed, Fallback: st.Fallback, FallbackFile: st.FallbackFile, ContentType: st.ContentType, Title: st.Title,
		PlayingFallback: st.PlayingFallback, PlayingFallbackFile: st.PlayingFallbackFile, Listeners: st.Listeners, MaxListeners: st.MaxListeners,
		MediaSeconds: round(st.MediaTime.Seconds(), 3), MetadataExt: extended(st.Metadata),
		MidrollFiles: append([]string{}, st.MidrollFiles...), Rewinds: rewinds(m),
	}
	if src := st.Source; src != nil {
		out.Source = &Source{Remote: src.Remote, UserAgent: src.UserAgent, ContentType: src.ContentType,
			Connected: src.Since.UTC().Truncate(time.Millisecond), ConnectedSeconds: seconds(src.Since, now), Timing: describeTiming(src.Timing)}
		if d := src.Dejitter; d != nil {
			out.Source.Dejitter = &Dejitter{TargetSeconds: round(d.Target.Seconds(), 3), DepthSeconds: round(d.Depth.Seconds(), 3), Underruns: d.Underruns}
		}
		if l := src.Link; l != nil {
			out.Source.SRT = &SRT{RTTMS: round(float64(l.RTT)/float64(time.Millisecond), 3), LatencyMS: l.Latency.Milliseconds(),
				PacketsReceived: l.Received, PacketsLost: l.Lost, PacketsRetransmitted: l.Retransmitted, PacketsDropped: l.Dropped}
		}
	}
	return out
}

// ServeHealth answers GET /health, which needs no credentials, with
// {"status": "ok"} while the server is running. It answers HEAD too, which
// some monitoring systems send.
func (s *Service) ServeHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		Error(w, http.StatusMethodNotAllowed, r.URL.Path+" accepts only GET and HEAD.")
		return
	}
	writeJSON(w, http.StatusOK, Health{Status: "ok"})
}

// ServeStatus answers GET /api/v1/status for an administrator.
func (s *Service) ServeStatus(w http.ResponseWriter, r *http.Request) {
	if !allow(w, r, http.MethodGet) || !s.Authorize(w, r, nil) {
		return
	}
	writeJSON(w, http.StatusOK, s.Status())
}

// Status describes the server now.
func (s *Service) Status() ServerStatus {
	return ServerStatus{
		Version: s.version, Started: s.started.UTC().Truncate(time.Second), UptimeSeconds: seconds(s.started, time.Now()),
		Listeners: s.opt.Listeners(), MaxListeners: s.settings.Load().maxListeners, Mounts: len(s.opt.Mounts.Mounts()),
	}
}

// ServeMounts answers GET /api/v1/mounts for an administrator.
func (s *Service) ServeMounts(w http.ResponseWriter, r *http.Request) {
	if !allow(w, r, http.MethodGet) || !s.Authorize(w, r, nil) {
		return
	}
	writeJSON(w, http.StatusOK, MountList{Mounts: s.Mounts()})
}

// Mounts describes every mount now.
func (s *Service) Mounts() []Mount {
	now := time.Now()
	list := []Mount{}
	for _, m := range s.opt.Mounts.Mounts() {
		list = append(list, describe(m, now))
	}
	return list
}

// Describe describes m now.
func (s *Service) Describe(m *mount.Mount) Mount { return describe(m, time.Now()) }

// ServeMount answers GET /api/v1/mount?mount=..., for an administrator
// or the mount's source.
func (s *Service) ServeMount(w http.ResponseWriter, r *http.Request) {
	if !allow(w, r, http.MethodGet) {
		return
	}
	m := s.mountParam(w, r)
	if m == nil || !s.Authorize(w, r, m) {
		return
	}
	writeJSON(w, http.StatusOK, s.Describe(m))
}

// ServeListeners answers GET /api/v1/listeners?mount=..., for an
// administrator or the mount's source.
func (s *Service) ServeListeners(w http.ResponseWriter, r *http.Request) {
	if !allow(w, r, http.MethodGet) {
		return
	}
	m := s.mountParam(w, r)
	if m == nil || !s.Authorize(w, r, m) {
		return
	}
	writeJSON(w, http.StatusOK, ListenerList{Mount: m.Path(), Listeners: s.Listeners(m)})
}

// Listeners describes m's listeners now.
func (s *Service) Listeners(m *mount.Mount) []Listener {
	now := time.Now()
	list := []Listener{}
	for _, l := range m.ListListeners() {
		list = append(list, Listener{ID: l.ID, Remote: l.Remote, UserAgent: l.UserAgent,
			Connected: l.Since.UTC().Truncate(time.Millisecond), ConnectedSeconds: seconds(l.Since, now), BytesSent: l.Sent})
	}
	return list
}
