// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package icecastxml

import (
	"bytes"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pelletier/go-toml/v2"
	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/config"
)

// cheap hashes passwords with the lowest costs, deterministically, so
// that tests run fast; the hashes are still ones config accepts.
func cheap(password string) (string, error) {
	p := auth.Params{Memory: 8, Time: 1, Threads: 1, SaltLen: 16, KeyLen: 32}
	return auth.HashPassword([]byte(password), p, bytes.NewReader(bytes.Repeat([]byte{7}, 64)))
}

// convertFile converts the test file.
func convertFile(t *testing.T, prefix string) *Result {
	t.Helper()
	data, err := os.ReadFile("testdata/icecast.xml")
	if err != nil {
		t.Fatal(err)
	}
	res, err := Convert(data, Options{Name: "icecast.xml", Hash: cheap, FilePrefix: prefix})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// convertText converts doc, which must convert.
func convertText(t *testing.T, doc string) (*Result, *config.Config) {
	t.Helper()
	res, err := Convert([]byte(doc), Options{Hash: cheap})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Parse("out.toml", res.TOML)
	if err != nil {
		t.Fatalf("the output is not a valid configuration: %v\n%s", err, res.TOML)
	}
	return res, cfg
}

// warned reports whether a warning of res contains text.
func warned(res *Result, text string) bool {
	return slices.ContainsFunc(res.Warnings, func(w Warning) bool { return strings.Contains(w.Text, text) })
}

// verifies reports whether hash is the hash of password.
func verifies(t *testing.T, hash, password string) bool {
	t.Helper()
	h, err := auth.ParseHash(hash)
	if err != nil {
		t.Fatalf("parsing %q: %v", hash, err)
	}
	return h.Verify([]byte(password))
}

func TestConvert(t *testing.T) {
	res := convertFile(t, "skywave")
	out := string(res.TOML)
	cfg, err := config.Parse("out.toml", res.TOML)
	if err != nil {
		t.Fatalf("the output is not a valid configuration: %v\n%s", err, out)
	}
	if strings.Contains(out, "secret") {
		t.Errorf("the output holds a password in plain text:\n%s", out)
	}

	s := cfg.Server
	if s.MaxListeners != 500 || s.ReadHeaderTimeout.Std() != 15*time.Second {
		t.Errorf("max_listeners %d, read_header_timeout %v", s.MaxListeners, s.ReadHeaderTimeout.Std())
	}
	if want := []string{"0.0.0.0:8000", "[::]:8000"}; !slices.Equal(s.Listen, want) {
		t.Errorf("listen = %q, want %q", s.Listen, want)
	}
	want := []config.Listener{
		{Address: "0.0.0.0:8001", ShoutcastMount: "/live"},
		{Address: "[::]:8001", ShoutcastMount: "/live"},
		{Address: "192.0.2.10:8443", TLS: true},
	}
	if !slices.Equal(s.Listeners, want) {
		t.Errorf("listeners = %+v, want %+v", s.Listeners, want)
	}
	if len(cfg.TLS.Certificates) != 1 || cfg.TLS.Certificates[0].KeyFile != "/etc/icecast/bundle.pem" {
		t.Errorf("certificates = %+v", cfg.TLS.Certificates)
	}
	if cfg.Log.Level != "info" {
		t.Errorf("log level %q", cfg.Log.Level)
	}
	if cfg.Admin.User != "boss" || !verifies(t, cfg.Admin.PasswordHash, "admin-secret") {
		t.Errorf("admin = %+v", cfg.Admin)
	}

	d := cfg.MountDefaults
	if d.BufferSize != 524288 || d.BurstSize != 32768 || d.SourceTimeout.Std() != 20*time.Second || d.MaxListeners != 10 || d.MaxListenerDuration.Std() != 2*time.Hour {
		t.Errorf("mount_defaults = %+v", d)
	}
	// Mounts that sources create use the default mount's password.
	if !verifies(t, d.SourcePasswordHash, "dynamic-secret") {
		t.Error("mount_defaults does not take the default mount's password")
	}

	mounts := make(map[string]config.Mount)
	for _, m := range cfg.Mounts {
		mounts[m.Path] = m
	}
	live := mounts["/live"]
	if live.Fallback != "/autodj" || live.StreamName != `Example "Live" Radio` || live.StreamGenre != "Jazz" || live.StreamBitrate != 128 ||
		live.StreamPublic != config.PublicYes || live.SourceUser != "dj" || live.MaxListeners != 100 || live.IcyMetaint != 8192 {
		t.Errorf("/live = %+v", live)
	}
	if !verifies(t, live.SourcePasswordHash, "live-secret") {
		t.Error("/live does not take its own password")
	}
	// Listed mounts without a setting of their own keep the global one,
	// not the default mount's, as in Icecast.
	members := mounts["/members"]
	if members.MaxListeners != 0 || members.MaxListenerDuration != 0 || !verifies(t, members.SourcePasswordHash, "source-secret") {
		t.Errorf("/members keeps the default mount's settings: %+v", members)
	}
	if members.PublicPage || members.ListenerWebhookURL != "https://auth.example.com/listener?token=abc" {
		t.Errorf("/members = %+v", members)
	}
	if mounts["/club"].ListenerUsersFile != "listeners-club.users" {
		t.Errorf("/club users file %q", mounts["/club"].ListenerUsersFile)
	}
	relay := mounts["/news-relay"]
	if relay.RelayURL != "http://relayer@origin.example.net:8080/news" || relay.RelayPasswordFile != "skywave-relay-news-relay.password" {
		t.Errorf("relay = %+v", relay)
	}
	if want := []File{{Name: "skywave-relay-news-relay.password", Data: []byte("pull-secret\n")}}; len(res.Files) != 1 ||
		res.Files[0].Name != want[0].Name || !bytes.Equal(res.Files[0].Data, want[0].Data) {
		t.Errorf("files = %+v", res.Files)
	}

	passwords := 0
	for _, w := range res.Warnings {
		if w.Password {
			passwords++
		}
	}
	if passwords != 5 {
		t.Errorf("%d password warnings, want 5: %+v", passwords, res.Warnings)
	}
	for _, text := range []string{
		"<dump-file> was not translated", "<on-connect> was not translated",
		"<directory> was not translated", "<on-demand> was not translated", "<http-headers> was not translated",
		"set server.public_url", "listeners-club.users",
	} {
		if !warned(res, text) {
			t.Errorf("no warning says %q", text)
		}
		if !strings.Contains(strings.Join(strings.Fields(strings.ReplaceAll(out, "#", "")), " "), text) {
			t.Errorf("no comment says %q", text)
		}
	}
	if !slices.IsSortedFunc(res.Warnings, func(a, b Warning) int {
		if a.Line == 0 || b.Line == 0 {
			return 0
		}
		return a.Line - b.Line
	}) {
		t.Error("the warnings are not in order of line")
	}
}

func TestConvertRSAS(t *testing.T) {
	data, err := os.ReadFile("testdata/rsas.xml")
	if err != nil {
		t.Fatal(err)
	}
	res, err := Convert(data, Options{Name: "rsas.xml", Hash: cheap})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Parse("out.toml", res.TOML)
	if err != nil || res.Invalid {
		t.Fatalf("the output is not a valid configuration: %v\n%+v\n%s", err, res.Warnings, res.TOML)
	}
	s := cfg.Server
	if s.PublicURL != "https://radio.example.com" {
		t.Errorf("public_url = %q", s.PublicURL)
	}
	if want := []config.Listener{{Address: "0.0.0.0:8443", TLS: true}, {Address: "[::]:8443", TLS: true}}; !slices.Equal(s.Listeners, want) {
		t.Errorf("listeners = %+v, want %+v", s.Listeners, want)
	}
	if want := []config.Certificate{{CertificateFile: "/etc/rsas/fullchain.pem", KeyFile: "/etc/rsas/privkey.pem"}}; !slices.Equal(cfg.TLS.Certificates, want) {
		t.Errorf("certificates = %+v, want %+v", cfg.TLS.Certificates, want)
	}
	if d := cfg.MountDefaults; d.BufferSize != 131072 || d.BurstSize != 65536 {
		t.Errorf("mount_defaults = %+v", d)
	}
	mounts := make(map[string]config.Mount)
	for _, m := range cfg.Mounts {
		mounts[m.Path] = m
	}
	if m := mounts["/live"]; m.BufferSize != 2097152 || m.BurstSize != 262144 {
		t.Errorf("/live = %+v", m.MountSettings)
	}
	// The global queue-size is kept, so the mount's burst is cut to it.
	if m := mounts["/big-burst"]; m.BufferSize != 0 && m.BufferSize != 131072 || m.BurstSize != 131072 {
		t.Errorf("/big-burst = %+v", m.MountSettings)
	}
	if m := mounts["/tiny"]; m.BufferSize != 65536 || m.BurstSize > m.BufferSize {
		t.Errorf("/tiny = %+v", m.MountSettings)
	}
	for _, text := range []string{
		"never from \"X-Real-IP\"", "server.trusted_proxies",
		"<hls> was not translated: it is RSAS's HLS block", "hls_segment, hls_window and hls_part",
		"<emulation> was not translated", "set server.public_url",
		"<burst-size> is 524288, more than the buffer_size of 131072 that <queue-size> on line 8 gives the mount /big-burst",
		"<queue-size> is 1000, below the 65536",
	} {
		if !warned(res, text) {
			t.Errorf("no warning says %q: %+v", text, res.Warnings)
		}
	}
	for _, text := range []string{"<tls> was not translated", "<ssl-certificate> was left out", "<ssl-private-key> was left out"} {
		if warned(res, text) {
			t.Errorf("a warning says %q", text)
		}
	}
}

func TestTLSSocketWithCombinedCertificate(t *testing.T) {
	_, cfg := convertText(t, `<icecast>
	<authentication><source-password>pw</source-password></authentication>
	<listen-socket><port>8443</port><bind-address>192.0.2.1</bind-address><tls>1</tls></listen-socket>
	<paths><ssl-certificate>/etc/example/bundle.pem</ssl-certificate></paths>
	</icecast>`)
	if want := []config.Listener{{Address: "192.0.2.1:8443", TLS: true}}; !slices.Equal(cfg.Server.Listeners, want) {
		t.Errorf("listeners = %+v, want %+v", cfg.Server.Listeners, want)
	}
	if want := []config.Certificate{{CertificateFile: "/etc/example/bundle.pem", KeyFile: "/etc/example/bundle.pem"}}; !slices.Equal(cfg.TLS.Certificates, want) {
		t.Errorf("certificates = %+v, want %+v", cfg.TLS.Certificates, want)
	}
}

func TestCertificatePathsWithoutTLSSocket(t *testing.T) {
	res, cfg := convertText(t, `<icecast>
	<authentication><source-password>pw</source-password></authentication>
	<listen-socket><port>8000</port><tls>0</tls></listen-socket>
	<paths><ssl-certificate>/etc/example/cert.pem</ssl-certificate><ssl-private-key>/etc/example/key.pem</ssl-private-key></paths>
	</icecast>`)
	if len(cfg.TLS.Certificates) != 0 || len(cfg.Server.Listeners) != 0 {
		t.Errorf("tls = %+v, listeners = %+v", cfg.TLS, cfg.Server.Listeners)
	}
	if !warned(res, "<ssl-certificate> was left out, since no listen-socket uses ssl or tls") || !warned(res, "<ssl-private-key> was left out, since no listen-socket uses ssl or tls") {
		t.Errorf("warnings = %+v", res.Warnings)
	}
}

func TestPrivateKeyWithoutCertificate(t *testing.T) {
	res, err := Convert([]byte(`<icecast>
	<authentication><source-password>pw</source-password></authentication>
	<listen-socket><port>8443</port><tls>1</tls></listen-socket>
	<paths><ssl-private-key>/etc/example/key.pem</ssl-private-key></paths>
	</icecast>`), Options{Hash: cheap})
	if err != nil {
		t.Fatal(err)
	}
	if !warned(res, "has no <ssl-certificate>") || !warned(res, "no <ssl-certificate> to go with it") || !res.Invalid {
		t.Errorf("invalid %v, warnings = %+v", res.Invalid, res.Warnings)
	}
}

func TestRealIPHeaderXForwardedFor(t *testing.T) {
	res, cfg := convertText(t, `<icecast>
	<authentication><source-password>pw</source-password></authentication>
	<real-ip-header>x-forwarded-for</real-ip-header>
	</icecast>`)
	if len(cfg.Server.TrustedProxies) != 0 {
		t.Errorf("trusted_proxies = %q", cfg.Server.TrustedProxies)
	}
	if !warned(res, "believes X-Forwarded-For only from the addresses and ranges listed in server.trusted_proxies") {
		t.Errorf("warnings = %+v", res.Warnings)
	}
}

func TestBaseURLsSkywaveRefuses(t *testing.T) {
	for doc, text := range map[string]string{
		"/stream":                                               "is not an absolute http or https URL",
		"ftp://radio.example.com/":                              "is not an absolute http or https URL",
		"https://radio.example.com/?a=b":                        "holds a user name, a query or a fragment",
		"https://user@radio.example.com/":                       "holds a user name, a query or a fragment",
		"https://radio.example.com/" + strings.Repeat("a", 512): "longer than the 512 bytes",
	} {
		res, cfg := convertText(t, `<icecast><authentication><source-password>pw</source-password></authentication><base-url>`+doc+`</base-url></icecast>`)
		if cfg.Server.PublicURL != "" || !warned(res, "<base-url> was not translated") || !warned(res, text) {
			t.Errorf("%s: public_url %q, warnings = %+v", doc, cfg.Server.PublicURL, res.Warnings)
		}
	}
}

func TestBurstLargerThanBuffer(t *testing.T) {
	res, cfg := convertText(t, `<icecast>
	<authentication><source-password>pw</source-password></authentication>
	<limits><burst-size>2097152</burst-size></limits>
	<mount><mount-name>/a</mount-name><queue-size>524288</queue-size></mount>
	<mount type="default"><queue-size>4194304</queue-size><burst-size>8388608</burst-size></mount>
	</icecast>`)
	// Skywave's default buffer is raised to hold the global burst, and
	// the default mount's own queue-size is kept, its burst cut.
	if d := cfg.MountDefaults; d.BufferSize != 4194304 || d.BurstSize != 4194304 {
		t.Errorf("mount_defaults = %+v", d)
	}
	if len(cfg.Mounts) != 1 || cfg.Mounts[0].BufferSize != 524288 || cfg.Mounts[0].BurstSize != 524288 {
		t.Errorf("mounts = %+v", cfg.Mounts)
	}
	for _, text := range []string{
		"<burst-size> is 8388608, more than the buffer_size of 4194304 that <queue-size> on line 5 gives [mount_defaults]",
		"<burst-size> is 2097152, more than the buffer_size of 524288 that <queue-size> on line 4 gives the mount /a",
	} {
		if !warned(res, text) {
			t.Errorf("no warning says %q: %+v", text, res.Warnings)
		}
	}

	res, cfg = convertText(t, `<icecast>
	<authentication><source-password>pw</source-password></authentication>
	<mount><mount-name>/b</mount-name><burst-size>2097152</burst-size></mount>
	</icecast>`)
	if len(cfg.Mounts) != 1 || cfg.Mounts[0].BufferSize != 2097152 || cfg.Mounts[0].BurstSize != 2097152 {
		t.Errorf("mounts = %+v", cfg.Mounts)
	}
	if !warned(res, "more than Skywave's default buffer_size of 1048576, so the buffer_size of the mount /b became 2097152") {
		t.Errorf("warnings = %+v", res.Warnings)
	}
}

func TestRelayPasswordWithoutFiles(t *testing.T) {
	res := convertFile(t, "")
	if len(res.Files) != 0 || strings.Contains(string(res.TOML), "relay_password_file =") {
		t.Errorf("a relay password file was made without a prefix: %+v", res.Files)
	}
	if !warned(res, "name that file in relay_password_file") {
		t.Error("no warning says the relay password was left out")
	}
}

func TestShoutcastCompatSocket(t *testing.T) {
	_, cfg := convertText(t, `<icecast>
	<authentication><source-password>pw</source-password></authentication>
	<shoutcast-mount>/sc</shoutcast-mount>
	<listen-socket><port>8000</port></listen-socket>
	<listen-socket><port>8001</port><bind-address>2001:db8::1</bind-address><shoutcast-compat>1</shoutcast-compat></listen-socket>
	</icecast>`)
	if want := []config.Listener{{Address: "[2001:db8::1]:8001", ShoutcastMount: "/sc"}}; !slices.Equal(cfg.Server.Listeners, want) {
		t.Errorf("listeners = %+v, want %+v", cfg.Server.Listeners, want)
	}
	if want := []string{"0.0.0.0:8000", "[::]:8000"}; !slices.Equal(cfg.Server.Listen, want) {
		t.Errorf("listen = %q", cfg.Server.Listen)
	}
}

func TestOnlyTLSSocketsListenNowhereElse(t *testing.T) {
	res, err := Convert([]byte(`<icecast>
	<authentication><source-password>pw</source-password></authentication>
	<listen-socket><port>443</port><ssl>1</ssl></listen-socket>
	</icecast>`), Options{Hash: cheap})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(res.TOML), "listen = []") {
		t.Errorf("the output listens on more than the TLS addresses:\n%s", res.TOML)
	}
	// Without a certificate Skywave refuses the file, and says so.
	if !warned(res, "has no <ssl-certificate>") || !warned(res, "needs a change before Skywave accepts it") {
		t.Errorf("warnings = %+v", res.Warnings)
	}
}

// TestListenerTimeLimits checks what the importer says of the limits on
// a listener's time: the webhook gives them, in the header Icecast's own
// documentation uses, so only another one is lost.
func TestListenerTimeLimits(t *testing.T) {
	for header, lost := range map[string]bool{
		"icecast-auth-timelimit:": false,
		"Icecast-Auth-Timelimit":  false,
		"x-time-left:":            true,
	} {
		res, cfg := convertText(t, `<icecast>
	<authentication><source-password>pw</source-password></authentication>
	<mount><mount-name>/a</mount-name><max-listener-duration>3600</max-listener-duration>
	<authentication type="url"><option name="listener_add" value="https://example.com/auth"/><option name="timelimit_header" value="`+header+`"/></authentication></mount>
	</icecast>`)
		if got := warned(res, "only from a header named Icecast-Auth-Timelimit"); got != lost {
			t.Errorf("timelimit_header %q: a warning says it is lost: %v, want %v", header, got, lost)
		}
		if d := cfg.Mounts[0].MaxListenerDuration.Std(); d != time.Hour {
			t.Errorf("max-listener-duration became %s, want 1h", d)
		}
	}
}

// TestAudioFiles checks what becomes of the files that mounts play before
// and after their stream.
func TestAudioFiles(t *testing.T) {
	doc := func(mount, paths string) string {
		return `<icecast><authentication><source-password>pw</source-password></authentication>
		<mount><mount-name>/a</mount-name>` + mount + `</mount>` + paths + `</icecast>`
	}
	const webroot = "<paths><webroot>/srv/web</webroot></paths>"
	for _, tt := range []struct{ mount, paths, pre, post, warning string }{
		{"<intro>/hello.mp3</intro>", webroot, "/srv/web/hello.mp3", "", `preroll_file names "/srv/web/hello.mp3", which skywave serve needs before it starts`},
		{"<preroll>hello.mp3</preroll><postroll>sub/bye.mp3</postroll>", webroot, "/srv/web/hello.mp3", "/srv/web/sub/bye.mp3", `postroll_file names "/srv/web/sub/bye.mp3", which`},
		{"<intro>hello.mp3</intro>", "", "hello.mp3", "", "unless you set preroll_repeat_after."},
		{"<intro>one.mp3</intro><preroll>two.mp3</preroll>", webroot, "/srv/web/one.mp3", "", "the mount already has a preroll_file."},
		{"<preroll>https://example.com/ad.mp3</preroll>", webroot, "", "", "Skywave fetches no audio files"},
		{"<intro></intro>", webroot, "", "", ""},
		{"<default-midroll-title>Ad</default-midroll-title>", webroot, "", "", "Skywave plays the files that midroll_files lists"},
	} {
		res, cfg := convertText(t, doc(tt.mount, tt.paths))
		if m := cfg.Mounts[0]; m.PrerollFile != tt.pre || m.PostrollFile != tt.post {
			t.Errorf("%s became preroll_file %q and postroll_file %q, want %q and %q", tt.mount, m.PrerollFile, m.PostrollFile, tt.pre, tt.post)
		}
		if !warned(res, tt.warning) {
			t.Errorf("%s: no warning says %q: %+v", tt.mount, tt.warning, res.Warnings)
		}
	}
	res, _ := convertText(t, `<icecast><authentication><source-password>pw</source-password></authentication><mount type="default"><intro>a.mp3</intro></mount></icecast>`)
	if !warned(res, "Skywave sets preroll_file only in a [[mount]] table") {
		t.Errorf("the default mount's intro is not reported: %+v", res.Warnings)
	}
}

func TestValuesOutsideSkywavesBounds(t *testing.T) {
	res, cfg := convertText(t, `<icecast>
	<authentication><source-password>pw</source-password></authentication>
	<limits><queue-size>1000</queue-size><burst-on-connect>0</burst-on-connect><source-timeout>0</source-timeout><clients>many</clients></limits>
	<mount><mount-name>/a</mount-name><mp3-metadata-interval>100</mp3-metadata-interval><max-listeners>-1</max-listeners></mount>
	<mount><mount-name>/a/metadata</mount-name></mount>
	</icecast>`)
	if cfg.MountDefaults.BufferSize != 65536 || cfg.MountDefaults.BurstSize != 0 {
		t.Errorf("mount_defaults = %+v", cfg.MountDefaults)
	}
	if len(cfg.Mounts) != 1 || cfg.Mounts[0].IcyMetaint != 1024 || cfg.Mounts[0].MaxListeners != 0 {
		t.Errorf("mounts = %+v", cfg.Mounts)
	}
	for _, text := range []string{"below the 65536", "below the 1024", "time greater than zero", "not a whole number", `The mount "/a/metadata" was left out`} {
		if !warned(res, text) {
			t.Errorf("no warning says %q", text)
		}
	}
}

// TestHugeTimeouts checks that a number of seconds too large for a
// duration, or for 64 bits, does not wrap around to a short one, and
// becomes a year on 32-bit systems too.
func TestHugeTimeouts(t *testing.T) {
	res, cfg := convertText(t, `<icecast><authentication><source-password>pw</source-password></authentication>
	<limits><header-timeout>99999999999999999999999</header-timeout><source-timeout>18446744075</source-timeout></limits></icecast>`)
	if got := cfg.Server.ReadHeaderTimeout.Std(); got != maxSeconds*time.Second {
		t.Errorf("read_header_timeout is %s", got)
	}
	if got := cfg.MountDefaults.SourceTimeout.Std(); got != maxSeconds*time.Second {
		t.Errorf("source_timeout is %s", got)
	}
	for _, text := range []string{"<source-timeout> is 18446744075 seconds, longer than a year", "<header-timeout> is 99999999999999999999999 seconds, longer than a year"} {
		if !warned(res, text) {
			t.Errorf("no warning says %q: %v", text, res.Warnings)
		}
	}
}

func TestDefaultMountKeysOnlyListedMountsHave(t *testing.T) {
	res, _ := convertText(t, `<icecast>
	<authentication><source-password>pw</source-password></authentication>
	<mount type="default"><stream-name>Anything</stream-name><public>1</public></mount>
	</icecast>`)
	if !warned(res, "Skywave sets stream_name only in a [[mount]] table") || !warned(res, "sets stream_public only") {
		t.Errorf("warnings = %+v", res.Warnings)
	}
}

func TestAuthenticationThatLeavesAMountOpen(t *testing.T) {
	res, cfg := convertText(t, `<icecast>
	<authentication><source-password>pw</source-password></authentication>
	<mount><mount-name>/a</mount-name><authentication type="url"><option name="listener_add" value="https://user:pw@auth.example.com/"/></authentication></mount>
	<mount><mount-name>/b</mount-name><authentication type="command"/></mount>
	</icecast>`)
	for _, m := range cfg.Mounts {
		if m.NeedsListenerAuth() {
			t.Errorf("%s has listener authentication: %+v", m.Path, m)
		}
	}
	if !warned(res, "holds a user name or a fragment") || !warned(res, `type "command" was not translated`) {
		t.Errorf("warnings = %+v", res.Warnings)
	}
}

func TestMissingSourcePasswordIsReported(t *testing.T) {
	res, err := Convert([]byte(`<icecast><listen-socket><port>8000</port></listen-socket></icecast>`), Options{Hash: cheap})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Invalid || !warned(res, "needs a change before Skywave accepts it") {
		t.Errorf("invalid %v, warnings = %+v", res.Invalid, res.Warnings)
	}
}

// TestFileNamesDiffer checks that mounts whose paths differ only in
// punctuation or case do not share a file.
func TestFileNamesDiffer(t *testing.T) {
	doc := "<icecast><authentication><source-password>pw</source-password></authentication>"
	for _, path := range []string{"/vip/a", "/vip-a", "/VIP/a", "/vip-a-2"} {
		doc += `<mount><mount-name>` + path + `</mount-name><authentication type="htpasswd"/></mount>` +
			`<relay><server>example.com</server><port>8000</port><mount>/x</mount><local-mount>` + path + `</local-mount><username>u</username><password>pw ` + path + `</password></relay>`
	}
	res, err := Convert([]byte(doc+"</icecast>"), Options{Hash: cheap, FilePrefix: "out"})
	if err != nil {
		t.Fatal(err)
	}
	seen := make(map[string]bool)
	for _, f := range res.Files {
		seen[strings.ToLower(f.Name)] = true
	}
	for _, m := range regexp.MustCompile(`listener_users_file = "(.*)"`).FindAllStringSubmatch(string(res.TOML), -1) {
		seen[strings.ToLower(m[1])] = true
	}
	if len(res.Files) != 4 || len(seen) != 8 {
		t.Errorf("4 mounts got %d password files and these names: %v\n%s", len(res.Files), seen, res.TOML)
	}
	for _, f := range res.Files {
		if !strings.Contains(string(res.TOML), `relay_password_file = "`+f.Name+`"`) {
			t.Errorf("no mount names %s:\n%s", f.Name, res.TOML)
		}
	}
}

func TestRefusedDocuments(t *testing.T) {
	deep := strings.Repeat("<a>", maxDepth+1) + strings.Repeat("</a>", maxDepth+1)
	for name, doc := range map[string]string{
		"not XML":       "listen = 8000",
		"another root":  "<rss></rss>",
		"two roots":     "<icecast/><icecast/>",
		"too deep":      "<icecast>" + deep + "</icecast>",
		"too large":     "<icecast>" + strings.Repeat(" ", MaxSize) + "</icecast>",
		"other charset": `<?xml version="1.0" encoding="ISO-8859-1"?><icecast/>`,
		"empty":         "",
	} {
		if _, err := Convert([]byte(doc), Options{Hash: cheap}); err == nil {
			t.Errorf("%s: converted without an error", name)
		}
	}
}

func FuzzConvert(f *testing.F) {
	data, err := os.ReadFile("testdata/icecast.xml")
	if err != nil {
		f.Fatal(err)
	}
	f.Add(data)
	f.Add([]byte(`<icecast><mount type="default"><authentication type="url"><option name="listener_add" value="http://example.com/"/></authentication></mount></icecast>`))
	f.Add([]byte(`<icecast><relay><server>example.com</server><mount>/a</mount><password>x</password></relay></icecast>`))
	rsas, err := os.ReadFile("testdata/rsas.xml")
	if err != nil {
		f.Fatal(err)
	}
	f.Add(rsas)
	f.Add([]byte(`<icecast><listen-socket><port>443</port><tls>1</tls></listen-socket><paths><ssl-private-key>k.pem</ssl-private-key></paths></icecast>`))
	f.Add([]byte(`<icecast><base-url>https://example.com/radio</base-url><real-ip-header>X-Real-IP</real-ip-header><hls/><emulation/></icecast>`))
	f.Add([]byte(`<icecast><limits><burst-size>99999999</burst-size></limits><mount><mount-name>/a</mount-name><queue-size>70000</queue-size></mount><mount type="default"><queue-size>1</queue-size><burst-size>200000</burst-size></mount></icecast>`))
	f.Add([]byte(`<icecast><hostname>a&#127;&#133;b</hostname></icecast>`))
	f.Add([]byte(`<icecast><relay><url>https://u:p@example.com/a%2Fb?x=1#y</url><port>1</port></relay><relay><master><server>example.com</server><mount>/b</mount><x/></master></relay></icecast>`))
	hash := func(string) (string, error) {
		return "$argon2id$v=19$m=8,t=1,p=1$BwcHBwcHBwcHBwcHBwcHBw$m9w6Iu+KNgc1zlOWHRk6dLxO/+kAzf2CAafY1pVHYQA", nil
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		res, err := Convert(data, Options{Hash: hash, FilePrefix: "out"})
		if err != nil {
			return
		}
		// The output must always be TOML, valid or not as Skywave's
		// configuration.
		var doc map[string]any
		if err := toml.Unmarshal(res.TOML, &doc); err != nil {
			t.Fatalf("the output is not TOML: %v\n%s", err, res.TOML)
		}
	})
}

// TestRelayFromOwnNetwork checks that a relay from an address Skywave
// does not connect to by default is reported, and that one from another
// address or a name is not.
func TestRelayFromOwnNetwork(t *testing.T) {
	for server, want := range map[string]bool{
		"127.0.0.1": true, "localhost": true, "LOCALHOST.": true, "192.168.1.5": true, "10.0.0.2": true, "::1": true, "fd00::1": true,
		"192.0.2.1": false, "2001:db8::1": false, "origin.example.com": false,
	} {
		res, _ := convertText(t, `<icecast>
		<authentication><source-password>pw</source-password></authentication>
		<relay><server>`+server+`</server><port>8000</port><mount>/a</mount></relay>
		</icecast>`)
		if got := warned(res, "allow_private_destinations = true"); got != want {
			t.Errorf("a relay from %s: warned %v, want %v; warnings %+v", server, got, want, res.Warnings)
		}
	}
}

// TestClientsWarnsOfAddressLimit checks that a listener limit above the
// one Skywave sets for each address comes with a warning about it.
func TestClientsWarnsOfAddressLimit(t *testing.T) {
	for clients, want := range map[string]bool{"500": true, "33": true, "32": false} {
		res, _ := convertText(t, `<icecast>
		<authentication><source-password>pw</source-password></authentication>
		<limits><clients>`+clients+`</clients></limits>
		</icecast>`)
		if got := warned(res, "max_listeners_per_address"); got != want {
			t.Errorf("<clients> %s: warned %v, want %v; warnings %+v", clients, got, want, res.Warnings)
		}
	}
}

func TestHiddenMountWarning(t *testing.T) {
	res, err := Convert([]byte(`<icecast><mount type="normal"><mount-name>/live</mount-name><hidden>1</hidden></mount></icecast>`), Options{Hash: cheap})
	if err != nil {
		t.Fatal(err)
	}
	if !warned(res, "left out of /status-json.xsl") || !strings.Contains(string(res.TOML), "public_page = false") {
		t.Errorf("a hidden mount gave the warnings %v and\n%s", res.Warnings, res.TOML)
	}
}

// TestUnreadableFlagsAreReported checks that a flag which is neither 0 nor
// 1 is not passed over in silence.
func TestUnreadableFlagsAreReported(t *testing.T) {
	res, err := Convert([]byte(`<icecast><relays-on-demand>on</relays-on-demand>
<listen-socket><port>8443</port><ssl>true</ssl><shoutcast-compat>yes</shoutcast-compat></listen-socket>
<listen-socket><port>8444</port><tls>yes</tls></listen-socket>
<relay><server>example.com</server><port>80</port><mount>/r</mount><on-demand>true</on-demand></relay>
<mount><mount-name>/live</mount-name><hidden>true</hidden><public>yes</public><no-yp>no</no-yp></mount></icecast>`), Options{Hash: cheap})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`<relays-on-demand> holds "on"`, `<ssl> holds "true"`, `<shoutcast-compat> holds "yes"`, `<tls> holds "yes"`,
		`<on-demand> holds "true"`, `<hidden> holds "true"`, `<public> holds "yes"`, `<no-yp> holds "no"`} {
		if !warned(res, want) {
			t.Errorf("no warning says that %s; the warnings are %v", want, res.Warnings)
		}
	}
}

// TestRelayMountWithQuery checks that a query in a relay's mount becomes
// the query of relay_url.
func TestRelayMountWithQuery(t *testing.T) {
	res, cfg := convertText(t, `<icecast>
		<authentication><source-password>pw</source-password></authentication>
		<relay><server>example.com</server><port>8000</port><mount>/a?token=x&amp;b=1</mount><local-mount>/b</local-mount></relay>
		</icecast>`)
	if len(cfg.Mounts) != 1 || cfg.Mounts[0].RelayURL != "http://example.com:8000/a?token=x&b=1" {
		t.Errorf("mounts = %+v; the file made:\n%s", cfg.Mounts, res.TOML)
	}
}

// TestRelayUpstreams checks each way a relay may say where its stream
// comes from: RSAS's url, which may be https and is kept as it is, a
// master, and the elements that Icecast documents, in that order.
func TestRelayUpstreams(t *testing.T) {
	const flat = `<server>flat.example.com</server><port>8000</port><mount>/flat</mount>`
	const master = `<master><server>master.example.com</server><port>8001</port><mount>/live.aac?a=1</mount></master>`
	for _, c := range []struct {
		relay, path, want string
		warnings          []string
	}{
		{`<url>https://origin.example/a%2Fb/live.aac?station=1&amp;x=%20</url><local-mount>/relay</local-mount>`, "/relay", "https://origin.example/a%2Fb/live.aac?station=1&x=%20", nil},
		{`<url>http://origin.example:8000/live.aac#part</url>`, "/live.aac", "http://origin.example:8000/live.aac", nil},
		{`<url>https://origin.example/x</url><username>u</username><local-mount>/relay</local-mount>`, "/relay", "https://u@origin.example/x", nil},
		{master + `<local-mount>/relay</local-mount>`, "/relay", "http://master.example.com:8001/live.aac?a=1", nil},
		{master, "/live.aac", "http://master.example.com:8001/live.aac?a=1", nil},
		{flat + `<local-mount>/relay</local-mount>`, "/relay", "http://flat.example.com:8000/flat", nil},
		{`<url>https://origin.example/x</url>` + master + flat, "/x", "https://origin.example/x", []string{
			"<master> was not translated: the relay's stream comes from its <url>.", "<server> was not translated: the relay's stream comes from its <url>.",
			"<port> was not translated: the relay's stream comes from its <url>.", "<mount> was not translated: the relay's stream comes from its <url>."}},
		{master + `<server>flat.example.com</server>`, "/live.aac", "http://master.example.com:8001/live.aac?a=1", []string{"<server> was not translated: the relay's stream comes from its <master>."}},
		{`<master><server>master.example.com</server><mount>/m</mount><tls>1</tls></master>`, "/m", "http://master.example.com:80/m", []string{"<tls> was not translated"}},
		{`<url>https://127.0.0.1/x</url>`, "/x", "https://127.0.0.1/x", []string{"receives its stream from 127.0.0.1, an address of this machine"}},
		{`<url>ftp://origin.example/x</url><local-mount>/relay</local-mount>`, "", "", []string{`The relay to "/relay" was left out, since its <url> is not an absolute http or https URL.`}},
		{`<url>http://[/x</url><local-mount>/relay</local-mount>`, "", "", []string{"since its <url> is not an absolute"}},
		{`<master></master><local-mount>/relay</local-mount>`, "", "", []string{"since it has neither a <url> nor a <server>."}},
		{`<local-mount>/relay</local-mount>`, "", "", []string{"since it has neither a <url> nor a <server>."}},
		{`<url>https://origin.example</url>`, "", "", []string{"was left out, since a Skywave mount path"}},
	} {
		res, cfg := convertText(t, `<icecast><authentication><source-password>pw</source-password></authentication><relay>`+c.relay+`</relay></icecast>`)
		path, got := "", ""
		if len(cfg.Mounts) > 0 {
			path, got = cfg.Mounts[0].Path, cfg.Mounts[0].RelayURL
		}
		if path != c.path || got != c.want {
			t.Errorf("%s became %q from %q, want %q from %q", c.relay, path, got, c.path, c.want)
		}
		for _, w := range c.warnings {
			if !warned(res, w) {
				t.Errorf("%s: no warning says %q: %+v", c.relay, w, res.Warnings)
			}
		}
		// One warning more is about the source password.
		if n := len(res.Warnings) - 1; n != len(c.warnings) {
			t.Errorf("%s: %d warnings, want %d: %+v", c.relay, n, len(c.warnings), res.Warnings)
		}
	}
}

// TestRelayURLPassword checks that a password in a relay's url goes to a
// file, as one in an element of its own does, and stays out of relay_url.
func TestRelayURLPassword(t *testing.T) {
	res, err := Convert([]byte(`<icecast><authentication><source-password>pw</source-password></authentication>
<relay><url>https://puller:pull-secret@origin.example/x</url></relay></icecast>`), Options{Hash: cheap, FilePrefix: "skywave"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []File{{Name: "skywave-relay-x.password", Data: []byte("pull-secret\n")}}; !reflect.DeepEqual(res.Files, want) {
		t.Errorf("files = %+v, want %+v", res.Files, want)
	}
	if out := string(res.TOML); !strings.Contains(out, `relay_url = "https://puller@origin.example/x"`) || strings.Contains(out, "pull-secret") {
		t.Errorf("the file made:\n%s", out)
	}
	if !warned(res, "has its password in plain text") {
		t.Errorf("no warning says that the password is in plain text: %+v", res.Warnings)
	}
}

// TestRelayTakesTheDefaultMount checks that a relay without a <mount>
// block gets the settings of the default mount, as Icecast's other mounts
// without one do, and that a relay with a block does not, whichever of
// the two comes first.
func TestRelayTakesTheDefaultMount(t *testing.T) {
	const relay = `<relay><server>example.com</server><port>8000</port><mount>/x</mount><local-mount>/%s</local-mount></relay>`
	const block = `<mount type="normal"><mount-name>/listed</mount-name></mount>`
	listed := fmt.Sprintf(relay, "listed")
	for _, elements := range []string{block + listed, listed + block} {
		_, cfg := convertText(t, `<icecast><authentication><source-password>pw</source-password></authentication>
			<mount type="default"><max-listeners>17</max-listeners><burst-size>8192</burst-size></mount>`+fmt.Sprintf(relay, "unlisted")+elements+`</icecast>`)
		if len(cfg.Mounts) != 2 {
			t.Fatalf("%d mounts, want 2", len(cfg.Mounts))
		}
		for _, m := range cfg.Mounts {
			listeners, burst := 17, 8192
			if m.Path == "/listed" {
				listeners, burst = 0, 65536
			}
			if m.RelayURL == "" || m.MaxListeners != listeners || m.BurstSize != burst {
				t.Errorf("%s has relay_url %q, max_listeners %d and burst_size %d, want a relay with %d and %d", m.Path, m.RelayURL, m.MaxListeners, m.BurstSize, listeners, burst)
			}
		}
	}
}

// TestFallbackThatMayBeAFile checks that a fallback which looks like an
// audio file is reported with the setting that plays it, by its name or
// by what its block says, and that one to a relay or to a mount named
// like any other is not.
func TestFallbackThatMayBeAFile(t *testing.T) {
	const paths = `<paths><webroot>/srv/web</webroot></paths>`
	const block = `<mount type="normal"><mount-name>/unavailable%s</mount-name><type>audio/mpeg</type><bitrate>64</bitrate>%s</mount>`
	for _, c := range []struct{ fallback, rest, want string }{
		{"/unavailable.mp3", fmt.Sprintf(block, ".mp3", "<channels>2</channels><samplerate>44100</samplerate>") + paths, `set fallback_file = "/srv/web/unavailable.mp3" in the [[mount]] table of /main.`},
		{"/unavailable.mp3", "", `set fallback_file = "/unavailable.mp3" in`},
		{"/sub/Off.OPUS", paths, `set fallback_file = "/srv/web/sub/Off.OPUS" in`},
		{"/unavailable", fmt.Sprintf(block, "", "<channels>2</channels>") + paths, `set fallback_file = "/srv/web/unavailable" in`},
		{"/unavailable", fmt.Sprintf(block, "", ""), ""},
		{"/autodj", "", ""},
		{"/relay.mp3", `<relay><url>https://example.com/x</url><local-mount>/relay.mp3</local-mount></relay>`, ""},
	} {
		res, cfg := convertText(t, `<icecast><authentication><source-password>pw</source-password></authentication>
<mount type="normal"><mount-name>/main</mount-name>
<fallback-mount>`+c.fallback+`</fallback-mount></mount>`+c.rest+`</icecast>`)
		if m := cfg.Mounts[0]; m.Fallback != c.fallback || m.FallbackFile != "" {
			t.Errorf("/main has fallback %q and fallback_file %q, want %q and none", m.Fallback, m.FallbackFile, c.fallback)
		}
		if c.want == "" {
			if warned(res, "fallback_file =") {
				t.Errorf("a warning takes %s for a file: %+v", c.fallback, res.Warnings)
			}
			continue
		}
		if !warned(res, c.want) || !strings.Contains(string(res.TOML), "# From line 3 of icecast.xml: The fallback of /main is "+c.fallback) {
			t.Errorf("no warning at line 3 says %q: %+v\n%s", c.want, res.Warnings, res.TOML)
		}
	}
}
