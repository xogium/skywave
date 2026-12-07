// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package config defines the Skywave configuration file: its schema, its
// defaults, and the loading and validation that turn a TOML document into
// a Config or a list of every problem found, each with its file, line,
// column and key.
package config

import (
	"log/slog"
	"time"
)

// Config is a complete, validated Skywave configuration.
type Config struct {
	// Server holds the network and connection settings.
	Server Server `toml:"server"`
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
}

// Mount holds one [[mount]] table: a path and its settings, which start
// from the [mount_defaults] table.
type Mount struct {
	// Path is the URL path of the mount, such as /live.
	Path string `toml:"path" required:"true"`
	// Fallback is the path of the mount whose stream this mount plays
	// while it has no source, or empty for none.
	Fallback string `toml:"fallback"`
	MountSettings
}

// MountSettings holds every setting of a mount except its path.
type MountSettings struct {
	// SourceUser is the user name a source must authenticate with.
	SourceUser string `toml:"source_user"`
	// SourcePasswordHash is the argon2id hash of the source password,
	// as printed by skywave hash-password. It is required in
	// [mount_defaults] and inherited from there by [[mount]] tables.
	SourcePasswordHash string `toml:"source_password_hash" required:"table"`
	// SourceTimeout is how long a source may send nothing before it is
	// considered gone.
	SourceTimeout Duration `toml:"source_timeout"`
	// BufferSize is the most stream data kept for listeners, in bytes.
	BufferSize int `toml:"buffer_size"`
	// BurstSize is how much buffered data a new listener receives at
	// once, in bytes.
	BurstSize int `toml:"burst_size"`
	// MaxListeners is the most listeners connected to this mount at
	// once; 0 leaves only the server-wide limit.
	MaxListeners int `toml:"max_listeners"`
	// OnSourceConflict says what happens when a source connects while
	// the mount already has one: ConflictReject or ConflictReplace.
	OnSourceConflict string `toml:"on_source_conflict"`
	// ReconnectGrace is how long the mount's listeners wait for a
	// source that disconnected to come back before the mount moves on.
	ReconnectGrace Duration `toml:"reconnect_grace"`
	// IcyMetaint is the number of stream bytes between two ICY metadata
	// blocks sent to listeners that ask for them.
	IcyMetaint int `toml:"icy_metaint"`
	// DriftWarningPPM is how far, in parts per million, a source's clock
	// may drift from real time before Skywave warns.
	DriftWarningPPM int `toml:"drift_warning_ppm"`
	// UnpacedSource says what happens to a source that sends audio more
	// than UnpacedAllowance ahead of real time: UnpacedThrottle or
	// UnpacedRefuse.
	UnpacedSource string `toml:"unpaced_source"`
	// UnpacedAllowance is how far ahead of real time a source may send
	// audio.
	UnpacedAllowance Duration `toml:"unpaced_allowance"`
}

// Values of MountSettings.UnpacedSource.
const (
	// UnpacedThrottle reads from the source at real-time pace.
	UnpacedThrottle = "throttle"
	// UnpacedRefuse disconnects the source.
	UnpacedRefuse = "refuse"
)

// Values of Mount.OnSourceConflict.
const (
	// ConflictReject refuses the new source and keeps the current one.
	ConflictReject = "reject"
	// ConflictReplace disconnects the current source in favor of the
	// new one.
	ConflictReplace = "replace"
)

// DefaultMountSettings returns the values used for every key the
// [mount_defaults] table leaves out. SourcePasswordHash is empty, since
// it is required.
func DefaultMountSettings() MountSettings {
	return MountSettings{
		SourceUser:    "source",
		SourceTimeout: Duration(10 * time.Second),
		BufferSize:    1 << 20,
		BurstSize:     64 << 10,

		OnSourceConflict: ConflictReject,
		ReconnectGrace:   Duration(3 * time.Second),
		IcyMetaint:       16000,
		DriftWarningPPM:  500,
		UnpacedSource:    UnpacedThrottle,
		UnpacedAllowance: Duration(10 * time.Second),
	}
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
	// ListenerWriteTimeout is how long a listener may take to accept
	// one write before it is disconnected.
	ListenerWriteTimeout Duration `toml:"listener_write_timeout"`
	// ListenerSendBuffer is the socket send buffer size for listener
	// connections, in bytes; 0 keeps the operating system's default.
	ListenerSendBuffer int `toml:"listener_send_buffer"`
	// MaxListeners is the most listeners connected at once, across
	// every mount.
	MaxListeners int `toml:"max_listeners"`
	// MaxMounts is the most mounts created on the fly that may exist at
	// once; 0 allows only the mounts listed in [[mount]] tables.
	MaxMounts int `toml:"max_mounts"`
}

// Defaults returns the configuration used for every key a file leaves out.
func Defaults() Config {
	return Config{
		Server: Server{
			Listen:            []string{"0.0.0.0:8000", "[::]:8000"},
			ShutdownTimeout:   Duration(10 * time.Second),
			ReadHeaderTimeout: Duration(10 * time.Second),
			MaxHeaderBytes:    16384,

			ListenerWriteTimeout: Duration(10 * time.Second),
			ListenerSendBuffer:   64 << 10,
			MaxListeners:         10000,
			MaxMounts:            100,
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
