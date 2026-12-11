// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package config

import (
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/observe"
)

// logLevel returns the slog level for a log.level value and whether the
// value is accepted.
func logLevel(name string) (slog.Level, bool) {
	switch name {
	case "debug":
		return slog.LevelDebug, true
	case "info":
		return slog.LevelInfo, true
	case "warn":
		return slog.LevelWarn, true
	case "error":
		return slog.LevelError, true
	}
	return 0, false
}

// Limits on validated values.
const (
	minHeaderBytes = 1024
	maxHeaderBytes = 1 << 20

	minSendBuffer = 4 << 10
	maxSendBuffer = 16 << 20

	maxListeners = 1 << 20
	maxMounts    = 1 << 16

	maxArtBytes = 8 << 20
	// minMemoryLimit is 64 MiB, the memory one password check takes with
	// the default costs; a lower limit would only keep the garbage
	// collector running.
	minMemoryLimit = 64 << 20
	// maxArtTotalBytes is 4 GiB, or the largest int on a 32-bit system,
	// where server.art_total_bytes cannot hold more.
	maxArtTotalBytes = min(4<<30, math.MaxInt)
	maxPublicURLLen  = 512
)

// validate checks every key of cfg and returns all problems found. The
// problems carry keys but no file name or position.
//
// mountKeys lists, for each [[mount]] table, the keys the file sets in
// it; it may be nil, in which case every key counts as set.
func validate(cfg *Config, mountKeys []map[string]bool) []Problem {
	var problems []Problem
	add := func(key, format string, args ...any) {
		problems = append(problems, Problem{Key: key, Message: fmt.Sprintf(format, args...)})
	}

	validateServer(cfg, add)
	validateLimits(&cfg.Server, add)
	if _, ok := logLevel(cfg.Log.Level); !ok {
		add("log.level", "log.level must be one of debug, info, warn or error, but it is %q.", cfg.Log.Level)
	}
	if cfg.Log.Format != "text" && cfg.Log.Format != "json" {
		add("log.format", "log.format must be text or json, but it is %q.", cfg.Log.Format)
	}
	validateAdmin(cfg, add)
	problems = append(problems, validateMounts(cfg, mountKeys)...)
	for i, h := range cfg.EventWebhooks {
		problems = append(problems, validateEventWebhook(fmt.Sprintf("event_webhook[%d]", i+1), h)...)
	}
	return problems
}

// addFunc records a problem with key, described by a format and its
// arguments as fmt.Sprintf takes them.
type addFunc func(key, format string, args ...any)

// validateServer checks the addresses Skywave listens on, the PROXY
// protocol, trusted proxy and origin lists, and that TLS has a
// certificate when a listener asks for it.
func validateServer(cfg *Config, add addFunc) {
	s := &cfg.Server
	if len(s.Listen) == 0 && len(s.Listeners) == 0 {
		add("server.listen", "server.listen and the [[server.listener]] tables must name at least one address to listen on.")
	}
	seen := make(map[string]bool, len(s.Listen)+len(s.Listeners))
	for _, addr := range s.Listen {
		if msg := checkListenAddress(addr); msg != "" {
			add("server.listen", "server.listen contains %q, which %s.", addr, msg)
			continue
		}
		if seen[addr] {
			add("server.listen", "server.listen contains %q more than once.", addr)
		}
		seen[addr] = true
	}
	proxied, secure := false, false
	for i, l := range s.Listeners {
		secure = secure || l.TLS
		if l.HTTP2 && !l.TLS {
			k := fmt.Sprintf("server.listener[%d].http2", i+1)
			add(k, "%s is set, but HTTP/2 is offered only over TLS, and server.listener[%d] does not set tls.", k, i+1)
		}
		if l.ShoutcastMount != "" {
			k := fmt.Sprintf("server.listener[%d].shoutcast_mount", i+1)
			if msg := CheckMountPath(l.ShoutcastMount); msg != "" {
				add(k, "%s is %q, which %s.", k, l.ShoutcastMount, msg)
			}
			if l.TLS {
				add(k, "%s is set, but Shoutcast sources do not use TLS, and server.listener[%d] sets tls.", k, i+1)
			}
		}
		key := fmt.Sprintf("server.listener[%d].address", i+1)
		if l.Address == "" {
			continue // Reported as missing.
		}
		if msg := checkListenAddress(l.Address); msg != "" {
			add(key, "%s is %q, which %s.", key, l.Address, msg)
			continue
		}
		if seen[l.Address] {
			add(key, "%s is %q, which server.listen or another [[server.listener]] table already names.", key, l.Address)
		}
		seen[l.Address] = true
		proxied = proxied || l.ProxyProtocol
	}
	udp := make(map[string]bool, len(s.SRT))
	for i, t := range s.SRT {
		if t.Latency.Std() < MinSRTLatency || t.Latency.Std() > MaxSRTLatency {
			k := fmt.Sprintf("server.srt[%d].latency", i+1)
			add(k, "%s must be between %v and %v, but it is %v.", k, MinSRTLatency, MaxSRTLatency, t.Latency.Std())
		}
		key := fmt.Sprintf("server.srt[%d].address", i+1)
		if t.Address == "" {
			continue // Reported as missing.
		}
		if msg := checkListenAddress(t.Address); msg != "" {
			add(key, "%s is %q, which %s.", key, t.Address, msg)
			continue
		}
		if udp[t.Address] {
			add(key, "%s is %q, which another [[server.srt]] table already names.", key, t.Address)
		}
		udp[t.Address] = true
	}
	for _, p := range s.ProxyProtocolFrom {
		if _, err := parsePrefix(p); err != nil {
			add("server.proxy_protocol_from", "server.proxy_protocol_from contains %q, which is not an IP address or CIDR range: %v.", p, err)
		}
	}
	for _, p := range s.TrustedProxies {
		if _, err := parsePrefix(p); err != nil {
			add("server.trusted_proxies", "server.trusted_proxies contains %q, which is not an IP address or CIDR range: %v.", p, err)
		}
	}
	for _, o := range s.TrustedOrigins {
		if err := http.NewCrossOriginProtection().AddTrustedOrigin(o); err != nil {
			add("server.trusted_origins", "server.trusted_origins contains %q, which is not an origin such as \"https://panel.example.com\": %v.", o, err)
		}
	}
	for _, p := range s.MetricsFrom {
		if _, err := parsePrefix(p); err != nil {
			add("server.metrics_from", "server.metrics_from contains %q, which is not an IP address or CIDR range: %v.", p, err)
		}
	}
	if secure && len(cfg.TLS.Certificates) == 0 {
		add("tls", "A [[server.listener]] table sets tls, so at least one [[tls.certificate]] table must name a certificate and key.")
	}
	if proxied && len(s.ProxyProtocolFrom) == 0 {
		add("server.proxy_protocol_from", "server.proxy_protocol_from must name the proxies allowed to send PROXY headers, because a [[server.listener]] table sets proxy_protocol.")
	}
}

// validateLimits checks s's timeouts, sizes and counts, its public URL,
// cover art and memory limits.
func validateLimits(s *Server, add addFunc) {
	if s.ShutdownTimeout <= 0 {
		add("server.shutdown_timeout", "server.shutdown_timeout must be greater than zero, but it is %s.", s.ShutdownTimeout.Std())
	}
	if s.ReadHeaderTimeout <= 0 {
		add("server.read_header_timeout", "server.read_header_timeout must be greater than zero, but it is %s.", s.ReadHeaderTimeout.Std())
	}
	if s.RequestBodyTimeout <= 0 {
		add("server.request_body_timeout", "server.request_body_timeout must be greater than zero, but it is %s.", s.RequestBodyTimeout.Std())
	}
	if s.MaxHeaderBytes < minHeaderBytes || s.MaxHeaderBytes > maxHeaderBytes {
		add("server.max_header_bytes", "server.max_header_bytes must be between %d and %d bytes, but it is %d.", minHeaderBytes, maxHeaderBytes, s.MaxHeaderBytes)
	}
	if s.ListenerWriteTimeout <= 0 {
		add("server.listener_write_timeout", "server.listener_write_timeout must be greater than zero, but it is %s.", s.ListenerWriteTimeout.Std())
	}
	if s.ListenerSendBuffer != 0 && (s.ListenerSendBuffer < minSendBuffer || s.ListenerSendBuffer > maxSendBuffer) {
		add("server.listener_send_buffer", "server.listener_send_buffer must be 0 or between %d and %d bytes, but it is %d.", minSendBuffer, maxSendBuffer, s.ListenerSendBuffer)
	}
	if s.MaxListeners < 1 || s.MaxListeners > maxListeners {
		add("server.max_listeners", "server.max_listeners must be between 1 and %d, but it is %d.", maxListeners, s.MaxListeners)
	}
	if s.MaxListenersPerAddress < 0 || s.MaxListenersPerAddress > maxListeners {
		add("server.max_listeners_per_address", "server.max_listeners_per_address must be between 0 and %d, but it is %d.", maxListeners, s.MaxListenersPerAddress)
	}
	if s.MaxConnectionsPerAddress < 0 || s.MaxConnectionsPerAddress > maxListeners {
		add("server.max_connections_per_address", "server.max_connections_per_address must be between 0 and %d, but it is %d.", maxListeners, s.MaxConnectionsPerAddress)
	}
	if s.MaxMounts < 0 || s.MaxMounts > maxMounts {
		add("server.max_mounts", "server.max_mounts must be between 0 and %d, but it is %d.", maxMounts, s.MaxMounts)
	}
	if s.PublicURL != "" {
		if u, err := url.Parse(s.PublicURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || len(s.PublicURL) > maxPublicURLLen {
			add("server.public_url", "server.public_url must be an absolute http or https URL of at most %d bytes, with a host and without a user name, query or fragment, but it is %q.", maxPublicURLLen, s.PublicURL)
		}
	}
	if s.ArtMaxBytes < 1 || s.ArtMaxBytes > maxArtBytes {
		add("server.art_max_bytes", "server.art_max_bytes must be between 1 and %d bytes, but it is %d.", maxArtBytes, s.ArtMaxBytes)
	}
	if s.ArtTotalBytes < s.ArtMaxBytes || s.ArtTotalBytes > maxArtTotalBytes {
		add("server.art_total_bytes", "server.art_total_bytes must be between server.art_max_bytes (%d) and %d bytes, but it is %d.", s.ArtMaxBytes, maxArtTotalBytes, s.ArtTotalBytes)
	}
	if s.MemoryLimit != 0 && s.MemoryLimit < minMemoryLimit {
		add("server.memory_limit", "server.memory_limit must be 0 or at least %d bytes, but it is %d.", minMemoryLimit, s.MemoryLimit)
	}
}

// validateAdmin checks the [admin] table.
func validateAdmin(cfg *Config, add addFunc) {
	s := &cfg.Server
	if msg := checkUser(cfg.Admin.User); msg != "" {
		add("admin.user", "admin.user %s", msg)
	}
	if h := cfg.Admin.PasswordHash; h != "" {
		if _, err := auth.ParseHash(h); err != nil {
			add("admin.password_hash", "admin.password_hash is not a valid hash (%v); generate one with skywave hash-password.", err)
		}
	}
	if cfg.Admin.RequireTwoStep && s.StateDir == "" {
		add("admin.require_two_step", "admin.require_two_step needs server.state_dir, the directory where TOTP secrets are kept, but server.state_dir is empty.")
	}
}

// checkUser returns why user cannot be a user name for HTTP Basic
// authentication, or an empty string if it can.
func checkUser(user string) string {
	switch {
	case user == "":
		return "must not be empty."
	case len(user) > maxSourceUser:
		return fmt.Sprintf("must be at most %d bytes long.", maxSourceUser)
	case strings.ContainsAny(user, ":\r\n"):
		return "must not contain a colon or a line break, because HTTP Basic authentication cannot carry them."
	}
	return ""
}

// Limits on mount values.
const (
	maxMountPathLen = 256
	minBufferSize   = 64 << 10
	maxBufferSize   = 64 << 20
	maxSourceUser   = 128 // Also the limit of admin.user.
	minIcyMetaint   = 1024
	maxIcyMetaint   = 65536
	// maxMetadataHistory bounds a mount's metadata_history, as
	// meta.MaxHistory does.
	maxMetadataHistory = 100
	// maxDriftWarningPPM is a clock running at double speed.
	maxDriftWarningPPM = 1000000
	// The unpaced allowance must cover an encoder's buffer sent on
	// connect, and stays within what a mount's buffer is meant for.
	// minDejitterBuffer and maxDejitterBuffer bound a de-jitter buffer
	// that is on: shorter cannot cover jitter, longer delays listeners
	// and holds more of each mount's audio in memory.
	minDejitterBuffer = 100 * time.Millisecond
	maxDejitterBuffer = 10 * time.Second
	// minHLSSegment and maxHLSSegment bound hls_segment; minHLSWindow,
	// the three target durations a live playlist must at least last
	// (RFC 8216 section 6.2.2), and maxHLSWindow bound hls_window, which
	// with the segments kept after it sets a mount's HLS memory.
	minHLSSegment = time.Second
	maxHLSSegment = 30 * time.Second
	minHLSWindow  = 3
	// minHLSPart bounds hls_part from below: shorter parts multiply the
	// requests each player makes for little less delay.
	minHLSPart          = 200 * time.Millisecond
	maxHLSWindow        = 60
	minUnpacedAllowance = time.Second
	maxUnpacedAllowance = time.Hour
	// maxReconnectGrace bounds how long listeners wait silently.
	maxReconnectGrace = time.Hour
)

// MaxShoutcastID is the largest stream ID a Shoutcast source may give.
const MaxShoutcastID = 65535

// ReservedFirstSegments returns the first path segments that Skywave
// keeps for its own endpoints, so that no mount path may start with
// them.
func ReservedFirstSegments() []string {
	return []string{"admin", "admin.cgi", "api", "art", "health", "hls", "metrics", "status-json.xsl"}
}

// ReservedSubresources returns the names of the endpoints that each
// mount has under its own path, as in /live/metadata, so that no
// segment of a mount path after the first may be one of them.
func ReservedSubresources() []string {
	return []string{"metadata", "metadata-history", "manage", "hls.m3u8", "listen"}
}

// boundBy names the settings whose valid range depends on another
// setting: the key each is bounded by. A mount that sets the bound
// itself can make an inherited value invalid, so the value is checked
// again on the mount.
var boundBy = map[string]string{
	"burst_size": "buffer_size",
	"hls_part":   "hls_segment",
}

// validateMounts checks [mount_defaults] and every [[mount]] table. A
// value a mount inherits is checked only on [mount_defaults], so that a
// bad default is reported once rather than once per mount, except for
// the settings boundBy lists, when the mount sets their bound.
func validateMounts(cfg *Config, mountKeys []map[string]bool) []Problem {
	var problems []Problem
	problems = append(problems, validateSettings("mount_defaults", cfg.MountDefaults, func(string) bool { return true })...)
	paths := make(map[string]int, len(cfg.Mounts))
	ids := make(map[int]int)
	for i, m := range cfg.Mounts {
		label := fmt.Sprintf("mount[%d]", i+1)
		if m.ShoutcastID != 0 {
			if m.ShoutcastID < 1 || m.ShoutcastID > MaxShoutcastID {
				problems = append(problems, Problem{Key: label + ".shoutcast_id", Message: fmt.Sprintf("%s.shoutcast_id must be 0 or between 1 and %d, but it is %d.", label, MaxShoutcastID, m.ShoutcastID)})
			} else if first, dup := ids[m.ShoutcastID]; dup {
				problems = append(problems, Problem{Key: label + ".shoutcast_id", Message: fmt.Sprintf("%s.shoutcast_id is %d, which mount[%d] already uses.", label, m.ShoutcastID, first)})
			} else {
				ids[m.ShoutcastID] = i + 1
			}
		}
		problems = append(problems, validateRelay(label, m)...)
		problems = append(problems, validateStreamInfo(label, m)...)
		if m.Path != "" {
			if msg := CheckMountPath(m.Path); msg != "" {
				problems = append(problems, Problem{Key: label + ".path", Message: fmt.Sprintf("%s.path is %q, which %s.", label, m.Path, msg)})
			} else if first, dup := paths[m.Path]; dup {
				problems = append(problems, Problem{Key: label + ".path", Message: fmt.Sprintf("%s.path is %q, which mount[%d] already uses.", label, m.Path, first)})
			} else {
				paths[m.Path] = i + 1
			}
		}
		var given map[string]bool
		if i < len(mountKeys) {
			given = mountKeys[i]
		}
		check := func(key string) bool {
			bound, ok := boundBy[key]
			return given == nil || given[key] || ok && given[bound]
		}
		problems = append(problems, validateSettings(label, m.MountSettings, check)...)
		if m.Fallback != "" {
			if msg := CheckMountPath(m.Fallback); msg != "" {
				problems = append(problems, Problem{Key: label + ".fallback", Message: fmt.Sprintf("%s.fallback is %q, which %s.", label, m.Fallback, msg)})
			} else if m.Fallback == m.Path {
				problems = append(problems, Problem{Key: label + ".fallback", Message: fmt.Sprintf("%s.fallback names the mount's own path, %q.", label, m.Path)})
			}
		}
	}
	return append(problems, fallbackCycles(cfg)...)
}

// validateRelay checks the relay keys of the [[mount]] table m, named
// label in problems.
func validateRelay(label string, m Mount) []Problem {
	var problems []Problem
	add := func(key, msg string) {
		problems = append(problems, Problem{Key: label + "." + key, Message: label + "." + key + " " + msg})
	}
	if m.RelayURL == "" {
		if m.RelayPasswordFile != "" {
			add("relay_password_file", "is set, but the mount has no relay_url to send the password to.")
		}
		return problems
	}
	if m.SRTPassphraseFile != "" {
		add("srt_passphrase_file", "is set, but the mount has a relay_url, so it takes no SRT source.")
	}
	// The URL may carry a password or a token, so it is not quoted.
	u, err := url.Parse(m.RelayURL)
	switch {
	case err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Fragment != "":
		add("relay_url", "must be an absolute http or https URL with a host and without a fragment.")
	case u.User != nil && func() bool { _, set := u.User.Password(); return set }():
		add("relay_url", "holds a password; put the password in a file named by relay_password_file instead, so that it stays out of logs and status pages.")
	case m.RelayPasswordFile != "" && u.User.Username() == "":
		add("relay_password_file", "is set, but relay_url has no user name to send the password with, as in https://relay@example.com/live.")
	}
	if m.ShoutcastID != 0 {
		add("shoutcast_id", "is set, but the mount has a relay_url, so it takes no Shoutcast source.")
	}
	return problems
}

// maxStreamText is the longest stream_name, stream_description,
// stream_genre or stream_url accepted, in bytes.
const maxStreamText = 512

// validateStreamInfo checks the stream information keys of the [[mount]]
// table m, named label in problems.
func validateStreamInfo(label string, m Mount) []Problem {
	var problems []Problem
	add := func(key, msg string) {
		problems = append(problems, Problem{Key: label + "." + key, Message: label + "." + key + " " + msg})
	}
	for _, f := range []struct{ key, value string }{
		{"stream_name", m.StreamName}, {"stream_description", m.StreamDescription},
		{"stream_genre", m.StreamGenre}, {"stream_url", m.StreamURL},
	} {
		switch {
		case len(f.value) > maxStreamText:
			add(f.key, fmt.Sprintf("is %d bytes long; it may be at most %d.", len(f.value), maxStreamText))
		case !utf8.ValidString(f.value) || strings.ContainsFunc(f.value, unicode.IsControl):
			add(f.key, "holds a control character or text that is not UTF-8; it is sent to listeners in a response header, which must be one line.")
		}
	}
	if m.StreamURL != "" {
		if u, err := url.Parse(m.StreamURL); err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
			add("stream_url", fmt.Sprintf("is %.100q, which is not an absolute http or https URL.", m.StreamURL))
		}
	}
	switch m.StreamPublic {
	case "", PublicYes, PublicNo:
	default:
		add("stream_public", fmt.Sprintf("is %.40q; it must be %q, %q, or empty to keep what the source declares.", m.StreamPublic, PublicYes, PublicNo))
	}
	if m.StreamBitrate < 0 || m.StreamBitrate > 100000 {
		add("stream_bitrate", fmt.Sprintf("is %d; it must be a bitrate in kbit/s from 1 to 100000, or 0 to keep what the source declares.", m.StreamBitrate))
	}
	return problems
}

// fallbackCycles reports every chain of fallbacks between listed mounts
// that leads back to a mount already in it, once per cycle, at the first
// mount of the cycle in the file. Mounts created on the fly have no
// fallback, so only listed mounts can form a cycle.
func fallbackCycles(cfg *Config) []Problem {
	index := make(map[string]int, len(cfg.Mounts))
	for i, m := range cfg.Mounts {
		if _, dup := index[m.Path]; !dup {
			index[m.Path] = i
		}
	}
	var problems []Problem
	reported := make(map[int]bool)
	for start, m := range cfg.Mounts {
		if m.Fallback == "" || m.Fallback == m.Path || reported[start] {
			continue
		}
		chain := []string{m.Path}
		seen := map[int]bool{start: true}
		for i := start; ; {
			next, ok := index[cfg.Mounts[i].Fallback]
			if !ok || cfg.Mounts[i].Fallback == "" {
				break
			}
			chain = append(chain, cfg.Mounts[next].Path)
			if next == start {
				for j := range seen {
					reported[j] = true
				}
				label := fmt.Sprintf("mount[%d]", start+1)
				problems = append(problems, Problem{Key: label + ".fallback", Message: fmt.Sprintf("%s.fallback makes a cycle: %s, so none of these mounts would ever reach a stream.", label, describeChain(chain))})
				break
			}
			if seen[next] {
				break // A cycle that does not include start, found from its own first mount.
			}
			seen[next] = true
			i = next
		}
	}
	return problems
}

// describeChain describes a chain of fallbacks in words.
func describeChain(chain []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s falls back to %s", chain[0], chain[1])
	for _, p := range chain[2:] {
		fmt.Fprintf(&b, ", which falls back to %s", p)
	}
	return b.String()
}

// validateSettings checks the mount settings s of the table called label,
// skipping the keys for which check returns false.
func validateSettings(label string, s MountSettings, check func(key string) bool) []Problem {
	var problems []Problem
	add := func(key, format string, args ...any) {
		if check(key) {
			problems = append(problems, Problem{Key: label + "." + key, Message: label + "." + key + " " + fmt.Sprintf(format, args...)})
		}
	}
	if msg := checkUser(s.SourceUser); msg != "" {
		add("source_user", "%s", msg)
	}
	if s.SourcePasswordHash != "" {
		if _, err := auth.ParseHash(s.SourcePasswordHash); err != nil {
			add("source_password_hash", "is not a valid hash (%v); generate one with skywave hash-password.", err)
		}
	}
	if s.SourceTimeout <= 0 {
		add("source_timeout", "must be greater than zero, but it is %s.", s.SourceTimeout.Std())
	}
	if s.BufferSize < minBufferSize || s.BufferSize > maxBufferSize {
		add("buffer_size", "must be between %d and %d bytes, but it is %d.", minBufferSize, maxBufferSize, s.BufferSize)
	}
	if s.BurstSize < 0 || s.BurstSize > s.BufferSize {
		add("burst_size", "must be between 0 and buffer_size (%d bytes), but it is %d.", s.BufferSize, s.BurstSize)
	}
	if s.MaxListeners < 0 || s.MaxListeners > maxListeners {
		add("max_listeners", "must be between 0 and %d, but it is %d.", maxListeners, s.MaxListeners)
	}
	if s.OnSourceConflict != ConflictReject && s.OnSourceConflict != ConflictReplace {
		add("on_source_conflict", "must be %s or %s, but it is %q.", ConflictReject, ConflictReplace, s.OnSourceConflict)
	}
	if s.ReconnectGrace < 0 || s.ReconnectGrace.Std() > maxReconnectGrace {
		add("reconnect_grace", "must be between 0s and %s, but it is %s.", maxReconnectGrace, s.ReconnectGrace.Std())
	}
	if s.IcyMetaint < minIcyMetaint || s.IcyMetaint > maxIcyMetaint {
		add("icy_metaint", "must be between %d and %d bytes, but it is %d.", minIcyMetaint, maxIcyMetaint, s.IcyMetaint)
	}
	if s.MetadataHistory < 0 || s.MetadataHistory > maxMetadataHistory {
		add("metadata_history", "must be between 0 and %d, but it is %d.", maxMetadataHistory, s.MetadataHistory)
	}
	if s.DriftWarningPPM < 1 || s.DriftWarningPPM > maxDriftWarningPPM {
		add("drift_warning_ppm", "must be between 1 and %d, but it is %d.", maxDriftWarningPPM, s.DriftWarningPPM)
	}
	if s.UnpacedSource != UnpacedThrottle && s.UnpacedSource != UnpacedRefuse {
		add("unpaced_source", "must be %s or %s, but it is %q.", UnpacedThrottle, UnpacedRefuse, s.UnpacedSource)
	}
	if s.UnpacedAllowance.Std() < minUnpacedAllowance || s.UnpacedAllowance.Std() > maxUnpacedAllowance {
		add("unpaced_allowance", "must be between %s and %s, but it is %s.", minUnpacedAllowance, maxUnpacedAllowance, s.UnpacedAllowance.Std())
	}
	if d := s.DejitterBuffer.Std(); d != 0 && (d < minDejitterBuffer || d > maxDejitterBuffer) {
		add("dejitter_buffer", "must be 0s, which turns it off, or between %s and %s, but it is %s.", minDejitterBuffer, maxDejitterBuffer, d)
	}
	segmentOK := true
	if d := s.HLSSegment.Std(); d < minHLSSegment || d > maxHLSSegment {
		add("hls_segment", "must be between %s and %s, but it is %s.", minHLSSegment, maxHLSSegment, d)
		segmentOK = false
	}
	if s.HLSWindow < minHLSWindow || s.HLSWindow > maxHLSWindow {
		add("hls_window", "must be between %d and %d segments, but it is %d.", minHLSWindow, maxHLSWindow, s.HLSWindow)
	}
	// A part is compared with hls_segment only once that is valid, so
	// that one mistake gives one problem.
	if d := s.HLSPart.Std(); d != 0 && (d < minHLSPart || (segmentOK && d > s.HLSSegment.Std())) {
		add("hls_part", "must be 0s, which turns low-latency HLS off, or between %s and hls_segment, %s, but it is %s.", minHLSPart, s.HLSSegment.Std(), d)
	}
	for _, l := range []struct {
		key  string
		list []string
	}{{"listener_allow_from", s.ListenerAllowFrom}, {"listener_deny_from", s.ListenerDenyFrom}} {
		for _, p := range l.list {
			if _, err := parsePrefix(p); err != nil {
				add(l.key, "contains %q, which is not an IP address or CIDR range: %v.", p, err)
			}
		}
	}
	if s.ListenerWebhookURL != "" {
		// The URL may carry a token, so it is not quoted.
		if u, err := url.Parse(s.ListenerWebhookURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.Fragment != "" {
			add("listener_webhook_url", "must be an absolute http or https URL with a host and without a user name or fragment.")
		}
	}
	return problems
}

// CheckMountPath returns why p is not a usable mount path, or an empty
// string if it is.
func CheckMountPath(p string) string {
	if len(p) > maxMountPathLen {
		return fmt.Sprintf("is longer than %d bytes", maxMountPathLen)
	}
	if !strings.HasPrefix(p, "/") || p == "/" {
		return "does not start with / followed by a name"
	}
	for _, c := range []byte(p) {
		if !isPathByte(c) {
			return "contains a character other than letters, digits, /, ., _, ~ and -"
		}
	}
	segments := strings.Split(p[1:], "/")
	for _, s := range segments {
		if s == "" || s == "." || s == ".." {
			return "contains an empty, . or .. segment"
		}
	}
	if slices.Contains(ReservedFirstSegments(), segments[0]) {
		return fmt.Sprintf("starts with /%s, which Skywave reserves for its own endpoints", segments[0])
	}
	for _, s := range segments[1:] {
		if slices.Contains(ReservedSubresources(), s) {
			return fmt.Sprintf("contains the segment %s, which Skywave reserves for the endpoints of each mount", s)
		}
	}
	return ""
}

// checkListenAddress returns why addr is not a usable host:port listen
// address, or an empty string if it is.
func checkListenAddress(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "is not in host:port form (write an IPv6 address in brackets, for example [2001:db8::1]:8000)"
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return "does not end in a port number between 1 and 65535"
	}
	if host != "" && net.ParseIP(host) == nil {
		if len(host) > 253 {
			return "has a host name longer than 253 characters"
		}
	}
	return ""
}

// isPathByte reports whether c may appear in a mount path.
func isPathByte(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	default:
		return strings.IndexByte("/._~-", c) >= 0
	}
}

// validateEventWebhook checks the [[event_webhook]] table called label.
func validateEventWebhook(label string, h EventWebhook) []Problem {
	var problems []Problem
	add := func(key, format string, args ...any) {
		problems = append(problems, Problem{Key: label + "." + key, Message: label + "." + key + " " + fmt.Sprintf(format, args...)})
	}
	if h.URL != "" {
		// The URL may carry a token, so it is not quoted.
		if u, err := url.Parse(h.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.Fragment != "" {
			add("url", "must be an absolute http or https URL with a host and without a user name or fragment.")
		}
	}
	names := observe.EventNames()
	for _, e := range h.Events {
		if !slices.Contains(names, e) {
			add("events", "contains %q, which is not an event; the events are %s.", e, strings.Join(names, ", "))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(h.Headers)) {
		switch {
		case !validHeaderName(name):
			add("headers", "contains the header name %q, which is not a valid HTTP header name.", name)
		case reservedHeaders[http.CanonicalHeaderKey(name)]:
			add("headers", "sets %s, which Skywave sets itself.", http.CanonicalHeaderKey(name))
		case strings.ContainsAny(h.Headers[name], "\r\n\x00"):
			add("headers", "gives the header %s a value with a line break or a NUL byte.", name)
		}
	}
	return problems
}

// reservedHeaders are the request headers an event webhook may not set.
var reservedHeaders = map[string]bool{
	"Host": true, "Content-Length": true, "Transfer-Encoding": true, "Connection": true, "Trailer": true, "Upgrade": true,
}

// validHeaderName reports whether s is an HTTP field name: one or more
// token characters, as RFC 9110 defines them.
func validHeaderName(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range []byte(s) {
		if !tokenChar(c) {
			return false
		}
	}
	return true
}

// tokenChar reports whether c may appear in an HTTP token.
func tokenChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0
}
