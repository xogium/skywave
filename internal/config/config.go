// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package config defines the Skywave configuration file: its schema, its
// defaults, and the loading and validation that turn a TOML document into
// a Config or a list of every problem found, each with its file, line,
// column and key.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"path/filepath"
	"strings"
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

// Mount holds one [[mount]] table: a path and its settings, which start
// from the [mount_defaults] table.
type Mount struct {
	// Path is the URL path of the mount, such as /live.
	Path string `toml:"path" required:"true"`
	// Fallback is the path of the mount whose stream this mount plays
	// while it has no source, or empty for none.
	Fallback string `toml:"fallback"`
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
		DriftWarningPPM:  500,
		UnpacedSource:    UnpacedThrottle,
		UnpacedAllowance: Duration(10 * time.Second),
		HLS:              true,
		HLSSegment:       Duration(4 * time.Second),
		HLSWindow:        10,
		HLSPart:          Duration(time.Second),
		PublicPage:       true,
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
	// RequireTwoStep makes the administrator set up TOTP right after
	// signing in to the web admin with a password, before any other
	// page. It needs server.state_dir.
	RequireTwoStep bool `toml:"require_two_step"`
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
	// skywave serve accepts plain connections on.
	Listen []string `toml:"listen"`
	// ShutdownTimeout bounds how long shutdown waits for open
	// connections to finish before closing them.
	ShutdownTimeout Duration `toml:"shutdown_timeout"`
	// ReadHeaderTimeout bounds how long a client may take to send a
	// complete request head.
	ReadHeaderTimeout Duration `toml:"read_header_timeout"`
	// RequestBodyTimeout is how long the body of an administration or
	// metadata request may go without sending anything.
	RequestBodyTimeout Duration `toml:"request_body_timeout"`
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
	// MaxListenersPerAddress is the most listeners, and apart from them
	// the most metadata event streams, one address group may have at
	// once; 0 sets no such limit.
	MaxListenersPerAddress int `toml:"max_listeners_per_address"`
	// MaxConnectionsPerAddress is the most connections one address
	// group may have open at once, of every kind; 0 sets no such limit.
	MaxConnectionsPerAddress int `toml:"max_connections_per_address"`
	// MaxMounts is the most mounts created on the fly that may exist at
	// once; 0 allows only the mounts listed in [[mount]] tables.
	MaxMounts int `toml:"max_mounts"`
	// ProxyProtocolFrom lists the addresses and CIDR ranges of the
	// proxies allowed to connect to a listener with ProxyProtocol set.
	ProxyProtocolFrom []string `toml:"proxy_protocol_from"`
	// TrustedProxies lists the addresses and CIDR ranges of the HTTP
	// proxies whose X-Forwarded-For header is believed.
	TrustedProxies []string `toml:"trusted_proxies"`
	// TrustedOrigins lists the web origins, such as
	// "https://panel.example.com", whose pages may make a browser send
	// Skywave requests that change something.
	TrustedOrigins []string `toml:"trusted_origins"`
	// MetricsFrom lists the addresses and CIDR ranges that may read
	// /metrics.
	MetricsFrom []string `toml:"metrics_from"`
	// PublicURL is the absolute http or https URL listeners reach the
	// server at, which artwork_url puts before the path of stored cover
	// art; empty gives the path alone.
	PublicURL string `toml:"public_url"`
	// ArtMaxBytes is the most bytes one cover art image may take, and
	// ArtTotalBytes the most all stored images may take together.
	ArtMaxBytes   int `toml:"art_max_bytes"`
	ArtTotalBytes int `toml:"art_total_bytes"`
	// MemoryLimit is the Go runtime's soft memory limit in bytes, or 0 to
	// keep the one Skywave started with, from the GOMEMLIMIT environment
	// variable or none.
	MemoryLimit int `toml:"memory_limit"`
	// StateDir is the directory where Skywave keeps what it learns while
	// running and must remember across restarts, such as the web admin's
	// TOTP secrets, in a file named state.json. Empty keeps no state.
	StateDir string `toml:"state_dir"`
	// Listeners are the [[server.listener]] tables: addresses with
	// options of their own.
	Listeners []Listener `toml:"listener"`
	// SRT are the [[server.srt]] tables: UDP addresses that take SRT
	// sources.
	SRT []SRT `toml:"srt"`
}

// SRT is one [[server.srt]] table.
type SRT struct {
	// Address is the UDP address, in host:port form, to take SRT
	// sources on.
	Address string `toml:"address" required:"true"`
	// Latency is the receive latency: how long SRT holds each packet,
	// so that lost ones can be sent again in time. A source asking for
	// more gets what it asks.
	Latency Duration `toml:"latency"`
}

// DefaultSRTLatency is the latency of a [[server.srt]] table that sets
// none: SRT's own default.
const DefaultSRTLatency = 120 * time.Millisecond

// The limits of server.srt.latency.
const (
	MinSRTLatency = 20 * time.Millisecond
	MaxSRTLatency = 8 * time.Second
)

// Listener is one [[server.listener]] table.
type Listener struct {
	// Address is the TCP address, in host:port form, to accept
	// connections on.
	Address string `toml:"address" required:"true"`
	// ProxyProtocol makes every connection start with a PROXY
	// protocol header giving the client's address.
	ProxyProtocol bool `toml:"proxy_protocol"`
	// TLS makes the address accept TLS connections, with the
	// certificates of the [[tls.certificate]] tables.
	TLS bool `toml:"tls"`
	// HTTP2 makes a TLS address offer HTTP/2 to clients that ask for
	// it, besides HTTP/1.1.
	HTTP2 bool `toml:"http2"`
	// ShoutcastMount, when set, makes the address accept Shoutcast
	// sources instead of HTTP, streaming to this mount unless they give
	// a stream ID.
	ShoutcastMount string `toml:"shoutcast_mount"`
}

// Endpoint is one address skywave serve accepts connections on, from
// server.listen or a [[server.listener]] table.
type Endpoint struct {
	Address        string
	ProxyProtocol  bool
	TLS            bool
	HTTP2          bool
	ShoutcastMount string
}

// TLS holds the [tls] table.
type TLS struct {
	// Certificates are the [[tls.certificate]] tables, in order; the
	// first is presented to clients that ask for a name none matches.
	Certificates []Certificate `toml:"certificate"`
}

// Certificate is one [[tls.certificate]] table.
type Certificate struct {
	// CertificateFile is the PEM file holding the certificate and any
	// intermediate certificates, the certificate first.
	CertificateFile string `toml:"certificate_file" required:"true"`
	// KeyFile is the PEM file holding the certificate's private key.
	KeyFile string `toml:"key_file" required:"true"`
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
	abs(&cfg.MountDefaults.ListenerUsersFile)
	abs(&cfg.MountDefaults.ListenerURLKeyFile)
	for i := range cfg.Mounts {
		abs(&cfg.Mounts[i].ListenerUsersFile)
		abs(&cfg.Mounts[i].ListenerURLKeyFile)
		abs(&cfg.Mounts[i].RelayPasswordFile)
		abs(&cfg.Mounts[i].SRTPassphraseFile)
	}
}

// Endpoints returns the addresses of server.listen, then those of the
// [[server.listener]] tables, each with its options.
func (s Server) Endpoints() []Endpoint {
	eps := make([]Endpoint, 0, len(s.Listen)+len(s.Listeners))
	for _, a := range s.Listen {
		eps = append(eps, Endpoint{Address: a})
	}
	for _, l := range s.Listeners {
		eps = append(eps, Endpoint(l))
	}
	return eps
}

// ProxyPrefixes returns ProxyProtocolFrom as prefixes. It must be called
// only on a validated configuration.
func (s Server) ProxyPrefixes() []netip.Prefix {
	return prefixes(s.ProxyProtocolFrom)
}

// MetricsPrefixes returns MetricsFrom as prefixes. It must be called
// only on a validated configuration.
func (s Server) MetricsPrefixes() []netip.Prefix {
	return prefixes(s.MetricsFrom)
}

// CrossOrigin returns the protection that refuses requests a page of
// another site made a browser send, except from TrustedOrigins.
func (s Server) CrossOrigin() (*http.CrossOriginProtection, error) {
	c := http.NewCrossOriginProtection()
	for _, o := range s.TrustedOrigins {
		if err := c.AddTrustedOrigin(o); err != nil {
			return nil, fmt.Errorf("server.trusted_origins contains %q, which is not an origin such as \"https://panel.example.com\": %w", o, err)
		}
	}
	return c, nil
}

// TrustedPrefixes returns TrustedProxies as prefixes. It must be called
// only on a validated configuration.
func (s Server) TrustedPrefixes() []netip.Prefix {
	return prefixes(s.TrustedProxies)
}

// prefixes parses addresses and CIDR ranges, skipping any that are
// invalid; validation reports those.
func prefixes(list []string) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(list))
	for _, s := range list {
		if p, err := parsePrefix(s); err == nil {
			out = append(out, p)
		}
	}
	return out
}

// parsePrefix parses a CIDR range, or a single address as a range of
// one, with IPv4-mapped IPv6 addresses read as IPv4.
func parsePrefix(s string) (netip.Prefix, error) {
	if !strings.Contains(s, "/") {
		a, err := netip.ParseAddr(s)
		if err != nil {
			return netip.Prefix{}, err
		}
		if a.Zone() != "" {
			return netip.Prefix{}, errors.New("an address with a zone cannot be matched")
		}
		a = a.Unmap()
		return netip.PrefixFrom(a, a.BitLen()), nil
	}
	p, err := netip.ParsePrefix(s)
	if err != nil {
		return netip.Prefix{}, err
	}
	if p.Addr().Is4In6() {
		bits := p.Bits() - 96
		if bits < 0 {
			return netip.Prefix{}, errors.New("an IPv4-mapped range must be at least /96")
		}
		p = netip.PrefixFrom(p.Addr().Unmap(), bits)
	}
	return p.Masked(), nil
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
