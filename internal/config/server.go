// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package config

import (
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"strings"
	"time"
)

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
	// AllowPrivateDestinations lets relays and event webhooks connect
	// to loopback, private, link-local, unique local, multicast and
	// unspecified addresses, which they are otherwise refused.
	AllowPrivateDestinations bool `toml:"allow_private_destinations"`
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
	// CacheDir is the directory where Skywave keeps the HLS segments of
	// mounts whose hls_rewind is on disk. It is made when the first
	// such mount is configured and emptied at each start and stop.
	CacheDir string `toml:"cache_dir"`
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
	// HTTP3 makes a TLS address also accept HTTP/3 over QUIC, on UDP at
	// the same address, and announce it to clients with Alt-Svc.
	HTTP3 bool `toml:"http3"`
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
	HTTP3          bool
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
