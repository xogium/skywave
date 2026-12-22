// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"bufio"
	"net/http"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/netx"
	"github.com/xogium/skywave/internal/observe"
)

// MetricsPath is where Prometheus reads Skywave's metrics.
const MetricsPath = "/metrics"

// setMetricsFrom stores cfg's server.metrics_from for serveMetrics.
func (s *Server) setMetricsFrom(cfg *config.Config) {
	from := cfg.Server.MetricsPrefixes()
	s.metricsFrom.Store(&from)
}

// serveMetrics answers GET /metrics in the Prometheus text format, for
// clients whose address server.metrics_from lists.
func (s *Server) serveMetrics(w http.ResponseWriter, r *http.Request) {
	allowed := netx.Contains(*s.metricsFrom.Load(), auth.ClientAddr(r))
	switch {
	case allowed && clientUnknown(r):
		allowed = false
		s.log.Warn("A request for the metrics was refused because it came through a proxy that is not in server.trusted_proxies, or that did not name its client in X-Forwarded-For, so its address is the proxy's.",
			observe.ID("SW-METRICS-PROXY-REFUSED"), "remote", r.RemoteAddr)
	case !allowed:
		s.log.Warn("A request for the metrics was refused because its address is not in server.metrics_from.",
			observe.ID("SW-METRICS-REFUSED"), "remote", r.RemoteAddr)
	}
	if !allowed {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("This address may not read the metrics.\n")) // The client may already be gone; nothing to do.
		return
	}
	w.Header().Set("Content-Type", observe.MetricContentType)
	w.Header().Set("Cache-Control", "no-store")
	bw := bufio.NewWriter(w)
	s.writeMetrics(observe.NewMetricWriter(bw))
	_ = bw.Flush() // The client may already be gone; nothing to do.
}

// writeMetrics writes every metric to m.
func (s *Server) writeMetrics(m *observe.MetricWriter) {
	st := s.svc.Status()
	m.Gauge("skywave_build_info", "Always 1, labeled with the version of Skywave.", []observe.Label{{Name: "version", Value: st.Version}}, 1)
	m.Gauge("skywave_start_time_seconds", "When Skywave started, as a Unix time.", nil, float64(st.Started.Unix()))
	m.Gauge("skywave_listeners", "Listeners connected across every mount.", nil, float64(st.Listeners))
	m.Gauge("skywave_max_listeners", "The value of server.max_listeners.", nil, float64(st.MaxListeners))
	if l := s.limits.Load(); l != nil {
		m.Gauge("skywave_connections", "Open client connections.", nil, float64(l.open.Load()))
		m.Gauge("skywave_max_connections", "The most client connections the open-file limit leaves room for, 0 for no cap.", nil, float64(l.maxOpen.Load()))
	}
	m.Gauge("skywave_password_backoff_groups", "Address groups the password backoff remembers failures of.", nil, float64(s.verifier.BackoffGroups()))
	s.certs.Expiries(func(file string, at time.Time) {
		m.Gauge("skywave_tls_certificate_expiry_time_seconds", "When the TLS certificate in use expires, as a Unix time.", []observe.Label{{Name: "certificate_file", Value: file}}, float64(at.Unix()))
	})
	s.counters.Write(m)
	s.events.Write(m)
	writeRuntimeMetrics(m)
	writeProcessMetrics(m)

	mounts := s.mounts.Mounts()
	m.Gauge("skywave_mounts", "Mounts that exist, listed or created on the fly.", nil, float64(len(mounts)))
	m.Gauge("skywave_art_bytes", "Bytes the stored cover art takes.", nil, float64(s.art.Total()))
	artBytes := s.art.MountTotals()
	statuses := make([]mountStatus, 0, len(mounts))
	for _, mt := range mounts {
		statuses = append(statuses, mountStatus{label: []observe.Label{{Name: "mount", Value: mt.Path()}}, st: mt.Status()})
	}
	// Each metric's samples must follow one another, so the mounts are
	// walked once per metric.
	gauge := func(name, help string, value func(mountStatus) (float64, bool)) {
		for _, ms := range statuses {
			if v, ok := value(ms); ok {
				m.Gauge(name, help, ms.label, v)
			}
		}
	}
	gauge("skywave_mount_listeners", "Listeners connected to the mount.", func(ms mountStatus) (float64, bool) {
		return float64(ms.st.Listeners), true
	})
	gauge("skywave_mount_max_listeners", "The mount's max_listeners, 0 for no limit of its own.", func(ms mountStatus) (float64, bool) {
		return float64(ms.st.MaxListeners), true
	})
	gauge("skywave_mount_listed", "1 when a [[mount]] table lists the mount, 0 when it was created on the fly.", func(ms mountStatus) (float64, bool) {
		return boolValue(ms.st.Listed), true
	})
	gauge("skywave_mount_source_connected", "1 when a source is streaming to the mount.", func(ms mountStatus) (float64, bool) {
		return boolValue(ms.st.Source != nil), true
	})
	gauge("skywave_mount_playing_fallback", "1 when the mount's listeners receive its fallback's stream.", func(ms mountStatus) (float64, bool) {
		return boolValue(ms.st.PlayingFallback), true
	})
	for _, ms := range statuses {
		m.Counter("skywave_mount_media_seconds_total", "Length of the audio the mount has published, from every source and fallback.", ms.label, ms.st.MediaTime.Seconds())
	}
	gauge("skywave_mount_buffer_bytes", "Stream data the mount's buffer holds.", func(ms mountStatus) (float64, bool) {
		return float64(ms.st.BufferBytes), true
	})
	gauge("skywave_mount_hls_bytes", "Data of the HLS segments the mount keeps in memory.", func(ms mountStatus) (float64, bool) {
		return float64(ms.st.HLSBytes), true
	})
	gauge("skywave_mount_hls_disk_bytes", "Data of the HLS segments the mount keeps on disk.", func(ms mountStatus) (float64, bool) {
		return float64(ms.st.HLSDiskBytes), true
	})
	gauge("skywave_mount_art_bytes", "Bytes the mount's stored cover art takes.", func(ms mountStatus) (float64, bool) {
		return float64(artBytes[ms.st.Path]), true
	})
	gauge("skywave_mount_source_start_time_seconds", "When the mount's source connected, as a Unix time.", func(ms mountStatus) (float64, bool) {
		if ms.st.Source == nil {
			return 0, false
		}
		return float64(ms.st.Source.Since.Unix()), true
	})
	timing := func(name, help string, value func(*mount.Timing) (float64, bool)) {
		gauge(name, help, func(ms mountStatus) (float64, bool) {
			if ms.st.Source == nil || ms.st.Source.Timing == nil {
				return 0, false
			}
			return value(ms.st.Source.Timing)
		})
	}
	timing("skywave_mount_source_audio_seconds", "Length of the audio the mount's source has sent.", func(t *mount.Timing) (float64, bool) {
		return t.Audio.Seconds(), true
	})
	timing("skywave_mount_source_speed_ratio", "How fast the mount's source sends audio compared with real time, on average since its first audio.", func(t *mount.Timing) (float64, bool) {
		return t.Speed, true
	})
	timing("skywave_mount_source_burst_seconds", "How far the mount's source is ahead of its steady pace.", func(t *mount.Timing) (float64, bool) {
		return t.Burst.Seconds(), true
	})
	timing("skywave_mount_source_peak_burst_seconds", "The most the mount's source has been ahead of its steady pace.", func(t *mount.Timing) (float64, bool) {
		return t.PeakBurst.Seconds(), true
	})
	timing("skywave_mount_source_drift_ppm", "The estimated drift of the mount's source's clock, in parts per million, once five minutes of audio have arrived.", func(t *mount.Timing) (float64, bool) {
		return t.DriftPPM, t.Estimated
	})
	timing("skywave_mount_source_jitter_seconds", "The spread of the source's arrivals around its estimated pace.", func(t *mount.Timing) (float64, bool) {
		return t.Jitter.Seconds(), t.Estimated
	})
	timing("skywave_mount_source_silence_seconds", "How long the mount's source's latest audio has been digital silence without a break, 0 when it is not silent or its format is not checked.", func(t *mount.Timing) (float64, bool) {
		return t.Silence.Seconds(), true
	})
	gauge("skywave_mount_source_dejitter_depth_seconds", "Audio the mount's de-jitter buffer holds for the source.", func(ms mountStatus) (float64, bool) {
		if ms.st.Source == nil || ms.st.Source.Dejitter == nil {
			return 0, false
		}
		return ms.st.Source.Dejitter.Depth.Seconds(), true
	})
	for _, ms := range statuses {
		if ms.st.Source != nil && ms.st.Source.Dejitter != nil {
			m.Counter("skywave_mount_source_dejitter_underruns_total", "Times the mount's de-jitter buffer ran empty during the source's connection.", ms.label, float64(ms.st.Source.Dejitter.Underruns))
		}
	}
	link := func(name, help string, value func(*mount.Link) float64) {
		gauge(name, help, func(ms mountStatus) (float64, bool) {
			if ms.st.Source == nil || ms.st.Source.Link == nil {
				return 0, false
			}
			return value(ms.st.Source.Link), true
		})
	}
	link("skywave_mount_source_srt_rtt_seconds", "Smoothed round-trip time of the mount's SRT source's link.", func(l *mount.Link) float64 { return l.RTT.Seconds() })
	link("skywave_mount_source_srt_latency_seconds", "How long SRT holds each packet of the mount's SRT source, as the source and Skywave agreed.", func(l *mount.Link) float64 { return l.Latency.Seconds() })
	for _, c := range []struct {
		name, help string
		value      func(*mount.Link) uint64
	}{
		{"skywave_mount_source_srt_packets_received_total", "Data packets that arrived from the mount's SRT source, resent ones included.", func(l *mount.Link) uint64 { return l.Received }},
		{"skywave_mount_source_srt_packets_lost_total", "Data packets of the mount's SRT source found missing on arrival.", func(l *mount.Link) uint64 { return l.Lost }},
		{"skywave_mount_source_srt_packets_retransmitted_total", "Data packets of the mount's SRT source that arrived after being sent again.", func(l *mount.Link) uint64 { return l.Retransmitted }},
		{"skywave_mount_source_srt_packets_dropped_total", "Data packets of the mount's SRT source that were thrown away on arrival: too late, received already or impossible to decrypt.", func(l *mount.Link) uint64 { return l.Dropped }},
	} {
		for _, ms := range statuses {
			if ms.st.Source != nil && ms.st.Source.Link != nil {
				m.Counter(c.name, c.help, ms.label, float64(c.value(ms.st.Source.Link)))
			}
		}
	}
	relays := s.relays.Status()
	gauge("skywave_mount_relay_failed", "1 while the mount's relay has had no stream for 30 seconds or more.", func(ms mountStatus) (float64, bool) {
		r, ok := relays[ms.st.Path]
		return boolValue(r.Failed), ok
	})
	for _, ms := range statuses {
		if r, ok := relays[ms.st.Path]; ok {
			m.Counter("skywave_mount_relay_connect_failures_total", "Attempts of the mount's relay to get a stream that failed.", ms.label, float64(r.Failures))
		}
	}
}

// mountStatus is a mount's status with its label, taken once per scrape.
type mountStatus struct {
	label []observe.Label
	st    mount.Status
}

// boolValue is 1 for true and 0 for false.
func boolValue(b bool) float64 {
	if b {
		return 1
	}
	return 0
}
