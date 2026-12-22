// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package config defines the Skywave configuration file: its schema, its
// defaults, and the loading and validation that turn a TOML document into
// a Config or a list of every problem found, each with its file, line,
// column and key.
package config

import (
	"fmt"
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

// NamedFile is a file that the configuration names.
type NamedFile struct {
	// Key says where the configuration names it, such as the
	// listener_users_file of mount /live.
	Key string
	// Setting is the name of the setting that names it, without the
	// table, such as listener_users_file.
	Setting string
	// Path is its name, absolute once the configuration was loaded.
	Path string
}

// Files returns the files that cfg names, the directories of
// server.state_dir and server.cache_dir left out, in the order of the
// configuration.
func (cfg *Config) Files() []NamedFile {
	var files []NamedFile
	cfg.eachName(func(key, setting string, p *string, dir bool) {
		if !dir && *p != "" {
			files = append(files, NamedFile{Key: key, Setting: setting, Path: *p})
		}
	})
	return files
}

// eachName calls fn with every file or directory name in cfg, empty ones
// included, saying where the configuration has it and whether it names
// a directory.
func (cfg *Config) eachName(fn func(key, setting string, p *string, dir bool)) {
	for i := range cfg.TLS.Certificates {
		fn(fmt.Sprintf("the certificate_file of [[tls.certificate]] %d", i+1), "certificate_file", &cfg.TLS.Certificates[i].CertificateFile, false)
		fn(fmt.Sprintf("the key_file of [[tls.certificate]] %d", i+1), "key_file", &cfg.TLS.Certificates[i].KeyFile, false)
	}
	fn("server.state_dir", "state_dir", &cfg.Server.StateDir, true)
	fn("server.cache_dir", "cache_dir", &cfg.Server.CacheDir, true)
	fn("mount_defaults.listener_users_file", "listener_users_file", &cfg.MountDefaults.ListenerUsersFile, false)
	fn("mount_defaults.listener_url_key_file", "listener_url_key_file", &cfg.MountDefaults.ListenerURLKeyFile, false)
	for i := range cfg.Mounts {
		m := &cfg.Mounts[i]
		of := func(key string) string { return "the " + key + " of mount " + m.Path }
		fn(of("fallback_file"), "fallback_file", &m.FallbackFile, false)
		fn(of("preroll_file"), "preroll_file", &m.PrerollFile, false)
		fn(of("postroll_file"), "postroll_file", &m.PostrollFile, false)
		for j := range m.MidrollFiles {
			fn(of("midroll_files"), "midroll_files", &m.MidrollFiles[j], false)
		}
		fn(of("listener_users_file"), "listener_users_file", &m.ListenerUsersFile, false)
		fn(of("listener_url_key_file"), "listener_url_key_file", &m.ListenerURLKeyFile, false)
		fn(of("relay_password_file"), "relay_password_file", &m.RelayPasswordFile, false)
		fn(of("srt_passphrase_file"), "srt_passphrase_file", &m.SRTPassphraseFile, false)
	}
}

// resolveFiles makes the file names in cfg that are relative absolute,
// relative to dir, which may itself be relative to the current directory.
func (cfg *Config) resolveFiles(dir string) {
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	cfg.eachName(func(_, _ string, p *string, _ bool) {
		if *p != "" && !filepath.IsAbs(*p) {
			*p = filepath.Join(dir, *p)
		}
	})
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
