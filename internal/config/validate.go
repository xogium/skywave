// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package config

import (
	"fmt"
	"log/slog"
	"net"
	"strconv"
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
	if _, ok := logLevel(cfg.Log.Level); !ok {
		add("log.level", "log.level must be one of debug, info, warn or error, but it is %q.", cfg.Log.Level)
	}
	if cfg.Log.Format != "text" && cfg.Log.Format != "json" {
		add("log.format", "log.format must be text or json, but it is %q.", cfg.Log.Format)
	}
	return problems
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
