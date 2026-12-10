// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package icecastxml

import (
	"bytes"
	"os"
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
	if d.BufferSize != 524288 || d.BurstSize != 32768 || d.SourceTimeout.Std() != 20*time.Second || d.MaxListeners != 10 {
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
	if members.MaxListeners != 0 || !verifies(t, members.SourcePasswordHash, "source-secret") {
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
		"<dump-file> was not translated", "<on-connect> was not translated", "<timelimit_header> was not translated",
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

func TestQuote(t *testing.T) {
	for in, want := range map[string]string{`a"b\c`: `"a\"b\\c"`, "tab\there": `"tab\u0009here"`, "é": `"é"`} {
		if got := quote(in); got != want {
			t.Errorf("quote(%q) = %s, want %s", in, got, want)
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
