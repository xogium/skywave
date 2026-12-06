// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package config

import (
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strconv"
	"strings"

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
)

// validate checks every key of cfg and returns all problems found. The
// problems carry keys but no file name or position.
func validate(cfg *Config) []Problem {
	var problems []Problem
	add := func(key, format string, args ...any) {
		problems = append(problems, Problem{Key: key, Message: fmt.Sprintf(format, args...)})
	}

	s := &cfg.Server
	if len(s.Listen) == 0 {
		add("server.listen", "server.listen must name at least one address to listen on.")
	}
	seen := make(map[string]bool, len(s.Listen))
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
	if s.ShutdownTimeout <= 0 {
		add("server.shutdown_timeout", "server.shutdown_timeout must be greater than zero, but it is %s.", s.ShutdownTimeout.Std())
	}
	if s.ReadHeaderTimeout <= 0 {
		add("server.read_header_timeout", "server.read_header_timeout must be greater than zero, but it is %s.", s.ReadHeaderTimeout.Std())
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
	if _, ok := logLevel(cfg.Log.Level); !ok {
		add("log.level", "log.level must be one of debug, info, warn or error, but it is %q.", cfg.Log.Level)
	}
	if cfg.Log.Format != "text" && cfg.Log.Format != "json" {
		add("log.format", "log.format must be text or json, but it is %q.", cfg.Log.Format)
	}
	problems = append(problems, validateMounts(cfg.Mounts)...)
	return problems
}

// Limits on mount values.
const (
	maxMountPathLen = 256
	minBufferSize   = 64 << 10
	maxBufferSize   = 64 << 20
	maxSourceUser   = 128
)

// reservedPaths are first path segments that Skywave keeps for its own
// endpoints, so no mount may use them.
func reservedPaths() []string {
	return []string{"admin", "api", "art", "health", "metrics", "status-json.xsl"}
}

// validateMounts checks every [[mount]] table.
func validateMounts(mounts []Mount) []Problem {
	var problems []Problem
	paths := make(map[string]int, len(mounts))
	for i, m := range mounts {
		label := fmt.Sprintf("mount[%d]", i+1)
		add := func(key, format string, args ...any) {
			problems = append(problems, Problem{Key: label + "." + key, Message: label + "." + key + " " + fmt.Sprintf(format, args...)})
		}
		if m.Path != "" {
			if msg := checkMountPath(m.Path); msg != "" {
				add("path", "is %q, which %s.", m.Path, msg)
			} else if first, dup := paths[m.Path]; dup {
				add("path", "is %q, which mount[%d] already uses.", m.Path, first)
			} else {
				paths[m.Path] = i + 1
			}
		}
		switch {
		case m.SourceUser == "":
			add("source_user", "must not be empty.")
		case len(m.SourceUser) > maxSourceUser:
			add("source_user", "must be at most %d bytes long.", maxSourceUser)
		case strings.ContainsAny(m.SourceUser, ":\r\n"):
			add("source_user", "must not contain a colon or a line break, because HTTP Basic authentication cannot carry them.")
		}
		if m.SourcePasswordHash != "" {
			if _, err := auth.ParseHash(m.SourcePasswordHash); err != nil {
				add("source_password_hash", "is not a valid hash (%v); generate one with skywave hash-password.", err)
			}
		}
		if m.SourceTimeout <= 0 {
			add("source_timeout", "must be greater than zero, but it is %s.", m.SourceTimeout.Std())
		}
		if m.BufferSize < minBufferSize || m.BufferSize > maxBufferSize {
			add("buffer_size", "must be between %d and %d bytes, but it is %d.", minBufferSize, maxBufferSize, m.BufferSize)
		}
		if m.BurstSize < 0 || m.BurstSize > m.BufferSize {
			add("burst_size", "must be between 0 and buffer_size (%d bytes), but it is %d.", m.BufferSize, m.BurstSize)
		}
		if m.MaxListeners < 0 || m.MaxListeners > maxListeners {
			add("max_listeners", "must be between 0 and %d, but it is %d.", maxListeners, m.MaxListeners)
		}
		if m.OnSourceConflict != ConflictReject && m.OnSourceConflict != ConflictReplace {
			add("on_source_conflict", "must be %s or %s, but it is %q.", ConflictReject, ConflictReplace, m.OnSourceConflict)
		}
	}
	return problems
}

// checkMountPath returns why p is not a usable mount path, or an empty
// string if it is.
func checkMountPath(p string) string {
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
	if slices.Contains(reservedPaths(), segments[0]) {
		return fmt.Sprintf("starts with /%s, which Skywave reserves for its own endpoints", segments[0])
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
