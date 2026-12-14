// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package config defines the Skywave configuration file: its schema, its
// defaults, and the loading and validation that turn a TOML document into
// a Config or a list of every problem found, each with its file, line,
// column and key.
package config

import (
	"log/slog"
	"path/filepath"
	"time"
)

// Config is a complete, validated Skywave configuration.
type Config struct {
	// Server holds the network and connection settings.
	Server Server `toml:"server"`
	// TLS holds the certificates of TLS listeners.
	TLS TLS `toml:"tls"`
	// Log holds the logging settings.
	Log Log `toml:"log"`
	// Admin holds the credentials of the administration endpoints.
	Admin Admin `toml:"admin"`
	// MountDefaults holds the settings of every mount that a [[mount]]
	// table does not override, including mounts created when a source
	// connects to a path that no [[mount]] table lists.
	MountDefaults MountSettings `toml:"mount_defaults"`
	// Mounts lists the mounts whose settings differ from MountDefaults,
	// one [[mount]] table each.
	Mounts []Mount `toml:"mount"`
	// EventWebhooks lists the URLs told about events, one
	// [[event_webhook]] table each.
	EventWebhooks []EventWebhook `toml:"event_webhook"`
}

// EventWebhook is one [[event_webhook]] table.
type EventWebhook struct {
	// URL receives a POST request for each event.
	URL string `toml:"url" required:"true"`
	// Events names the events sent; empty sends every event.
	Events []string `toml:"events"`
	// Headers are added to every request.
	Headers map[string]string `toml:"headers"`
}

// Admin holds the [admin] table: the user name and password that the
// JSON API and the administration endpoints accept.
type Admin struct {
	// User is the administrator's user name.
	User string `toml:"user"`
	// PasswordHash is the argon2id hash of the administrator's password,
	// as printed by skywave hash-password. While it is empty, the
	// administration endpoints accept no administrator.
	PasswordHash string `toml:"password_hash"`
	// RequireTwoStep makes the administrator set up TOTP right after
	// signing in to the web admin with a password, before any other
	// page. It needs server.state_dir.
	RequireTwoStep bool `toml:"require_two_step"`
	// EditConfig lets the administrator change the configuration file in
	// the web admin.
	EditConfig bool `toml:"edit_config"`
}

// Enabled reports whether an administrator password is set.
func (a Admin) Enabled() bool { return a.PasswordHash != "" }

// Log holds the [log] table.
type Log struct {
	// Level is the least severe level written: debug, info, warn or
	// error.
	Level string `toml:"level"`
	// Format is the output format: text or json.
	Format string `toml:"format"`
}

// SlogLevel returns Level as a slog.Level. It must be called only on a
// validated configuration.
func (l Log) SlogLevel() slog.Level {
	level, _ := logLevel(l.Level)
	return level
}

// JSON reports whether the JSON log format is selected.
func (l Log) JSON() bool {
	return l.Format == "json"
}

// resolveFiles makes the file names in cfg that are relative absolute,
// relative to dir.
func (cfg *Config) resolveFiles(dir string) {
	abs := func(p *string) {
		if *p != "" && !filepath.IsAbs(*p) {
			*p = filepath.Join(dir, *p)
		}
	}
	for i := range cfg.TLS.Certificates {
		abs(&cfg.TLS.Certificates[i].CertificateFile)
		abs(&cfg.TLS.Certificates[i].KeyFile)
	}
	abs(&cfg.Server.StateDir)
	abs(&cfg.Server.CacheDir)
	abs(&cfg.MountDefaults.ListenerUsersFile)
	abs(&cfg.MountDefaults.ListenerURLKeyFile)
	for i := range cfg.Mounts {
		abs(&cfg.Mounts[i].FallbackFile)
		abs(&cfg.Mounts[i].PrerollFile)
		abs(&cfg.Mounts[i].PostrollFile)
		for j := range cfg.Mounts[i].MidrollFiles {
			abs(&cfg.Mounts[i].MidrollFiles[j])
		}
		abs(&cfg.Mounts[i].ListenerUsersFile)
		abs(&cfg.Mounts[i].ListenerURLKeyFile)
		abs(&cfg.Mounts[i].RelayPasswordFile)
		abs(&cfg.Mounts[i].SRTPassphraseFile)
	}
}

// Defaults returns the configuration used for every key a file leaves out.
func Defaults() Config {
	return Config{
		Server: Server{
			Listen:             []string{"0.0.0.0:8000", "[::]:8000"},
			ShutdownTimeout:    Duration(10 * time.Second),
			ReadHeaderTimeout:  Duration(10 * time.Second),
			RequestBodyTimeout: Duration(10 * time.Second),
			MaxHeaderBytes:     16384,

			ListenerWriteTimeout:     Duration(10 * time.Second),
			ListenerSendBuffer:       64 << 10,
			MaxListeners:             10000,
			MaxListenersPerAddress:   32,
			MaxConnectionsPerAddress: 64,
			MaxMounts:                100,
			MetricsFrom:              []string{"127.0.0.1", "::1"},
			ArtMaxBytes:              1 << 20,
			ArtTotalBytes:            64 << 20,
			CacheDir:                 "/var/cache/skywave",
		},
		Log: Log{
			Level:  "info",
			Format: "text",
		},
		Admin:         Admin{User: "admin"},
		MountDefaults: DefaultMountSettings(),
	}
}

// Duration is a length of time written in the configuration file as a
// string such as "10s", "1m30s" or "500ms".
type Duration time.Duration

// MarshalText formats the duration as time.Duration.String does.
func (d Duration) MarshalText() ([]byte, error) {
	return []byte(time.Duration(d).String()), nil
}

// Std returns d as a time.Duration.
func (d Duration) Std() time.Duration {
	return time.Duration(d)
}
