// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package config

import (
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/xogium/skywave/internal/auth"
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
	// The addresses already named, by listenKey.
	seen := make(map[string]string, len(s.Listen)+len(s.Listeners))
	for _, addr := range s.Listen {
		if msg := checkListenAddress(addr); msg != "" {
			add("server.listen", "server.listen contains %q, which %s.", addr, msg)
			continue
		}
		if first, ok := named(seen, addr); ok {
			if first == addr {
				add("server.listen", "server.listen contains %q more than once.", addr)
			} else {
				add("server.listen", "server.listen contains both %q and %q, of which only one can be listened on.", first, addr)
			}
			continue
		}
		seen[listenKey(addr)] = addr
	}
	proxied, secure := false, false
	for i, l := range s.Listeners {
		secure = secure || l.TLS
		if l.HTTP2 && !l.TLS {
			k := fmt.Sprintf("server.listener[%d].http2", i+1)
			add(k, "%s is set, but HTTP/2 is offered only over TLS, and server.listener[%d] does not set tls.", k, i+1)
		}
		if l.HTTP3 {
			k := fmt.Sprintf("server.listener[%d].http3", i+1)
			if !l.TLS {
				add(k, "%s is set, but HTTP/3 always uses TLS, and server.listener[%d] does not set tls.", k, i+1)
			}
			if l.ProxyProtocol {
				add(k, "%s is set, but HTTP/3 arrives over UDP, which a proxy sending PROXY headers does not forward, and server.listener[%d] sets proxy_protocol.", k, i+1)
			}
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
		first, ok := named(seen, l.Address)
		switch {
		case !ok:
		case listenKey(first) != listenKey(l.Address):
			add(key, "%s is %q, which cannot be listened on together with %q.", key, l.Address, first)
		default:
			add(key, "%s is %q, which server.listen or another [[server.listener]] table already names.", key, l.Address)
		}
		seen[listenKey(l.Address)] = l.Address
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
		if udp[listenKey(t.Address)] {
			add(key, "%s is %q, which another [[server.srt]] table already names.", key, t.Address)
		}
		udp[listenKey(t.Address)] = true
		if slices.ContainsFunc(s.Listeners, func(l Listener) bool { return l.HTTP3 && listenKey(l.Address) == listenKey(t.Address) }) {
			add(key, "%s is %q, whose UDP port a [[server.listener]] table with http3 already uses.", key, t.Address)
		}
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

// minReadHeaderTimeout is the least server.read_header_timeout. A shorter
// one, such as "10ms" written for "10s", closes the connections of distant
// clients before their request has arrived, with nothing in the log.
const minReadHeaderTimeout = time.Second

// validateLimits checks s's timeouts, sizes and counts, its public URL,
// cover art and memory limits.
func validateLimits(s *Server, add addFunc) {
	if s.ShutdownTimeout <= 0 {
		add("server.shutdown_timeout", "server.shutdown_timeout must be greater than zero, but it is %s.", s.ShutdownTimeout.Std())
	}
	if s.ReadHeaderTimeout.Std() < minReadHeaderTimeout {
		add("server.read_header_timeout", "server.read_header_timeout must be at least %s, but it is %s.", minReadHeaderTimeout, s.ReadHeaderTimeout.Std())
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
	if cfg.NeedsCache() && s.CacheDir == "" {
		add("server.cache_dir", "server.cache_dir is empty, but a mount's hls_rewind is kept there; set it, or set hls_rewind_storage to %s.", StorageMemory)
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

// checkListenAddress returns why addr is not a usable host:port listen
// address, or an empty string if it is.
func checkListenAddress(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "is not in host:port form (write an IPv6 address in brackets, for example [2001:db8::1]:8000)"
	}
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || n < 1 {
		return "does not end in a port number between 1 and 65535"
	}
	if _, err := netip.ParseAddr(host); host == "" || err == nil {
		return ""
	}
	switch {
	case len(host) > 253:
		return "has a host name longer than 253 characters"
	case strings.Trim(host, "0123456789.") == "":
		return "has a host that looks like an IPv4 address but is not one"
	case strings.ContainsFunc(host, func(r rune) bool {
		return r < utf8.RuneSelf && r != '-' && r != '.' && r != '_' && (r < '0' || r > '9') && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z')
	}):
		return "has a host that is neither an IP address nor a host name"
	}
	return ""
}

// named returns the address of seen, a map by listenKey, that keeps addr
// from being listened on: the same one, or on the same port, one of the
// two that stand for every address of a family together with an empty
// host, which stands for both.
func named(seen map[string]string, addr string) (string, bool) {
	keys := []string{listenKey(addr)}
	if host, port, err := net.SplitHostPort(keys[0]); err == nil {
		switch host {
		case "":
			keys = append(keys, net.JoinHostPort("0.0.0.0", port), net.JoinHostPort("::", port))
		case "0.0.0.0", "::":
			keys = append(keys, net.JoinHostPort("", port))
		}
	}
	for _, k := range keys {
		if first, ok := seen[k]; ok {
			return first, true
		}
	}
	return "", false
}

// listenKey returns addr, a host:port address checkListenAddress accepts,
// in a form that is the same for each way to write the same address.
func listenKey(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		host = ip.String()
	}
	if n, err := strconv.ParseUint(port, 10, 16); err == nil {
		port = strconv.FormatUint(n, 10)
	}
	return net.JoinHostPort(strings.ToLower(host), port)
}
