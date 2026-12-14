// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package config

import (
	"net/netip"
	"slices"
	"time"
)

// Mount holds one [[mount]] table: a path and its settings, which start
// from the [mount_defaults] table.
type Mount struct {
	// Path is the URL path of the mount, such as /live.
	Path string `toml:"path" required:"true"`
	// Fallback is the path of the mount whose stream this mount plays
	// while it has no source, or empty for none.
	Fallback string `toml:"fallback"`
	// FallbackFile names an audio file the mount plays in a loop while
	// it has no source and no Fallback stream to play, or is empty for
	// none.
	FallbackFile string `toml:"fallback_file"`
	// FallbackFileTitle is the title listeners see while FallbackFile
	// plays, or empty for the one the file itself gives, if any.
	FallbackFileTitle string `toml:"fallback_file_title"`
	// PrerollFile names an audio file each listener hears on connecting,
	// before the stream, or is empty for none. PrerollTitle is the title
	// listeners see meanwhile, or empty for the one the file itself
	// gives, or else the stream's.
	PrerollFile  string `toml:"preroll_file"`
	PrerollTitle string `toml:"preroll_title"`
	// PrerollRepeatAfter is how long a listener who heard PrerollFile
	// must have been away to hear it again, or 0 to play it on every
	// connection.
	PrerollRepeatAfter Duration `toml:"preroll_repeat_after"`
	// MidrollFiles names the audio files that are put in the place of
	// the source's stream, for every listener, one at a time and in
	// turn. MidrollTitle is the title listeners receive meanwhile, or
	// empty for the one the file or the stream gives.
	MidrollFiles []string `toml:"midroll_files"`
	MidrollTitle string   `toml:"midroll_title"`
	// MidrollInterval is how much of the source's audio plays between
	// two files that start on their own; 0 starts none.
	MidrollInterval Duration `toml:"midroll_interval"`
	// PostrollFile names an audio file each listener hears after the
	// stream, once it ends or the listener's time is up, or is empty for
	// none. PostrollTitle is the title listeners receive meanwhile, or
	// empty for the one the file or the stream gives.
	PostrollFile  string `toml:"postroll_file"`
	PostrollTitle string `toml:"postroll_title"`
	// ShoutcastID is the stream ID that Shoutcast sources give, as
	// password:#N, to stream to this mount, or 0 for none.
	ShoutcastID int `toml:"shoutcast_id"`
	// RelayURL is the http or https URL of a stream on another server
	// that Skywave relays to this mount, or empty for none. A mount
	// with a relay takes no other sources.
	RelayURL string `toml:"relay_url"`
	// RelayPasswordFile names a file holding the password sent with
	// RelayURL's user name, or is empty for none.
	RelayPasswordFile string `toml:"relay_password_file"`
	// SRTPassphraseFile names a file holding the passphrase SRT sources
	// encrypt their stream to this mount with, or is empty when the
	// mount takes no SRT source.
	SRTPassphraseFile string `toml:"srt_passphrase_file"`
	// StreamName, StreamDescription, StreamGenre and StreamURL describe
	// the station to listeners in place of what its source declares, or
	// are empty to keep the source's.
	StreamName        string `toml:"stream_name"`
	StreamDescription string `toml:"stream_description"`
	StreamGenre       string `toml:"stream_genre"`
	StreamURL         string `toml:"stream_url"`
	// StreamPublic is PublicYes or PublicNo to say whether the station
	// asks to be listed in directories, or empty to keep what its source
	// declares.
	StreamPublic string `toml:"stream_public"`
	// StreamBitrate is the stream's bitrate in kbit/s told to listeners,
	// or 0 to keep what its source declares.
	StreamBitrate int `toml:"stream_bitrate"`
	MountSettings
}

// NewMount returns a mount without a path whose settings are s, with the
// defaults of the keys that only [[mount]] tables have.
func NewMount(s MountSettings) Mount {
	return Mount{MountSettings: s, PrerollRepeatAfter: Duration(10 * time.Minute)}
}

// The values of stream_public.
const (
	PublicYes = "yes"
	PublicNo  = "no"
)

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
	// MaxListenerDuration is how long one listener may stay connected;
	// 0 sets no limit.
	MaxListenerDuration Duration `toml:"max_listener_duration"`
	// OnSourceConflict says what happens when a source connects while
	// the mount already has one: ConflictReject or ConflictReplace.
	OnSourceConflict string `toml:"on_source_conflict"`
	// ReconnectGrace is how long the mount's listeners wait for a
	// source that disconnected to come back before the mount moves on.
	ReconnectGrace Duration `toml:"reconnect_grace"`
	// IcyMetaint is the number of stream bytes between two ICY metadata
	// blocks sent to listeners that ask for them.
	IcyMetaint int `toml:"icy_metaint"`
	// MetadataHistory is how many of the mount's latest distinct
	// metadata states /{mount}/metadata-history lists.
	MetadataHistory int `toml:"metadata_history"`
	// SongLog is how far back /{mount}/song-log lists the songs the
	// mount played, or 0 for no log.
	SongLog Duration `toml:"song_log"`
	// DriftWarningPPM is how far, in parts per million, a source's clock
	// may drift from real time before Skywave warns.
	DriftWarningPPM int `toml:"drift_warning_ppm"`
	// SilenceWarning is how much digital silence, in audio, a source may
	// send before Skywave warns, or 0 for no warning.
	SilenceWarning Duration `toml:"silence_warning"`
	// UnpacedSource says what happens to a source that sends audio more
	// than UnpacedAllowance ahead of real time: UnpacedThrottle or
	// UnpacedRefuse.
	UnpacedSource string `toml:"unpaced_source"`
	// UnpacedAllowance is how far ahead of real time a source may send
	// audio.
	UnpacedAllowance Duration `toml:"unpaced_allowance"`
	// DejitterBuffer is how much of a source's audio is held back and
	// released at an even pace, or 0 for none.
	DejitterBuffer Duration `toml:"dejitter_buffer"`
	// HLS turns HTTP Live Streaming on for the mount's stream, when its
	// format can be packaged for it.
	HLS bool `toml:"hls"`
	// HLSSegment is the longest an HLS segment may be.
	HLSSegment Duration `toml:"hls_segment"`
	// HLSWindow is how many segments an HLS media playlist lists.
	HLSWindow int `toml:"hls_window"`
	// HLSPart is the longest a low-latency HLS partial segment may be,
	// or 0 for no partial segments.
	HLSPart Duration `toml:"hls_part"`
	// HLSRewind is how far back the HLS rewind playlist goes, or 0 for
	// none.
	HLSRewind Duration `toml:"hls_rewind"`
	// HLSRewindStorage is where the segments that only the rewind needs
	// are kept: StorageDisk or StorageMemory.
	HLSRewindStorage string `toml:"hls_rewind_storage"`
	// ListenerAllowFrom lists the addresses and CIDR ranges listeners may
	// connect from; when it is empty, every address not denied may.
	ListenerAllowFrom []string `toml:"listener_allow_from"`
	// ListenerDenyFrom lists the addresses and CIDR ranges listeners may
	// not connect from, even when ListenerAllowFrom contains them.
	ListenerDenyFrom []string `toml:"listener_deny_from"`
	// ListenerUsersFile names a file of listener accounts, one
	// name:hash line each; when it is set, listeners must log in.
	ListenerUsersFile string `toml:"listener_users_file"`
	// ListenerURLKeyFile names a file holding the key that signs
	// listener URLs; when it is set, a signed URL lets a listener in.
	ListenerURLKeyFile string `toml:"listener_url_key_file"`
	// ListenerWebhookURL is asked, in the manner of Icecast's URL
	// authentication, whether each listener may play.
	ListenerWebhookURL string `toml:"listener_webhook_url"`
	// PublicPage lists the mount on the station index at / and gives it
	// a page at /{mount}/listen, while it is on air and its listeners
	// need no login, signed link or webhook.
	PublicPage bool `toml:"public_page"`
	// PublicSongs lists the songs of the mount's song log on that page.
	PublicSongs bool `toml:"public_songs"`
}

// NeedsListenerAuth reports whether s asks listeners for a login, a
// signed link or the webhook's approval, which a web page's audio
// player cannot give.
func (s MountSettings) NeedsListenerAuth() bool {
	return s.ListenerUsersFile != "" || s.ListenerURLKeyFile != "" || s.ListenerWebhookURL != ""
}

// ListenerPrefixes returns ListenerAllowFrom and ListenerDenyFrom as
// prefixes. It must be called only on validated settings.
func (s MountSettings) ListenerPrefixes() (allow, deny []netip.Prefix) {
	return prefixes(s.ListenerAllowFrom), prefixes(s.ListenerDenyFrom)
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

// The values of MountSettings.HLSRewindStorage.
const (
	StorageDisk   = "disk"
	StorageMemory = "memory"
)

// needsCache reports whether a mount with the settings s keeps HLS
// segments in server.cache_dir.
func (s *MountSettings) needsCache() bool {
	return s.HLS && s.HLSRewind > 0 && s.HLSRewindStorage == StorageDisk
}

// NeedsCache reports whether a mount of cfg, or one that may be created
// on the fly, keeps HLS segments in server.cache_dir.
func (cfg *Config) NeedsCache() bool {
	return cfg.Server.MaxMounts > 0 && cfg.MountDefaults.needsCache() ||
		slices.ContainsFunc(cfg.Mounts, func(m Mount) bool { return m.needsCache() })
}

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
		MetadataHistory:  10,
		SongLog:          Duration(6 * time.Hour),
		DriftWarningPPM:  500,
		SilenceWarning:   Duration(30 * time.Second),
		UnpacedSource:    UnpacedThrottle,
		UnpacedAllowance: Duration(10 * time.Second),
		HLS:              true,
		HLSSegment:       Duration(4 * time.Second),
		HLSWindow:        10,
		HLSPart:          Duration(time.Second),
		HLSRewindStorage: StorageDisk,
		PublicPage:       true,
		PublicSongs:      true,
	}
}
