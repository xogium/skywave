// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package config defines the Skywave configuration file: its schema, its
// defaults, and the loading and validation that turn a TOML document into
// a Config or a list of every problem found, each with its file, line,
// column and key.
package config

import (
	"fmt"
	"time"
)

// Config is a complete, validated Skywave configuration.
type Config struct {
	// Server holds the network and connection settings.
	Server Server `toml:"server"`
}

// Server holds the [server] table.
type Server struct {
	// Listen is the list of TCP addresses, in host:port form, that
	// skywave serve accepts connections on.
	Listen []string `toml:"listen"`
	// ShutdownTimeout bounds how long shutdown waits for open
	// connections to finish before closing them.
	ShutdownTimeout Duration `toml:"shutdown_timeout"`
	// ReadHeaderTimeout bounds how long a client may take to send a
	// complete request head.
	ReadHeaderTimeout Duration `toml:"read_header_timeout"`
	// MaxHeaderBytes limits the size of a request head, in bytes.
	MaxHeaderBytes int `toml:"max_header_bytes"`
}

// Defaults returns the configuration used for every key a file leaves out.
func Defaults() Config {
	return Config{
		Server: Server{
			Listen:            []string{"0.0.0.0:8000"},
			ShutdownTimeout:   Duration(10 * time.Second),
			ReadHeaderTimeout: Duration(10 * time.Second),
			MaxHeaderBytes:    16384,
		},
	}
}

// Duration is a length of time written in the configuration file as a
// string such as "10s", "1m30s" or "500ms".
type Duration time.Duration

// UnmarshalText parses a duration string as accepted by time.ParseDuration.
func (d *Duration) UnmarshalText(text []byte) error {
	v, err := time.ParseDuration(string(text))
	if err != nil {
		return fmt.Errorf("%q is not a duration; write a number followed by a unit such as \"10s\" or \"500ms\"", text)
	}
	*d = Duration(v)
	return nil
}

// MarshalText formats the duration as time.Duration.String does.
func (d Duration) MarshalText() ([]byte, error) {
	return []byte(time.Duration(d).String()), nil
}

// Std returns d as a time.Duration.
func (d Duration) Std() time.Duration {
	return time.Duration(d)
}
