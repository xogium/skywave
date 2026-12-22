// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package config

import (
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// withDefaultHash adds the required mount_defaults.source_password_hash
// to doc, after its last line so that positions in doc do not change. A
// doc that already has a [mount_defaults] table is returned as it is.
func withDefaultHash(doc string) string {
	if strings.Contains(doc, "[mount_defaults]") {
		return strings.Replace(doc, "[mount_defaults]\n", "[mount_defaults]\nsource_password_hash = \""+testHash+"\"\n", 1)
	}
	return doc + "\n[mount_defaults]\nsource_password_hash = \"" + testHash + "\"\n"
}

func TestParseValid(t *testing.T) {
	tests := []struct {
		name string
		doc  string
		want func(c *Config)
	}{
		{name: "only the required key gives defaults", doc: "", want: func(*Config) {}},
		{
			name: "mount defaults",
			doc:  "[mount_defaults]\nsource_user = \"dj\"\nbuffer_size = 131072\nmax_listeners = 20\n",
			want: func(c *Config) {
				c.MountDefaults.SourceUser, c.MountDefaults.BufferSize, c.MountDefaults.MaxListeners = "dj", 131072, 20
			},
		},
		{
			name: "every key set",
			doc: `[server]
listen = ["192.0.2.10:8000", "[2001:db8::1]:8443", ":9000", "stream.example.com:80"]
shutdown_timeout = "30s"
read_header_timeout = "2500ms"
max_header_bytes = 4096
listener_write_timeout = "3s"
listener_send_buffer = 0
max_listeners = 500

[log]
level = "debug"
format = "json"
`,
			want: func(c *Config) {
				c.Server.Listen = []string{"192.0.2.10:8000", "[2001:db8::1]:8443", ":9000", "stream.example.com:80"}
				c.Server.ShutdownTimeout = Duration(30 * time.Second)
				c.Server.ReadHeaderTimeout = Duration(2500 * time.Millisecond)
				c.Server.MaxHeaderBytes = 4096
				c.Server.ListenerWriteTimeout = Duration(3 * time.Second)
				c.Server.ListenerSendBuffer = 0
				c.Server.MaxListeners = 500
				c.Log.Level = "debug"
				c.Log.Format = "json"
			},
		},
		{
			name: "dotted keys",
			doc:  "server.shutdown_timeout = \"1m\"\n",
			want: func(c *Config) { c.Server.ShutdownTimeout = Duration(time.Minute) },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Parse("test.toml", []byte(withDefaultHash(tt.doc)))
			if err != nil {
				t.Fatalf("Parse returned an error: %v", err)
			}
			want := Defaults()
			want.MountDefaults.SourcePasswordHash = testHash
			tt.want(&want)
			if !reflect.DeepEqual(*got, want) {
				t.Errorf("Parse = %+v, want %+v", *got, want)
			}
		})
	}
}

func TestParseProblems(t *testing.T) {
	// The largest TOML integer fits an int only on 64-bit systems; on
	// 32-bit ones it is refused before the range check.
	outOfRange := "server.max_header_bytes must be between 1024 and 1048576 bytes, but it is 9223372036854775807."
	if strconv.IntSize == 32 {
		outOfRange = "server.max_header_bytes must be an integer, but 9223372036854775807 is out of range."
	}
	tests := []struct {
		name string
		doc  string
		want []Problem
	}{
		{
			name: "unknown keys are all reported",
			doc:  "[server]\nlistne = [\":8000\"]\nshutdown_timeout = \"5s\"\nmax_header_byte = 1\n",
			want: []Problem{
				{Line: 2, Column: 1, Key: "server.listne", Message: "server.listne is not a known configuration key."},
				{Line: 4, Column: 1, Key: "server.max_header_byte", Message: "server.max_header_byte is not a known configuration key."},
			},
		},
		{
			name: "unknown table",
			doc:  "[mounts]\nname = \"x\"\n",
			want: []Problem{{Line: 1, Column: 2, Key: "mounts", Message: "mounts is not a known configuration key."}},
		},
		{
			name: "keys of other tables",
			doc:  "[server]\nburst_size = 1\n[mount_defaults]\nfallback = \"/a\"\n[[mount]]\npath = \"/live\"\npublic_url = \"x\"\n",
			want: []Problem{
				{Line: 2, Column: 1, Key: "server.burst_size", Message: "server.burst_size is not a known configuration key; burst_size belongs in [mount_defaults] or [[mount]]."},
				{Line: 5, Column: 1, Key: "mount_defaults.fallback", Message: "mount_defaults.fallback is not a known configuration key; fallback belongs in [[mount]]."},
				{Line: 8, Column: 1, Key: "mount[1].public_url", Message: "mount[1].public_url is not a known configuration key; public_url belongs in [server]."},
			},
		},
		{
			name: "wrong type",
			doc:  "[server]\nmax_header_bytes = \"big\"\n",
			want: []Problem{{Line: 2, Column: 1, Key: "server.max_header_bytes", Message: "server.max_header_bytes must be an integer, but the file gives a string."}},
		},
		{
			name: "bad duration",
			doc:  "[server]\nshutdown_timeout = \"ten seconds\"\n",
			want: []Problem{{Line: 2, Column: 1, Key: "server.shutdown_timeout", Message: `server.shutdown_timeout must be a duration string such as "10s", but "ten seconds" is not a duration (write a number followed by a unit, such as "10s" or "500ms").`}},
		},
		{
			name: "byte order mark",
			doc:  "\uFEFF[server]\n",
			want: []Problem{{Line: 1, Column: 1, Message: "The file is not valid TOML: it begins with a byte order mark, an invisible character that some editors add; save it as UTF-8 without a byte order mark."}},
		},
		{
			name: "syntax error",
			doc:  "[server\n",
			want: []Problem{{Line: 1, Column: 8, Message: "The file is not valid TOML: expected ']' to close table name."}},
		},
		{
			name: "unknown keys, type errors and invalid values are reported together",
			doc:  "[server]\nlistne = 1\nmax_header_bytes = \"x\"\nlisten = [\":8000\", 5]\nshutdown_timeout = \"0s\"\n[server.extra]\na = 1\n[mounts]\n",
			want: []Problem{
				{Line: 2, Column: 1, Key: "server.listne", Message: "server.listne is not a known configuration key."},
				{Line: 3, Column: 1, Key: "server.max_header_bytes", Message: "server.max_header_bytes must be an integer, but the file gives a string."},
				{Line: 4, Column: 1, Key: "server.listen", Message: "server.listen must be a list of strings, but item 2 of the list is an integer."},
				{Line: 5, Column: 1, Key: "server.shutdown_timeout", Message: "server.shutdown_timeout must be greater than zero, but it is 0s."},
				{Line: 6, Column: 2, Key: "server.extra", Message: "server.extra is not a known configuration key."},
				{Line: 8, Column: 2, Key: "mounts", Message: "mounts is not a known configuration key."},
			},
		},
		{
			name: "table given as a value",
			doc:  "server = 5\n",
			want: []Problem{{Line: 1, Column: 1, Key: "server", Message: "server must be a table, but the file gives an integer."}},
		},
		{
			name: "array of tables in place of a table",
			doc:  "[[server]]\nlisten = [\":1\"]\n",
			want: []Problem{{Line: 1, Column: 3, Key: "server", Message: "server must be a table, but the file gives an array."}},
		},
		{
			name: "integer out of range",
			doc:  "[server]\nmax_header_bytes = 9223372036854775807\n",
			want: []Problem{{Line: 2, Column: 1, Key: "server.max_header_bytes", Message: outOfRange}},
		},
		{
			name: "every validation problem is reported with its position",
			doc: `[server]
listen = ["192.0.2.1", ":8000", ":8000", ":99999"]
shutdown_timeout = "-1s"
read_header_timeout = "0s"
max_header_bytes = 10
listener_write_timeout = "0s"
listener_send_buffer = 1000
max_listeners = 0
max_mounts = -1
`,
			want: []Problem{
				{Line: 2, Column: 1, Key: "server.listen", Message: `server.listen contains "192.0.2.1", which is not in host:port form (write an IPv6 address in brackets, for example [2001:db8::1]:8000).`},
				{Line: 2, Column: 1, Key: "server.listen", Message: `server.listen contains ":8000" more than once.`},
				{Line: 2, Column: 1, Key: "server.listen", Message: `server.listen contains ":99999", which does not end in a port number between 1 and 65535.`},
				{Line: 3, Column: 1, Key: "server.shutdown_timeout", Message: "server.shutdown_timeout must be greater than zero, but it is -1s."},
				{Line: 4, Column: 1, Key: "server.read_header_timeout", Message: "server.read_header_timeout must be at least 1s, but it is 0s."},
				{Line: 5, Column: 1, Key: "server.max_header_bytes", Message: "server.max_header_bytes must be between 1024 and 1048576 bytes, but it is 10."},
				{Line: 6, Column: 1, Key: "server.listener_write_timeout", Message: "server.listener_write_timeout must be greater than zero, but it is 0s."},
				{Line: 7, Column: 1, Key: "server.listener_send_buffer", Message: "server.listener_send_buffer must be 0 or between 4096 and 16777216 bytes, but it is 1000."},
				{Line: 8, Column: 1, Key: "server.max_listeners", Message: "server.max_listeners must be between 1 and 1048576, but it is 0."},
				{Line: 9, Column: 1, Key: "server.max_mounts", Message: "server.max_mounts must be between 0 and 65536, but it is -1."},
			},
		},
		{
			name: "log settings",
			doc:  "[log]\nlevel = \"verbose\"\nformat = \"xml\"\n",
			want: []Problem{
				{Line: 2, Column: 1, Key: "log.level", Message: `log.level must be one of debug, info, warn or error, but it is "verbose".`},
				{Line: 3, Column: 1, Key: "log.format", Message: `log.format must be text or json, but it is "xml".`},
			},
		},
		{
			name: "admin settings",
			doc:  "[admin]\nuser = \"a:b\"\npassword_hash = \"nope\"\n",
			want: []Problem{
				{Line: 2, Column: 1, Key: "admin.user", Message: "admin.user must not contain a colon or a line break, because HTTP Basic authentication cannot carry them."},
				{Line: 3, Column: 1, Key: "admin.password_hash", Message: "admin.password_hash is not a valid hash (not an argon2id hash in PHC format: expected six fields separated by $); generate one with skywave hash-password."},
			},
		},
		{
			name: "listener tables",
			doc: `[server]
listen = [":8000"]
proxy_protocol_from = ["192.0.2.0/33", "2001:db8::1%eth0"]
trusted_proxies = ["10.0.0.0/8", "proxy.example.com"]
trusted_origins = ["https://panel.example.com", "panel.example.com"]

[[server.listener]]
address = ":8000"

[[server.listener]]
address = "nowhere"
proxy_protocol = true

[[server.listener]]
proxy_protocol = "yes"
`,
			want: []Problem{
				{Line: 3, Column: 1, Key: "server.proxy_protocol_from", Message: `server.proxy_protocol_from contains "192.0.2.0/33", which is not an IP address or CIDR range: netip.ParsePrefix("192.0.2.0/33"): prefix length out of range.`},
				{Line: 3, Column: 1, Key: "server.proxy_protocol_from", Message: `server.proxy_protocol_from contains "2001:db8::1%eth0", which is not an IP address or CIDR range: an address with a zone cannot be matched.`},
				{Line: 4, Column: 1, Key: "server.trusted_proxies", Message: `server.trusted_proxies contains "proxy.example.com", which is not an IP address or CIDR range: ParseAddr("proxy.example.com"): unexpected character (at "proxy.example.com").`},
				{Line: 5, Column: 1, Key: "server.trusted_origins", Message: `server.trusted_origins contains "panel.example.com", which is not an origin such as "https://panel.example.com": invalid origin "panel.example.com": scheme is required.`},
				{Line: 8, Column: 1, Key: "server.listener[1].address", Message: `server.listener[1].address is ":8000", which server.listen or another [[server.listener]] table already names.`},
				{Line: 11, Column: 1, Key: "server.listener[2].address", Message: `server.listener[2].address is "nowhere", which is not in host:port form (write an IPv6 address in brackets, for example [2001:db8::1]:8000).`},
				{Line: 14, Column: 3, Key: "server.listener[3]", Message: "server.listener[3].address is required, but server.listener[3] does not set it."},
				{Line: 15, Column: 1, Key: "server.listener[3].proxy_protocol", Message: "server.listener[3].proxy_protocol must be a boolean, but the file gives a string."},
			},
		},
		{
			name: "TLS without certificates",
			doc:  "[server]\n[[server.listener]]\naddress = \":8443\"\ntls = true\n[[tls.certificate]]\ncertificate_file = \"a.crt\"\n",
			want: []Problem{
				{Line: 5, Column: 3, Key: "tls.certificate[1]", Message: "tls.certificate[1].key_file is required, but tls.certificate[1] does not set it."},
			},
		},
		{
			name: "TLS listener without any certificate table",
			doc:  "[server]\n[[server.listener]]\naddress = \":8443\"\ntls = true\n",
			want: []Problem{{Key: "tls", Message: "A [[server.listener]] table sets tls, so at least one [[tls.certificate]] table must name a certificate and key."}},
		},
		{
			name: "HTTP/2 without TLS",
			doc:  "[server]\nlisten = []\n[[server.listener]]\naddress = \":8443\"\nhttp2 = true\n",
			want: []Problem{{Line: 5, Column: 1, Key: "server.listener[1].http2", Message: "server.listener[1].http2 is set, but HTTP/2 is offered only over TLS, and server.listener[1] does not set tls."}},
		},
		{
			name: "HTTP/3 without TLS, behind a PROXY protocol proxy",
			doc:  "[server]\nlisten = []\nproxy_protocol_from = [\"192.0.2.1\"]\n[[server.listener]]\naddress = \":8443\"\nproxy_protocol = true\nhttp3 = true\n",
			want: []Problem{
				{Line: 7, Column: 1, Key: "server.listener[1].http3", Message: "server.listener[1].http3 is set, but HTTP/3 always uses TLS, and server.listener[1] does not set tls."},
				{Line: 7, Column: 1, Key: "server.listener[1].http3", Message: "server.listener[1].http3 is set, but HTTP/3 arrives over UDP, which a proxy sending PROXY headers does not forward, and server.listener[1] sets proxy_protocol."},
			},
		},
		{
			name: "SRT on the UDP port of an HTTP/3 address",
			doc:  "[server]\nlisten = []\n[[server.listener]]\naddress = \"0.0.0.0:8443\"\ntls = true\nhttp3 = true\n[[server.srt]]\naddress = \"0.0.0.0:8443\"\n[[tls.certificate]]\ncertificate_file = \"c.pem\"\nkey_file = \"k.pem\"\n",
			want: []Problem{{Line: 8, Column: 1, Key: "server.srt[1].address", Message: `server.srt[1].address is "0.0.0.0:8443", whose UDP port a [[server.listener]] table with http3 already uses.`}},
		},
		{
			name: "Shoutcast address with TLS or a bad mount path",
			doc:  "[server]\nlisten = []\n[[server.listener]]\naddress = \":8001\"\nshoutcast_mount = \"/admin\"\n[[server.listener]]\naddress = \":8002\"\ntls = true\nshoutcast_mount = \"/live\"\n[[tls.certificate]]\ncertificate_file = \"c.pem\"\nkey_file = \"k.pem\"\n",
			want: []Problem{
				{Line: 5, Column: 1, Key: "server.listener[1].shoutcast_mount", Message: `server.listener[1].shoutcast_mount is "/admin", which starts with /admin, which Skywave reserves for its own endpoints.`},
				{Line: 9, Column: 1, Key: "server.listener[2].shoutcast_mount", Message: "server.listener[2].shoutcast_mount is set, but Shoutcast sources do not use TLS, and server.listener[2] sets tls."},
			},
		},
		{
			name: "Shoutcast stream IDs out of range or used twice",
			doc:  "[[mount]]\npath = \"/a\"\nshoutcast_id = 2\n[[mount]]\npath = \"/b\"\nshoutcast_id = 2\n[[mount]]\npath = \"/c\"\nshoutcast_id = 70000\n",
			want: []Problem{
				{Line: 6, Column: 1, Key: "mount[2].shoutcast_id", Message: "mount[2].shoutcast_id is 2, which mount[1] already uses."},
				{Line: 9, Column: 1, Key: "mount[3].shoutcast_id", Message: "mount[3].shoutcast_id must be 0 or between 1 and 65535, but it is 70000."},
			},
		},
		{
			name: "SRT addresses",
			doc:  "[[server.srt]]\naddress = \"0.0.0.0:9000\"\n[[server.srt]]\naddress = \"0.0.0.0:9000\"\nlatency = \"10ms\"\n[[server.srt]]\naddress = \"nowhere\"\nlatency = \"9s\"\n",
			want: []Problem{
				{Line: 4, Column: 1, Key: "server.srt[2].address", Message: `server.srt[2].address is "0.0.0.0:9000", which another [[server.srt]] table already names.`},
				{Line: 5, Column: 1, Key: "server.srt[2].latency", Message: "server.srt[2].latency must be between 20ms and 8s, but it is 10ms."},
				{Line: 7, Column: 1, Key: "server.srt[3].address", Message: `server.srt[3].address is "nowhere", which is not in host:port form (write an IPv6 address in brackets, for example [2001:db8::1]:8000).`},
				{Line: 8, Column: 1, Key: "server.srt[3].latency", Message: "server.srt[3].latency must be between 20ms and 8s, but it is 9s."},
			},
		},
		{
			name: "SRT passphrase on a relay mount",
			doc:  "[[mount]]\npath = \"/a\"\nrelay_url = \"https://example.com/x\"\nsrt_passphrase_file = \"pp\"\n",
			want: []Problem{
				{Line: 4, Column: 1, Key: "mount[1].srt_passphrase_file", Message: "mount[1].srt_passphrase_file is set, but the mount has a relay_url, so it takes no SRT source."},
			},
		},
		{ //nolint:gosec // The password in mount[2].relay_url is the refused input.
			name: "relay keys",
			doc:  "[[mount]]\npath = \"/a\"\nrelay_url = \"ftp://example.com/x\"\n[[mount]]\npath = \"/b\"\nrelay_url = \"https://u:p@example.com/x\"\n[[mount]]\npath = \"/c\"\nrelay_url = \"https://example.com/x\"\nrelay_password_file = \"pw\"\n[[mount]]\npath = \"/d\"\nrelay_password_file = \"pw\"\n[[mount]]\npath = \"/e\"\nrelay_url = \"https://example.com/x\"\nshoutcast_id = 3\n",
			want: []Problem{
				{Line: 3, Column: 1, Key: "mount[1].relay_url", Message: "mount[1].relay_url must be an absolute http or https URL with a host and without a fragment."},
				{Line: 6, Column: 1, Key: "mount[2].relay_url", Message: "mount[2].relay_url holds a password; put the password in a file named by relay_password_file instead, so that it stays out of logs and status pages."},
				{Line: 10, Column: 1, Key: "mount[3].relay_password_file", Message: "mount[3].relay_password_file is set, but relay_url has no user name to send the password with, as in https://relay@example.com/live."},
				{Line: 13, Column: 1, Key: "mount[4].relay_password_file", Message: "mount[4].relay_password_file is set, but the mount has no relay_url to send the password to."},
				{Line: 17, Column: 1, Key: "mount[5].shoutcast_id", Message: "mount[5].shoutcast_id is set, but the mount has a relay_url, so it takes no Shoutcast source."},
			},
		},
		{
			name: "stream info keys",
			doc:  "[[mount]]\npath = \"/a\"\nstream_name = \"a\\r\\nSet-Cookie: x\"\nstream_url = \"example.com\"\nstream_public = \"maybe\"\nstream_bitrate = -1\nstream_genre = \"" + strings.Repeat("g", 513) + "\"\n[[mount]]\npath = \"/b\"\nstream_name = \"Example FM\"\nstream_url = \"https://example.com/\"\nstream_public = \"no\"\nstream_bitrate = 128\n",
			want: []Problem{
				{Line: 3, Column: 1, Key: "mount[1].stream_name", Message: "mount[1].stream_name holds a control character or text that is not UTF-8; it is sent to listeners in a response header, which must be one line."},
				{Line: 4, Column: 1, Key: "mount[1].stream_url", Message: "mount[1].stream_url is \"example.com\", which is not an absolute http or https URL."},
				{Line: 5, Column: 1, Key: "mount[1].stream_public", Message: "mount[1].stream_public is \"maybe\"; it must be \"yes\", \"no\", or empty to keep what the source declares."},
				{Line: 6, Column: 1, Key: "mount[1].stream_bitrate", Message: "mount[1].stream_bitrate is -1; it must be a bitrate in kbit/s from 1 to 100000, or 0 to keep what the source declares."},
				{Line: 7, Column: 1, Key: "mount[1].stream_genre", Message: "mount[1].stream_genre is 513 bytes long; it may be at most 512."},
			},
		},
		{
			name: "PROXY without proxies",
			doc:  "[server]\nlisten = []\n[[server.listener]]\naddress = \":8443\"\nproxy_protocol = true\n",
			want: []Problem{{Line: 1, Column: 2, Key: "server.proxy_protocol_from", Message: "server.proxy_protocol_from must name the proxies allowed to send PROXY headers, because a [[server.listener]] table sets proxy_protocol."}},
		},
		{
			name: "empty listen list",
			doc:  "server.listen = []\n",
			want: []Problem{{Line: 1, Column: 1, Key: "server.listen", Message: "server.listen and the [[server.listener]] tables must name at least one address to listen on."}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := Parse("test.toml", []byte(withDefaultHash(tt.doc)))
			if cfg != nil {
				t.Errorf("Parse returned a configuration along with problems: %+v", cfg)
			}
			var cerr *Error
			if !errors.As(err, &cerr) {
				t.Fatalf("Parse error = %v (%T), want *Error", err, err)
			}
			for i := range tt.want {
				tt.want[i].File = "test.toml"
			}
			if !reflect.DeepEqual(cerr.Problems, tt.want) {
				t.Errorf("problems:\n got %#v\nwant %#v", cerr.Problems, tt.want)
			}
		})
	}
}

func TestErrorFormatting(t *testing.T) {
	err := &Error{Problems: []Problem{
		{File: "a.toml", Line: 3, Column: 1, Key: "server.x", Message: "server.x is not a known configuration key."},
		{File: "a.toml", Message: "Something without a position."},
	}}
	want := "the configuration has 2 problems:\na.toml:3:1: server.x is not a known configuration key.\na.toml: Something without a position."
	if got := err.Error(); got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	one := &Error{Problems: err.Problems[:1]}
	if got := one.Error(); !strings.HasPrefix(got, "the configuration has 1 problem:\n") {
		t.Errorf("Error() = %q, want a singular summary", got)
	}
}

func TestEventWebhooks(t *testing.T) {
	doc := withDefaultHash(`[[event_webhook]]
url = "https://ntfy.example.com/radio"
events = ["source_ended", "fallback_started"]

[event_webhook.headers]
Title = "Skywave"
Priority = "high"

[[event_webhook]]
url = "http://192.0.2.5/hook"
headers = { Authorization = "Bearer abc" }
`)
	cfg, err := Parse("test.toml", []byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	want := []EventWebhook{
		{URL: "https://ntfy.example.com/radio", Events: []string{"source_ended", "fallback_started"},
			Headers: map[string]string{"Title": "Skywave", "Priority": "high"}},
		{URL: "http://192.0.2.5/hook", Headers: map[string]string{"Authorization": "Bearer abc"}},
	}
	if !reflect.DeepEqual(cfg.EventWebhooks, want) {
		t.Errorf("EventWebhooks = %+v, want %+v", cfg.EventWebhooks, want)
	}

	bad := withDefaultHash(`[[event_webhook]]
url = "ntfy.example.com/radio?token=secret"
events = ["source_left"]
headers = { "Bad Name" = "x", Host = "example.com", X-Line = "a\nb", X-Number = 3 }

[[event_webhook]]
events = []
`)
	_, err = Parse("test.toml", []byte(bad))
	var cerr *Error
	if !errors.As(err, &cerr) {
		t.Fatalf("Parse error = %v, want *Error", err)
	}
	var got []string
	for _, p := range cerr.Problems {
		got = append(got, p.Key+": "+p.Message)
	}
	wantProblems := []string{
		"event_webhook[1].url: event_webhook[1].url must be an absolute http or https URL with a host and without a user name or fragment.",
		`event_webhook[1].events: event_webhook[1].events contains "source_left", which is not an event; the events are source_connected, source_ended, source_drift, source_unpaced, source_silent, source_silence_ended, fallback_started, fallback_ended, reload_applied, reload_rejected, relay_failed, relay_recovered.`,
		`event_webhook[1].headers: event_webhook[1].headers must be a table of strings, but its key "X-Number" is an integer.`,
		"event_webhook[2]: event_webhook[2].url is required, but event_webhook[2] does not set it.",
	}
	if !reflect.DeepEqual(got, wantProblems) {
		t.Errorf("problems:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(wantProblems, "\n"))
	}
	for _, p := range cerr.Problems {
		if strings.Contains(p.Message, "secret") {
			t.Errorf("a problem quotes the URL's token: %s", p.Message)
		}
	}

	badHeaders := withDefaultHash(`[[event_webhook]]
url = "https://example.com/"
headers = { "Bad Name" = "x", host = "example.com", X-Line = "a\nb", authorization = "a", Authorization = "b" }
`)
	_, err = Parse("test.toml", []byte(badHeaders))
	if !errors.As(err, &cerr) {
		t.Fatalf("Parse error = %v, want *Error", err)
	}
	got = got[:0]
	for _, p := range cerr.Problems {
		got = append(got, p.Message)
	}
	wantProblems = []string{
		`event_webhook[1].headers contains the header name "Bad Name", which is not a valid HTTP header name.`,
		"event_webhook[1].headers gives the header X-Line a value with a line break or a NUL byte.",
		`event_webhook[1].headers contains both "Authorization" and "authorization", which are the same header, since the case of its letters does not count.`,
		"event_webhook[1].headers sets Host, which Skywave sets itself.",
	}
	if !reflect.DeepEqual(got, wantProblems) {
		t.Errorf("header problems:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(wantProblems, "\n"))
	}
}

func TestLoadResolvesListenerFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "skywave.toml")
	doc := `[mount_defaults]
source_password_hash = "` + testHash + `"
listener_users_file = "listeners"
listener_url_key_file = "url.key"

[[mount]]
path = "/a"

[[mount]]
path = "/b"
listener_users_file = "` + absolute("/etc/skywave/b-listeners") + `"
`
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(dir, "listeners")
	if got := cfg.MountDefaults.ListenerUsersFile; got != want {
		t.Errorf("mount_defaults.listener_users_file = %q, want %q", got, want)
	}
	if got := cfg.Mounts[0].ListenerUsersFile; got != want {
		t.Errorf("the inherited listener_users_file = %q, want %q", got, want)
	}
	if got := cfg.Mounts[1].ListenerUsersFile; got != absolute("/etc/skywave/b-listeners") {
		t.Errorf("an absolute listener_users_file became %q", got)
	}
	if got, want := cfg.Mounts[1].ListenerURLKeyFile, filepath.Join(dir, "url.key"); got != want {
		t.Errorf("the inherited listener_url_key_file = %q, want %q", got, want)
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()

	good := filepath.Join(dir, "good.toml")
	if err := os.WriteFile(good, []byte(withDefaultHash("[server]\nlisten = [\":8001\"]\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(good)
	if err != nil {
		t.Fatalf("Load(%s) returned an error: %v", good, err)
	}
	if want := []string{":8001"}; !reflect.DeepEqual(cfg.Server.Listen, want) {
		t.Errorf("Listen = %q, want %q", cfg.Server.Listen, want)
	}

	bad := filepath.Join(dir, "bad.toml")
	if err := os.WriteFile(bad, []byte("[server]\nbogus = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = Load(bad)
	var cerr *Error
	if !errors.As(err, &cerr) || cerr.Problems[0].File != bad {
		t.Errorf("Load(%s) error = %v, want an *Error naming the file", bad, err)
	}

	if _, err := Load(filepath.Join(dir, "missing.toml")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Load of a missing file returned %v, want an error wrapping os.ErrNotExist", err)
	}

	big := filepath.Join(dir, "big.toml")
	if err := os.WriteFile(big, make([]byte, MaxFileSize+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(big); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("Load of an oversized file returned %v, want a size error", err)
	}
}

func TestKeys(t *testing.T) {
	var got []string
	for _, k := range Keys() {
		line := k.Path + ": " + k.Type + " = " + k.Default
		if k.Required {
			line += " (required)"
		}
		if k.Inherits != "" {
			line += " (from " + k.Inherits + ")"
		}
		got = append(got, line)
	}
	want := []string{
		`server.listen: a list of strings = ["0.0.0.0:8000", "[::]:8000"]`,
		`server.shutdown_timeout: a duration string such as "10s" = "10s"`,
		`server.read_header_timeout: a duration string such as "10s" = "10s"`,
		`server.request_body_timeout: a duration string such as "10s" = "10s"`,
		"server.max_header_bytes: an integer = 16384",
		`server.listener_write_timeout: a duration string such as "10s" = "10s"`,
		"server.listener_send_buffer: an integer = 65536",
		"server.max_listeners: an integer = 10000",
		"server.max_listeners_per_address: an integer = 32",
		"server.max_connections_per_address: an integer = 64",
		"server.max_mounts: an integer = 100",
		"server.proxy_protocol_from: a list of strings = []",
		"server.trusted_proxies: a list of strings = []",
		"server.trusted_origins: a list of strings = []",
		`server.metrics_from: a list of strings = ["127.0.0.1", "::1"]`,
		`server.allow_private_destinations: a boolean = false`,
		`server.public_url: a string = ""`,
		"server.art_max_bytes: an integer = 1048576",
		"server.art_total_bytes: an integer = 67108864",
		"server.memory_limit: an integer = 0",
		`server.state_dir: a string = ""`,
		`server.cache_dir: a string = "/var/cache/skywave"`,
		"server.listener.address: a string =  (required)",
		"server.listener.proxy_protocol: a boolean = false",
		"server.listener.tls: a boolean = false",
		"server.listener.http2: a boolean = false",
		"server.listener.http3: a boolean = false",
		`server.listener.shoutcast_mount: a string = ""`,
		"server.srt.address: a string =  (required)",
		`server.srt.latency: a duration string such as "10s" = "120ms"`,
		"tls.certificate.certificate_file: a string =  (required)",
		"tls.certificate.key_file: a string =  (required)",
		`log.level: a string = "info"`,
		`log.format: a string = "text"`,
		`admin.user: a string = "admin"`,
		`admin.password_hash: a string = ""`,
		"admin.require_two_step: a boolean = false", "admin.edit_config: a boolean = false",
		`mount_defaults.source_user: a string = "source"`,
		"mount_defaults.source_password_hash: a string =  (required)",
		`mount_defaults.source_timeout: a duration string such as "10s" = "10s"`,
		"mount_defaults.buffer_size: an integer = 1048576",
		"mount_defaults.burst_size: an integer = 65536",
		"mount_defaults.max_listeners: an integer = 0",
		"mount_defaults.max_listener_duration: a duration string such as \"10s\" = \"0s\"",
		`mount_defaults.on_source_conflict: a string = "reject"`,
		`mount_defaults.reconnect_grace: a duration string such as "10s" = "3s"`,
		"mount_defaults.icy_metaint: an integer = 16000",
		"mount_defaults.metadata_history: an integer = 10",
		"mount_defaults.song_log: a duration string such as \"10s\" = \"6h0m0s\"",
		"mount_defaults.drift_warning_ppm: an integer = 500",
		`mount_defaults.silence_warning: a duration string such as "10s" = "30s"`,
		`mount_defaults.unpaced_source: a string = "throttle"`,
		`mount_defaults.unpaced_allowance: a duration string such as "10s" = "10s"`,
		`mount_defaults.dejitter_buffer: a duration string such as "10s" = "0s"`,
		`mount_defaults.hls: a boolean = true`,
		`mount_defaults.hls_segment: a duration string such as "10s" = "4s"`,
		`mount_defaults.hls_window: an integer = 10`,
		`mount_defaults.hls_part: a duration string such as "10s" = "1s"`,
		`mount_defaults.hls_rewind: a duration string such as "10s" = "0s"`,
		`mount_defaults.hls_rewind_storage: a string = "disk"`,
		"mount_defaults.listener_allow_from: a list of strings = []",
		"mount_defaults.listener_deny_from: a list of strings = []",
		`mount_defaults.listener_users_file: a string = ""`,
		`mount_defaults.listener_url_key_file: a string = ""`,
		`mount_defaults.listener_webhook_url: a string = ""`,
		`mount_defaults.public_page: a boolean = true`,
		`mount_defaults.public_songs: a boolean = true`,
		"mount.path: a string =  (required)",
		`mount.fallback: a string = ""`,
		`mount.fallback_file: a string = ""`,
		`mount.fallback_file_title: a string = ""`,
		`mount.preroll_file: a string = ""`,
		`mount.preroll_title: a string = ""`,
		"mount.preroll_repeat_after: a duration string such as \"10s\" = \"10m0s\"",
		`mount.midroll_files: a list of strings = []`,
		`mount.midroll_title: a string = ""`,
		`mount.midroll_interval: a duration string such as "10s" = "0s"`,
		`mount.postroll_file: a string = ""`,
		`mount.postroll_title: a string = ""`,
		"mount.shoutcast_id: an integer = 0",
		"mount.relay_url: a string = \"\"",
		"mount.relay_password_file: a string = \"\"",
		"mount.srt_passphrase_file: a string = \"\"",
		"mount.stream_name: a string = \"\"",
		"mount.stream_description: a string = \"\"",
		"mount.stream_genre: a string = \"\"",
		"mount.stream_url: a string = \"\"",
		"mount.stream_public: a string = \"\"",
		"mount.stream_bitrate: an integer = 0",
		"mount.source_user: a string =  (from mount_defaults.source_user)",
		"mount.source_password_hash: a string =  (from mount_defaults.source_password_hash)",
		`mount.source_timeout: a duration string such as "10s" =  (from mount_defaults.source_timeout)`,
		"mount.buffer_size: an integer =  (from mount_defaults.buffer_size)",
		"mount.burst_size: an integer =  (from mount_defaults.burst_size)",
		"mount.max_listeners: an integer =  (from mount_defaults.max_listeners)",
		"mount.max_listener_duration: a duration string such as \"10s\" =  (from mount_defaults.max_listener_duration)",
		"mount.on_source_conflict: a string =  (from mount_defaults.on_source_conflict)",
		`mount.reconnect_grace: a duration string such as "10s" =  (from mount_defaults.reconnect_grace)`,
		"mount.icy_metaint: an integer =  (from mount_defaults.icy_metaint)",
		"mount.metadata_history: an integer =  (from mount_defaults.metadata_history)",
		"mount.song_log: a duration string such as \"10s\" =  (from mount_defaults.song_log)",
		"mount.drift_warning_ppm: an integer =  (from mount_defaults.drift_warning_ppm)",
		`mount.silence_warning: a duration string such as "10s" =  (from mount_defaults.silence_warning)`,
		"mount.unpaced_source: a string =  (from mount_defaults.unpaced_source)",
		`mount.unpaced_allowance: a duration string such as "10s" =  (from mount_defaults.unpaced_allowance)`,
		`mount.dejitter_buffer: a duration string such as "10s" =  (from mount_defaults.dejitter_buffer)`,
		`mount.hls: a boolean =  (from mount_defaults.hls)`,
		`mount.hls_segment: a duration string such as "10s" =  (from mount_defaults.hls_segment)`,
		`mount.hls_window: an integer =  (from mount_defaults.hls_window)`,
		`mount.hls_part: a duration string such as "10s" =  (from mount_defaults.hls_part)`,
		`mount.hls_rewind: a duration string such as "10s" =  (from mount_defaults.hls_rewind)`,
		`mount.hls_rewind_storage: a string =  (from mount_defaults.hls_rewind_storage)`,
		"mount.listener_allow_from: a list of strings =  (from mount_defaults.listener_allow_from)",
		"mount.listener_deny_from: a list of strings =  (from mount_defaults.listener_deny_from)",
		"mount.listener_users_file: a string =  (from mount_defaults.listener_users_file)",
		"mount.listener_url_key_file: a string =  (from mount_defaults.listener_url_key_file)",
		"mount.listener_webhook_url: a string =  (from mount_defaults.listener_webhook_url)",
		"mount.public_page: a boolean =  (from mount_defaults.public_page)",
		"mount.public_songs: a boolean =  (from mount_defaults.public_songs)",
		"event_webhook.url: a string =  (required)",
		"event_webhook.events: a list of strings = []",
		"event_webhook.headers: a table of strings = {}",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Keys() =\n%q\nwant\n%q", got, want)
	}
}

func TestDefaultsAreValid(t *testing.T) {
	cfg := Defaults()
	cfg.MountDefaults.SourcePasswordHash = testHash
	if problems := validate(&cfg, nil); len(problems) > 0 {
		t.Errorf("Defaults() fails validation: %+v", problems)
	}
}

func TestLogSettings(t *testing.T) {
	for level, want := range map[string]slog.Level{"debug": slog.LevelDebug, "info": slog.LevelInfo, "warn": slog.LevelWarn, "error": slog.LevelError} {
		if got := (Log{Level: level}).SlogLevel(); got != want {
			t.Errorf("SlogLevel for %q = %v, want %v", level, got, want)
		}
	}
	if !(Log{Format: "json"}).JSON() || (Log{Format: "text"}).JSON() {
		t.Error("JSON() does not follow Format")
	}
}

// testHash is a valid argon2id hash with cheap parameters.
const testHash = "$argon2id$v=19$m=64,t=1,p=1$c2FsdHNhbHRzYWx0c2FsdA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

// otherHash is a second valid hash, to tell an overridden hash apart.
const otherHash = "$argon2id$v=19$m=64,t=1,p=1$c2FsdHNhbHRzYWx0c2FsdA$BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBA"

func TestParseMounts(t *testing.T) {
	doc := `[mount_defaults]
source_password_hash = "` + testHash + `"
buffer_size = 2097152

[[mount]]
path = "/live"

[[mount]]
path = "/radio/backup.ogg"
source_user = "dj"
source_password_hash = "` + otherHash + `"
source_timeout = "30s"
burst_size = 0
max_listeners = 50
max_listener_duration = "2h"
on_source_conflict = "replace"
reconnect_grace = "500ms"
metadata_history = 5
song_log = "90m"
drift_warning_ppm = 200
silence_warning = "45s"
unpaced_source = "refuse"
unpaced_allowance = "30s"
hls = false
hls_segment = "6s"
hls_window = 5
hls_rewind = "1h"
hls_rewind_storage = "memory"
public_songs = false
`
	cfg, err := Parse("test.toml", []byte(doc))
	if err != nil {
		t.Fatalf("Parse returned an error: %v", err)
	}
	defaults := DefaultMountSettings()
	defaults.SourcePasswordHash, defaults.BufferSize = testHash, 2097152
	if !reflect.DeepEqual(cfg.MountDefaults, defaults) {
		t.Errorf("MountDefaults = %+v, want %+v", cfg.MountDefaults, defaults)
	}
	// The first mount takes every setting from [mount_defaults]; the
	// second overrides all but buffer_size.
	first := Mount{Path: "/live", PrerollRepeatAfter: Duration(10 * time.Minute), MountSettings: defaults}
	second := Mount{Path: "/radio/backup.ogg", PrerollRepeatAfter: Duration(10 * time.Minute), MountSettings: MountSettings{SourceUser: "dj", SourcePasswordHash: otherHash,
		SourceTimeout: Duration(30 * time.Second), BufferSize: 2097152, BurstSize: 0, MaxListeners: 50, MaxListenerDuration: Duration(2 * time.Hour), OnSourceConflict: ConflictReplace, ReconnectGrace: Duration(500 * time.Millisecond), IcyMetaint: 16000, MetadataHistory: 5, SongLog: Duration(90 * time.Minute), DriftWarningPPM: 200, SilenceWarning: Duration(45 * time.Second),
		UnpacedSource: UnpacedRefuse, UnpacedAllowance: Duration(30 * time.Second), HLSSegment: Duration(6 * time.Second), HLSWindow: 5, HLSPart: Duration(time.Second), HLSRewind: Duration(time.Hour), HLSRewindStorage: StorageMemory, PublicPage: true}}
	if want := []Mount{first, second}; !reflect.DeepEqual(cfg.Mounts, want) {
		t.Errorf("Mounts = %+v, want %+v", cfg.Mounts, want)
	}
}

func TestDefaultHashRequired(t *testing.T) {
	for doc, want := range map[string]Problem{
		"": {File: "t.toml", Key: "mount_defaults",
			Message: "mount_defaults.source_password_hash is required, but the file does not set it."},
		"[server]\nlisten = [\":8000\"]\n\n[mount_defaults]\nsource_user = \"dj\"\n": {File: "t.toml", Line: 4, Column: 2, Key: "mount_defaults",
			Message: "mount_defaults.source_password_hash is required, but the file does not set it."},
	} {
		_, err := Parse("t.toml", []byte(doc))
		var cerr *Error
		if !errors.As(err, &cerr) || len(cerr.Problems) != 1 || cerr.Problems[0] != want {
			t.Errorf("Parse(%q) = %v, want the single problem %+v", doc, err, want)
		}
	}
}

// TestInvalidDefaultReportedOnce checks that a bad value in
// [mount_defaults] is reported there, and not again for every mount that
// inherits it.
func TestInvalidDefaultReportedOnce(t *testing.T) {
	doc := `[mount_defaults]
source_password_hash = "` + testHash + `"
buffer_size = 10

[[mount]]
path = "/a"

[[mount]]
path = "/b"
buffer_size = 65536
`
	_, err := Parse("test.toml", []byte(doc))
	var cerr *Error
	if !errors.As(err, &cerr) {
		t.Fatalf("Parse error = %v, want *Error", err)
	}
	want := []Problem{
		// burst_size keeps its default, which no longer fits.
		{File: "test.toml", Line: 1, Column: 2, Key: "mount_defaults.burst_size", Message: "mount_defaults.burst_size must be between 0 and buffer_size (10 bytes), but it is 65536."},
		{File: "test.toml", Line: 3, Column: 1, Key: "mount_defaults.buffer_size", Message: "mount_defaults.buffer_size must be between 65536 and 67108864 bytes, but it is 10."},
	}
	if !reflect.DeepEqual(cerr.Problems, want) {
		t.Errorf("problems:\n%s", diffProblems(cerr.Problems, want))
	}
}

func TestListenerAddressProblems(t *testing.T) {
	doc := `[mount_defaults]
source_password_hash = "` + testHash + `"
listener_allow_from = ["192.0.2.0/24", "example.com"]

[[mount]]
path = "/a"
listener_deny_from = ["2001:db8::/129"]
listener_webhook_url = "ftp://example.com/auth?token=secret"
`
	_, err := Parse("test.toml", []byte(doc))
	var cerr *Error
	if !errors.As(err, &cerr) {
		t.Fatalf("Parse error = %v, want *Error", err)
	}
	want := []Problem{
		{File: "test.toml", Line: 3, Column: 1, Key: "mount_defaults.listener_allow_from", Message: `mount_defaults.listener_allow_from contains "example.com", which is not an IP address or CIDR range: ParseAddr("example.com"): unexpected character (at "example.com").`},
		{File: "test.toml", Line: 7, Column: 1, Key: "mount[1].listener_deny_from", Message: `mount[1].listener_deny_from contains "2001:db8::/129", which is not an IP address or CIDR range: netip.ParsePrefix("2001:db8::/129"): prefix length out of range.`},
		{File: "test.toml", Line: 8, Column: 1, Key: "mount[1].listener_webhook_url", Message: "mount[1].listener_webhook_url must be an absolute http or https URL with a host and without a user name or fragment."},
	}
	if !reflect.DeepEqual(cerr.Problems, want) {
		t.Errorf("problems:\n%s", diffProblems(cerr.Problems, want))
	}
}

func TestParseMountProblems(t *testing.T) {
	doc := `[[mount]]
path = "/live"
source_password_hash = "` + testHash + `"

[[mount]]
path = "/live"
source_password_hash = "not a hash"
sourc_timeout = "1s"
buffer_size = "big"

[[mount]]
source_user = "a:b"
burst_size = 2000000

[[mount]]
path = "/admin/x"
source_password_hash = "` + testHash + `"
source_timeout = "0s"
buffer_size = 1024
on_source_conflict = "kick"
max_listeners = -1
reconnect_grace = "2h"
icy_metaint = 100
drift_warning_ppm = 0
silence_warning = "500ms"
unpaced_source = "drop"
unpaced_allowance = "500ms"
max_listener_duration = "500ms"
`
	_, err := Parse("test.toml", []byte(withDefaultHash(doc)))
	var cerr *Error
	if !errors.As(err, &cerr) {
		t.Fatalf("Parse error = %v, want *Error", err)
	}
	want := []Problem{
		{Line: 6, Column: 1, Key: "mount[2].path", Message: `mount[2].path is "/live", which mount[1] already uses.`},
		{Line: 7, Column: 1, Key: "mount[2].source_password_hash", Message: "mount[2].source_password_hash is not a valid hash (not an argon2id hash in PHC format: expected six fields separated by $); generate one with skywave hash-password."},
		{Line: 8, Column: 1, Key: "mount[2].sourc_timeout", Message: "mount[2].sourc_timeout is not a known configuration key."},
		{Line: 9, Column: 1, Key: "mount[2].buffer_size", Message: "mount[2].buffer_size must be an integer, but the file gives a string."},
		{Line: 11, Column: 3, Key: "mount[3]", Message: "mount[3].path is required, but mount[3] does not set it."},
		{Line: 12, Column: 1, Key: "mount[3].source_user", Message: "mount[3].source_user must not contain a colon or a line break, because HTTP Basic authentication cannot carry them."},
		{Line: 13, Column: 1, Key: "mount[3].burst_size", Message: "mount[3].burst_size must be between 0 and buffer_size (1048576 bytes), but it is 2000000."},
		// burst_size is not written in mount[4]; the value it inherits no
		// longer fits its smaller buffer, so the problem points at the
		// table header.
		{Line: 15, Column: 3, Key: "mount[4].burst_size", Message: "mount[4].burst_size must be between 0 and buffer_size (1024 bytes), but it is 65536."},
		{Line: 16, Column: 1, Key: "mount[4].path", Message: `mount[4].path is "/admin/x", which starts with /admin, which Skywave reserves for its own endpoints.`},
		{Line: 18, Column: 1, Key: "mount[4].source_timeout", Message: "mount[4].source_timeout must be greater than zero, but it is 0s."},
		{Line: 19, Column: 1, Key: "mount[4].buffer_size", Message: "mount[4].buffer_size must be between 65536 and 67108864 bytes, but it is 1024."},
		{Line: 20, Column: 1, Key: "mount[4].on_source_conflict", Message: `mount[4].on_source_conflict must be reject or replace, but it is "kick".`},
		{Line: 21, Column: 1, Key: "mount[4].max_listeners", Message: "mount[4].max_listeners must be between 0 and 1048576, but it is -1."},
		{Line: 22, Column: 1, Key: "mount[4].reconnect_grace", Message: "mount[4].reconnect_grace must be between 0s and 1h0m0s, but it is 2h0m0s."},
		{Line: 23, Column: 1, Key: "mount[4].icy_metaint", Message: "mount[4].icy_metaint must be between 1024 and 65536 bytes, but it is 100."},
		{Line: 24, Column: 1, Key: "mount[4].drift_warning_ppm", Message: "mount[4].drift_warning_ppm must be between 1 and 1000000, but it is 0."},
		{Line: 25, Column: 1, Key: "mount[4].silence_warning", Message: "mount[4].silence_warning must be 0s, which turns it off, or between 1s and 24h0m0s, but it is 500ms."},
		{Line: 26, Column: 1, Key: "mount[4].unpaced_source", Message: `mount[4].unpaced_source must be throttle or refuse, but it is "drop".`},
		{Line: 27, Column: 1, Key: "mount[4].unpaced_allowance", Message: "mount[4].unpaced_allowance must be between 1s and 1h0m0s, but it is 500ms."},
		{Line: 28, Column: 1, Key: "mount[4].max_listener_duration", Message: "mount[4].max_listener_duration must be 0s, which sets no limit, or between 1s and 8760h0m0s, but it is 500ms."},
	}
	for i := range want {
		want[i].File = "test.toml"
	}
	if !reflect.DeepEqual(cerr.Problems, want) {
		t.Errorf("problems:\n%s", diffProblems(cerr.Problems, want))
	}
}

// TestInheritedPartRechecked checks that an hls_part a mount inherits
// is checked against the mount's own hls_segment, so that no mount
// advertises parts longer than its segments.
func TestInheritedPartRechecked(t *testing.T) {
	doc := `[mount_defaults]
hls_part = "3s"

[[mount]]
path = "/live"
hls_segment = "2s"

[[mount]]
path = "/other"
`
	_, err := Parse("test.toml", []byte(withDefaultHash(doc)))
	var cerr *Error
	if !errors.As(err, &cerr) {
		t.Fatalf("Parse error = %v, want *Error", err)
	}
	want := []Problem{
		{File: "test.toml", Line: 5, Column: 3, Key: "mount[1].hls_part", Message: "mount[1].hls_part must be 0s, which turns low-latency HLS off, or between 200ms and hls_segment, 2s, but it is 3s."},
	}
	if !reflect.DeepEqual(cerr.Problems, want) {
		t.Errorf("problems:\n%s", diffProblems(cerr.Problems, want))
	}
}

func diffProblems(got, want []Problem) string {
	var b strings.Builder
	for i := range max(len(got), len(want)) {
		var g, w Problem
		if i < len(got) {
			g = got[i]
		}
		if i < len(want) {
			w = want[i]
		}
		if g != w {
			fmt.Fprintf(&b, "%d:\n got %#v\nwant %#v\n", i, g, w)
		}
	}
	return b.String()
}

func TestMountPathRules(t *testing.T) {
	for path, ok := range map[string]bool{
		"/live": true, "/a/b-c_d.e~f": true, "/status.xsl": true,
		"": false, "live": false, "/": false, "/a//b": false, "/a/": false, "/./a": false, "/a/..": false,
		"/a b": false, "/a%20": false, "/api": false, "/health/x": false, "/metrics": false, "/status-json.xsl": false,
		"/" + strings.Repeat("a", 256): false,
	} {
		if got := CheckMountPath(path) == ""; got != ok {
			t.Errorf("CheckMountPath(%q) accepted = %v, want %v (%s)", path, got, ok, CheckMountPath(path))
		}
	}
}

func TestMountWrongShapes(t *testing.T) {
	for doc, want := range map[string]string{
		"[mount]\npath = \"/x\"\n": "mount must be written as one or more [[mount]] tables, but the file gives a table.",
		"mount = [1]\n":            "mount[1] must be a table, but the file gives an integer.",
		"mount = 5\n":              "mount must be written as one or more [[mount]] tables, but the file gives an integer.",
	} {
		_, err := Parse("t.toml", []byte(withDefaultHash(doc)))
		var cerr *Error
		if !errors.As(err, &cerr) || len(cerr.Problems) != 1 || cerr.Problems[0].Message != want {
			t.Errorf("Parse(%q) = %v, want the single problem %q", doc, err, want)
		}
		if cerr != nil && cerr.Problems[0].Line != 1 {
			t.Errorf("Parse(%q) problem has no position: %+v", doc, cerr.Problems[0])
		}
	}
}

func TestParseFallbackProblems(t *testing.T) {
	doc := `[[mount]]
path = "/a"
fallback = "/b"

[[mount]]
path = "/b"
fallback = "/a"

[[mount]]
path = "/c"
fallback = "/c"

[[mount]]
path = "/d"
fallback = "/e"

[[mount]]
path = "/e"
fallback = "/f"

[[mount]]
path = "/f"
fallback = "/e"

[[mount]]
path = "/g"
fallback = "/admin/x"

[[mount]]
path = "/h"
fallback = "/made/on/the/fly"
`
	_, err := Parse("test.toml", []byte(withDefaultHash(doc)))
	var cerr *Error
	if !errors.As(err, &cerr) {
		t.Fatalf("Parse error = %v, want *Error", err)
	}
	var got []string
	for _, p := range cerr.Problems {
		got = append(got, p.Message)
	}
	want := []string{
		"mount[1].fallback makes a cycle: /a falls back to /b, which falls back to /a, so none of these mounts would ever reach a stream.",
		"mount[3].fallback names the mount's own path, \"/c\".",
		"mount[5].fallback makes a cycle: /e falls back to /f, which falls back to /e, so none of these mounts would ever reach a stream.",
		"mount[7].fallback is \"/admin/x\", which starts with /admin, which Skywave reserves for its own endpoints.",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("problems =\n%q\nwant\n%q", got, want)
	}

	cfg, err := Parse("test.toml", []byte(withDefaultHash("[[mount]]\npath = \"/live\"\nfallback = \"/autodj\"\n")))
	if err != nil {
		t.Fatalf("a fallback to a mount created on the fly was refused: %v", err)
	}
	if cfg.Mounts[0].Fallback != "/autodj" {
		t.Errorf("Fallback = %q, want /autodj", cfg.Mounts[0].Fallback)
	}
}

// absolute returns the slash-separated path as an absolute one of this
// system: on Windows, one without a drive is relative.
func absolute(path string) string {
	if runtime.GOOS == "windows" {
		return "C:" + path
	}
	return path
}

func TestAudioFiles(t *testing.T) {
	doc := withDefaultHash("[[mount]]\npath = \"/a\"\nfallback_file = \"x.mp3\"\nfallback_file_title = \"We'll be right back\"\npreroll_file = \"hello.mp3\"\npostroll_file = \"bye.mp3\"\nmidroll_files = [\"ad.mp3\", \"" + absolute("/srv/ad.mp3") + "\"]\nmidroll_interval = \"1m\"\npreroll_repeat_after = \"0s\"\n\n" +
		"[[mount]]\npath = \"/b\"\nfallback_file = \"" + absolute("/srv/x.mp3") + "\"\n")
	dir := t.TempDir()
	path := filepath.Join(dir, "skywave.toml")
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := cfg.Mounts[0].FallbackFile, filepath.Join(dir, "x.mp3"); got != want {
		t.Errorf("a relative fallback_file became %q, want %q", got, want)
	}
	if got, want := cfg.Mounts[0].PrerollFile, filepath.Join(dir, "hello.mp3"); got != want || cfg.Mounts[0].PrerollRepeatAfter != 0 {
		t.Errorf("a relative preroll_file became %q, played again after %s; want %q on every connection", got, cfg.Mounts[0].PrerollRepeatAfter.Std(), want)
	}
	if got, want := cfg.Mounts[0].PostrollFile, filepath.Join(dir, "bye.mp3"); got != want {
		t.Errorf("a relative postroll_file became %q, want %q", got, want)
	}
	if got, want := cfg.Mounts[0].MidrollFiles, []string{filepath.Join(dir, "ad.mp3"), absolute("/srv/ad.mp3")}; !slices.Equal(got, want) {
		t.Errorf("midroll_files became %q, want %q", got, want)
	}
	if got := cfg.Mounts[1].FallbackFile; got != absolute("/srv/x.mp3") {
		t.Errorf("an absolute fallback_file became %q", got)
	}

	for _, tt := range []struct{ keys, want string }{
		{`fallback_file_title = "x"`, "mount[1].fallback_file_title is set, but the mount has no fallback_file for it to be the title of."},
		{"fallback_file = \"x.mp3\"\nfallback_file_title = \"a\\nb\"", "mount[1].fallback_file_title holds a control character or text that is not UTF-8; a title is one line of text."},
		{"fallback_file = \"x.mp3\"\nfallback_file_title = \"" + strings.Repeat("x", 513) + "\"", "mount[1].fallback_file_title is 513 bytes long; it may be at most 512."},
		{`preroll_title = "x"`, "mount[1].preroll_title is set, but the mount has no preroll_file for it to be the title of."},
		{`postroll_title = "x"`, "mount[1].postroll_title is set, but the mount has no postroll_file for it to be the title of."},
		{`midroll_title = "x"`, "mount[1].midroll_title is set, but the mount has no midroll_files for it to be the title of."},
		{`midroll_files = [""]`, "mount[1].midroll_files holds an empty file name."},
		{"midroll_files = [" + strings.Repeat(`"x.mp3", `, 101) + "]", "mount[1].midroll_files names 101 files; it may name at most 100."},
		{`midroll_interval = "5m"`, "mount[1].midroll_interval is set, but the mount has no midroll_files to play."},
		{"midroll_files = [\"x.mp3\"]\nmidroll_interval = \"5s\"", "mount[1].midroll_interval must be 0s, which starts no file on its own, or between 1m0s and 24h0m0s, but it is 5s."},
		{`preroll_repeat_after = "25h"`, "mount[1].preroll_repeat_after must be between 0s, which plays the file on every connection, and 24h0m0s, but it is 25h0m0s."},
		{`preroll_repeat_after = "-1s"`, "mount[1].preroll_repeat_after must be between 0s, which plays the file on every connection, and 24h0m0s, but it is -1s."},
	} {
		_, err := Parse("test.toml", []byte(withDefaultHash("[[mount]]\npath = \"/a\"\n"+tt.keys+"\n")))
		var cerr *Error
		if !errors.As(err, &cerr) || len(cerr.Problems) != 1 || cerr.Problems[0].Message != tt.want {
			t.Errorf("with %.60s, Parse = %v, want %q", tt.keys, err, tt.want)
		}
	}
}

// TestReservedFirstSegments checks that no mount path, fallback or
// mount created on the fly may start with a name Skywave keeps for its
// own endpoints, and that skywave check says which name.
func TestReservedFirstSegments(t *testing.T) {
	for _, name := range ReservedFirstSegments() {
		for _, path := range []string{"/" + name, "/" + name + "/live"} {
			want := "starts with /" + name + ", which Skywave reserves for its own endpoints"
			if got := CheckMountPath(path); got != want {
				t.Errorf("CheckMountPath(%q) = %q, want %q", path, got, want)
			}
		}
		doc := withDefaultHash(fmt.Sprintf("[[mount]]\npath = \"/%s/live\"\n\n[[mount]]\npath = \"/live\"\nfallback = \"/%s\"\n", name, name))
		_, err := Parse("t.toml", []byte(doc))
		var cerr *Error
		if !errors.As(err, &cerr) || len(cerr.Problems) != 2 ||
			cerr.Problems[0].Message != fmt.Sprintf("mount[1].path is \"/%s/live\", which starts with /%s, which Skywave reserves for its own endpoints.", name, name) ||
			cerr.Problems[1].Message != fmt.Sprintf("mount[2].fallback is \"/%s\", which starts with /%s, which Skywave reserves for its own endpoints.", name, name) {
			t.Errorf("a mount and a fallback under /%s gave %v", name, err)
		}
	}
}

// TestReservedSubresources checks that no segment after the first of a
// mount path, fallback or mount created on the fly may be the name of
// an endpoint each mount has, and that skywave check says which one.
func TestReservedSubresources(t *testing.T) {
	for _, name := range ReservedSubresources() {
		want := "contains the segment " + name + ", which Skywave reserves for the endpoints of each mount"
		for _, path := range []string{"/live/" + name, "/a/" + name + "/b"} {
			if got := CheckMountPath(path); got != want {
				t.Errorf("CheckMountPath(%q) = %q, want %q", path, got, want)
			}
		}
		if got := CheckMountPath("/" + name); got != "" {
			t.Errorf("CheckMountPath(%q) = %q, but no mount comes before it", "/"+name, got)
		}
		doc := withDefaultHash(fmt.Sprintf("[[mount]]\npath = \"/live/%s\"\n\n[[mount]]\npath = \"/live\"\nfallback = \"/a/%s/b\"\n", name, name))
		_, err := Parse("t.toml", []byte(doc))
		var cerr *Error
		if !errors.As(err, &cerr) || len(cerr.Problems) != 2 ||
			cerr.Problems[0].Message != fmt.Sprintf("mount[1].path is \"/live/%s\", which %s.", name, want) ||
			cerr.Problems[1].Message != fmt.Sprintf("mount[2].fallback is \"/a/%s/b\", which %s.", name, want) {
			t.Errorf("a mount and a fallback containing %s gave %v", name, err)
		}
	}
}

func TestSongLog(t *testing.T) {
	for value, want := range map[string]string{
		"0s": "", "1m": "", "24h": "",
		"59s": "mount_defaults.song_log must be 0s, which turns it off, or between 1m0s and 24h0m0s, but it is 59s.",
		"25h": "mount_defaults.song_log must be 0s, which turns it off, or between 1m0s and 24h0m0s, but it is 25h0m0s.",
	} {
		_, err := Parse("t.toml", []byte(withDefaultHash(fmt.Sprintf("[mount_defaults]\nsong_log = %q\n", value))))
		var cerr *Error
		if want == "" && err != nil || want != "" && (!errors.As(err, &cerr) || len(cerr.Problems) != 1 || cerr.Problems[0].Message != want) {
			t.Errorf("song_log = %s gave %v, want %q", value, err, want)
		}
	}
}

func TestMetadataHistory(t *testing.T) {
	for value, want := range map[string]string{
		"0": "", "10": "", "100": "",
		"-1":  "mount_defaults.metadata_history must be between 0 and 100, but it is -1.",
		"101": "mount_defaults.metadata_history must be between 0 and 100, but it is 101.",
	} {
		doc := withDefaultHash("[mount_defaults]\nmetadata_history = " + value + "\n")
		_, err := Parse("t.toml", []byte(doc))
		var cerr *Error
		switch {
		case want == "" && err != nil:
			t.Errorf("metadata_history = %s: %v", value, err)
		case want != "" && (!errors.As(err, &cerr) || len(cerr.Problems) != 1 || cerr.Problems[0].Message != want):
			t.Errorf("metadata_history = %s gave %v, want %q", value, err, want)
		}
	}
}

func TestArtSettings(t *testing.T) {
	for doc, want := range map[string]string{
		"": "",
		`public_url = "https://radio.example.com"`:           "",
		`public_url = "http://192.0.2.1:8000/radio/"`:        "",
		`public_url = "radio.example.com"`:                   `server.public_url must be an absolute http or https URL of at most 512 bytes, with a host and without a user name, query or fragment, but it is "radio.example.com".`,
		`public_url = "ftp://radio.example.com"`:             `server.public_url must be an absolute http or https URL of at most 512 bytes, with a host and without a user name, query or fragment, but it is "ftp://radio.example.com".`,
		`public_url = "https://radio.example.com/?a=1"`:      `server.public_url must be an absolute http or https URL of at most 512 bytes, with a host and without a user name, query or fragment, but it is "https://radio.example.com/?a=1".`,
		`public_url = "https://radio.example.com/#top"`:      `server.public_url must be an absolute http or https URL of at most 512 bytes, with a host and without a user name, query or fragment, but it is "https://radio.example.com/#top".`,
		`public_url = "https://user@radio.example.com"`:      `server.public_url must be an absolute http or https URL of at most 512 bytes, with a host and without a user name, query or fragment, but it is "https://user@radio.example.com".`,
		"art_max_bytes = 8388608\nart_total_bytes = 8388608": "",
		"art_max_bytes = 0":                                  "server.art_max_bytes must be between 1 and 8388608 bytes, but it is 0.",
		"art_max_bytes = 8388609\nart_total_bytes = 8388609": "server.art_max_bytes must be between 1 and 8388608 bytes, but it is 8388609.",
		"art_total_bytes = 1000":                             fmt.Sprintf("server.art_total_bytes must be between server.art_max_bytes (1048576) and %d bytes, but it is 1000.", maxArtTotalBytes),
		fmt.Sprint("art_total_bytes = ", maxArtTotalBytes):   "",
		"memory_limit = 0":                                   "",
		"memory_limit = 67108864":                            "",
		"memory_limit = 67108863":                            "server.memory_limit must be 0 or at least 67108864 bytes, but it is 67108863.",
		"memory_limit = -1":                                  "server.memory_limit must be 0 or at least 67108864 bytes, but it is -1.",
	} {
		_, err := Parse("t.toml", []byte(withDefaultHash("[server]\n"+doc+"\n")))
		var cerr *Error
		switch {
		case want == "" && err != nil:
			t.Errorf("%s: %v", doc, err)
		case want != "" && (!errors.As(err, &cerr) || len(cerr.Problems) != 1 || cerr.Problems[0].Message != want):
			t.Errorf("%s gave %v, want %q", doc, err, want)
		}
	}
}

// TestArtTotalMaximum checks the largest server.art_total_bytes: 4 GiB,
// or the largest int where an int has 32 bits.
func TestArtTotalMaximum(t *testing.T) {
	want := int64(4 << 30)
	if strconv.IntSize == 32 {
		want = math.MaxInt32
	}
	if int64(maxArtTotalBytes) != want {
		t.Errorf("the largest server.art_total_bytes is %d on a %d-bit system, want %d", maxArtTotalBytes, strconv.IntSize, want)
	}
}

func TestDejitterBuffer(t *testing.T) {
	for value, want := range map[string]string{
		`"0s"`: "", `"100ms"`: "", `"2s"`: "", `"10s"`: "",
		`"50ms"`: "mount_defaults.dejitter_buffer must be 0s, which turns it off, or between 100ms and 10s, but it is 50ms.",
		`"11s"`:  "mount_defaults.dejitter_buffer must be 0s, which turns it off, or between 100ms and 10s, but it is 11s.",
		`"-1s"`:  "mount_defaults.dejitter_buffer must be 0s, which turns it off, or between 100ms and 10s, but it is -1s.",
	} {
		doc := withDefaultHash("[mount_defaults]\ndejitter_buffer = " + value + "\n")
		_, err := Parse("t.toml", []byte(doc))
		var cerr *Error
		switch {
		case want == "" && err != nil:
			t.Errorf("dejitter_buffer = %s: %v", value, err)
		case want != "" && (!errors.As(err, &cerr) || len(cerr.Problems) != 1 || cerr.Problems[0].Message != want):
			t.Errorf("dejitter_buffer = %s gave %v, want %q", value, err, want)
		}
	}
}

func TestHLSRanges(t *testing.T) {
	for line, want := range map[string]string{
		`hls_segment = "1s"`:                      "",
		`hls_segment = "30s"`:                     "",
		`hls_segment = "2.5s"`:                    "",
		`hls_segment = "900ms"`:                   "mount_defaults.hls_segment must be between 1s and 30s, but it is 900ms.",
		`hls_segment = "31s"`:                     "mount_defaults.hls_segment must be between 1s and 30s, but it is 31s.",
		`hls_window = 3`:                          "",
		`hls_window = 60`:                         "",
		`hls_window = 2`:                          "mount_defaults.hls_window must be between 3 and 60 segments, but it is 2.",
		`hls_window = 61`:                         "mount_defaults.hls_window must be between 3 and 60 segments, but it is 61.",
		`hls = false`:                             "",
		`hls_part = "0s"`:                         "",
		`hls_part = "200ms"`:                      "",
		`hls_part = "4s"`:                         "",
		`hls_part = "199ms"`:                      "mount_defaults.hls_part must be 0s, which turns low-latency HLS off, or between 200ms and hls_segment, 4s, but it is 199ms.",
		`hls_part = "5s"`:                         "mount_defaults.hls_part must be 0s, which turns low-latency HLS off, or between 200ms and hls_segment, 4s, but it is 5s.",
		"hls_segment = \"2s\"\nhls_part = \"3s\"": "mount_defaults.hls_part must be 0s, which turns low-latency HLS off, or between 200ms and hls_segment, 2s, but it is 3s.",
	} {
		_, err := Parse("t.toml", []byte(withDefaultHash("[mount_defaults]\n"+line+"\n")))
		var cerr *Error
		switch {
		case want == "" && err != nil:
			t.Errorf("%s: %v", line, err)
		case want != "" && (!errors.As(err, &cerr) || len(cerr.Problems) != 1 || cerr.Problems[0].Message != want):
			t.Errorf("%s gave %v, want %q", line, err, want)
		}
	}
}

func TestRewindSettings(t *testing.T) {
	const noDir = "server.cache_dir is empty, but a mount's hls_rewind is kept there; set it, or set hls_rewind_storage to memory."
	for doc, want := range map[string]string{
		"[mount_defaults]\nhls_rewind = \"1m\"\n":                                                              "",
		"[mount_defaults]\nhls_rewind = \"3h\"\n":                                                              "",
		"[mount_defaults]\nhls_rewind = \"59s\"\n":                                                             "mount_defaults.hls_rewind must be 0s, which turns it off, or between 1m0s and 3h0m0s, but it is 59s.",
		"[mount_defaults]\nhls_rewind = \"4h\"\n":                                                              "mount_defaults.hls_rewind must be 0s, which turns it off, or between 1m0s and 3h0m0s, but it is 4h0m0s.",
		"[mount_defaults]\nhls_rewind_storage = \"ram\"\n":                                                     "mount_defaults.hls_rewind_storage must be disk or memory, but it is \"ram\".",
		"[server]\ncache_dir = \"\"\n":                                                                         "",
		"[server]\ncache_dir = \"\"\n[mount_defaults]\nhls_rewind = \"1h\"\n":                                  noDir,
		"[server]\ncache_dir = \"\"\nmax_mounts = 0\n[mount_defaults]\nhls_rewind = \"1h\"\n":                  "",
		"[server]\ncache_dir = \"\"\nmax_mounts = 0\n[[mount]]\npath = \"/live\"\nhls_rewind = \"1h\"\n":       noDir,
		"[server]\ncache_dir = \"\"\n[mount_defaults]\nhls_rewind = \"1h\"\nhls_rewind_storage = \"memory\"\n": "",
		"[server]\ncache_dir = \"\"\n[mount_defaults]\nhls_rewind = \"1h\"\nhls = false\n":                     "",
	} {
		_, err := Parse("t.toml", []byte(withDefaultHash(doc)))
		var cerr *Error
		switch {
		case want == "" && err != nil:
			t.Errorf("%q: %v", doc, err)
		case want != "" && (!errors.As(err, &cerr) || len(cerr.Problems) != 1 || cerr.Problems[0].Message != want):
			t.Errorf("%q gave %v, want %q", doc, err, want)
		}
	}
}

func TestStateSettings(t *testing.T) {
	for doc, want := range map[string]string{
		"":                                   "",
		"[admin]\nrequire_two_step = true\n": "admin.require_two_step needs server.state_dir, the directory where TOTP secrets are kept, but server.state_dir is empty.",
		"[server]\nstate_dir = \"/var/lib/skywave\"\n[admin]\nrequire_two_step = true\n": "",
	} {
		_, err := Parse("t.toml", []byte(withDefaultHash(doc)))
		var cerr *Error
		switch {
		case want == "" && err != nil:
			t.Errorf("%q: %v", doc, err)
		case want != "" && (!errors.As(err, &cerr) || len(cerr.Problems) != 1 || cerr.Problems[0].Message != want):
			t.Errorf("%q gave %v, want %q", doc, err, want)
		}
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "skywave.toml")
	if err := os.WriteFile(path, []byte(withDefaultHash("[server]\nstate_dir = \"state\"\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "state"); cfg.Server.StateDir != want {
		t.Errorf("a relative server.state_dir became %q, want %q", cfg.Server.StateDir, want)
	}
}

func TestSilenceWarningBounds(t *testing.T) {
	for value, ok := range map[string]bool{
		"0s": true, "1s": true, "30s": true, "24h": true,
		"999ms": false, "24h0m1s": false, "-1s": false,
	} {
		_, err := Parse("t.toml", []byte(withDefaultHash("[mount_defaults]\nsilence_warning = \""+value+"\"\n")))
		if (err == nil) != ok {
			t.Errorf("silence_warning = %q: Parse error = %v, want valid %v", value, err, ok)
		}
	}
}

// TestFiles checks that Files lists every file a configuration names,
// resolved against its directory, and no directory.
func TestFiles(t *testing.T) {
	doc := `
[server]
state_dir = "state"
[[tls.certificate]]
certificate_file = "a.crt"
key_file = "` + absolute("/keys/a.key") + `"
[mount_defaults]
source_password_hash = "` + testHash + `"
listener_users_file = "users"
[[mount]]
path = "/live"
midroll_files = ["one.mp3", "two.mp3"]
relay_url = "http://relay@example.com/live"
relay_password_file = "relay"
`
	cfg, err := ParseFile(absolute("/etc/skywave/skywave.toml"), []byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	want := []NamedFile{
		{"the certificate_file of [[tls.certificate]] 1", "certificate_file", filepath.FromSlash(absolute("/etc/skywave/a.crt"))},
		{"the key_file of [[tls.certificate]] 1", "key_file", absolute("/keys/a.key")},
		{"mount_defaults.listener_users_file", "listener_users_file", filepath.FromSlash(absolute("/etc/skywave/users"))},
		{"the midroll_files of mount /live", "midroll_files", filepath.FromSlash(absolute("/etc/skywave/one.mp3"))},
		{"the midroll_files of mount /live", "midroll_files", filepath.FromSlash(absolute("/etc/skywave/two.mp3"))},
		{"the listener_users_file of mount /live", "listener_users_file", filepath.FromSlash(absolute("/etc/skywave/users"))},
		{"the relay_password_file of mount /live", "relay_password_file", filepath.FromSlash(absolute("/etc/skywave/relay"))},
	}
	if got := cfg.Files(); !slices.Equal(got, want) {
		t.Errorf("Files() =\n%v\nwant\n%v", got, want)
	}
	if cfg.Server.StateDir != filepath.FromSlash(absolute("/etc/skywave/state")) {
		t.Errorf("server.state_dir = %q, want it resolved", cfg.Server.StateDir)
	}
}

// TestListenAddressesThatCannotWork checks that addresses which cannot be
// listened on, whatever the machine, are reported, however they are
// written.
func TestListenAddressesThatCannotWork(t *testing.T) {
	for _, tt := range []struct{ server, want string }{
		{`listen = ["192.0.2.300:8000"]`, `server.listen contains "192.0.2.300:8000", which has a host that looks like an IPv4 address but is not one.`},
		{`listen = ["192.0.2. 1:8000"]`, `server.listen contains "192.0.2. 1:8000", which has a host that is neither an IP address nor a host name.`},
		{`listen = ["192.0.2.1:+80"]`, `server.listen contains "192.0.2.1:+80", which does not end in a port number between 1 and 65535.`},
		{`listen = ["[2001:db8::1]:80", "[2001:DB8:0::1]:080"]`, `server.listen contains both "[2001:db8::1]:80" and "[2001:DB8:0::1]:080", of which only one can be listened on.`},
		{`listen = [":80", "0.0.0.0:80"]`, `server.listen contains both ":80" and "0.0.0.0:80", of which only one can be listened on.`},
		{"listen = [\"[::]:80\"]\n[[server.listener]]\naddress = \":80\"", `server.listener[1].address is ":80", which cannot be listened on together with "[::]:80".`},
		{"listen = [\"Stream.example.com:80\"]\n[[server.listener]]\naddress = \"stream.example.com:80\"", `server.listener[1].address is "stream.example.com:80", which server.listen or another [[server.listener]] table already names.`},
		{`listen = ["stream.example.com:80", "my_host:80", "[fe80::1%en0]:80", "192.0.2.1:80", "0.0.0.0:80", "[::]:80", ":81"]`, ""},
	} {
		_, err := Parse("test.toml", []byte(withDefaultHash("[server]\n"+tt.server+"\n")))
		if tt.want == "" {
			if err != nil {
				t.Errorf("%s: %v", tt.server, err)
			}
			continue
		}
		var cerr *Error
		if !errors.As(err, &cerr) || len(cerr.Problems) != 1 || cerr.Problems[0].Message != tt.want {
			t.Errorf("%s: %v, want only the problem %s", tt.server, err, tt.want)
		}
	}
}
