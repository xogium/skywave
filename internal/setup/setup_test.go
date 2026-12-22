// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package setup

import (
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/config"
)

// hashed is a valid hash, whatever the password.
const hashed = "$argon2id$v=19$m=65536,t=3,p=4$1ki0py4X1xGkBpOkpwEJNw$d0uflE7Mn7m0dNjbpYtk3So8iYdMHdTqGvgvnuS4DRE"

// ask runs the questions with one answer for each line, and returns the
// configuration made, the passwords hashed and what was printed. Files
// are not read, except that any named missing counts as unusable.
func ask(t *testing.T, opts Options, lines ...string) (cfg *config.Config, res *Result, hashes []string, printed string, err error) {
	t.Helper()
	opts.Path = "skywave.toml"
	opts.Check = func(doc []byte) []string {
		if _, err := config.Parse("skywave.toml", doc); err != nil {
			return []string{err.Error()}
		}
		if strings.Contains(string(doc), `"missing"`) {
			return []string{"There is no such file."}
		}
		return nil
	}
	opts.Hash = func(p string) (string, error) {
		hashes = append(hashes, p)
		return hashed, nil
	}
	var out strings.Builder
	res, err = Run(strings.NewReader(strings.Join(lines, "\n")+"\n"), &out, opts)
	if err != nil {
		return nil, nil, hashes, out.String(), err
	}
	cfg, perr := config.Parse("skywave.toml", res.TOML)
	if perr != nil {
		t.Fatalf("the configuration made is not valid: %v\n%s", perr, res.TOML)
	}
	return cfg, res, hashes, out.String(), nil
}

// TestDefaults answers every question by pressing Return.
func TestDefaults(t *testing.T) {
	cfg, res, hashes, _, err := ask(t, Options{StateDir: "/var/lib/skywave"}, make([]string, 20)...)
	if err != nil {
		t.Fatal(err)
	}
	if want := config.Defaults().Server.Listen; !reflect.DeepEqual(cfg.Server.Listen, want) {
		t.Errorf("listen = %q, want the default %q", cfg.Server.Listen, want)
	}
	if cfg.Server.StateDir != "/var/lib/skywave" || cfg.Admin.User != "admin" || cfg.MountDefaults.SourceUser != "source" {
		t.Errorf("state_dir %q, administrator %q, source user %q", cfg.Server.StateDir, cfg.Admin.User, cfg.MountDefaults.SourceUser)
	}
	if len(cfg.Mounts) != 1 || cfg.Mounts[0].Path != "/live" {
		t.Errorf("mounts = %+v, want /live alone", cfg.Mounts)
	}
	if len(res.Passwords) != 2 || res.Passwords[0].Value == res.Passwords[1].Value {
		t.Fatalf("made %d passwords, want two that differ", len(res.Passwords))
	}
	// The first hash is of the stand-in used until the source password
	// is known.
	if len(hashes) != 3 || hashes[1] != res.Passwords[0].Value || hashes[2] != res.Passwords[1].Value {
		t.Error("the passwords shown are not the ones hashed")
	}
	for _, p := range res.Passwords {
		if strings.Contains(string(res.TOML), p.Value) {
			t.Error("the configuration holds a password in plain text")
		}
	}
	if res.AdminURL != "http://localhost:8000/admin/" {
		t.Errorf("AdminURL = %q", res.AdminURL)
	}
}

func TestEveryAnswer(t *testing.T) {
	cfg, res, hashes, out, err := ask(t, Options{},
		"192.0.2.1", "80", "yes", "site.crt", "site.key", "443", "https://radio.example.com/",
		"y", "boss", " admin pass ", " admin pass ", "state",
		"studio", "source pass", "source pasd", "source pass", "source pass",
		"yes", "/live", `The "Best" \ Radio`, "Music — all day", "Jazz", "mount", "/backup",
		"yes", "/two", "", "", "", "file", "loop.mp3",
		"no", "yes")
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Server.Listen; !reflect.DeepEqual(got, []string{"192.0.2.1:80"}) {
		t.Errorf("listen = %q", got)
	}
	if got := cfg.Server.Listeners; len(got) != 1 || got[0].Address != "192.0.2.1:443" || !got[0].TLS {
		t.Errorf("listeners = %+v", got)
	}
	if got := cfg.TLS.Certificates; len(got) != 1 || got[0].CertificateFile != "site.crt" || got[0].KeyFile != "site.key" {
		t.Errorf("certificates = %+v", got)
	}
	if cfg.Admin.User != "boss" || cfg.Server.StateDir != "state" || cfg.MountDefaults.SourceUser != "studio" {
		t.Errorf("administrator %q, state_dir %q, source user %q", cfg.Admin.User, cfg.Server.StateDir, cfg.MountDefaults.SourceUser)
	}
	if len(hashes) != 3 || hashes[1] != " admin pass " || hashes[2] != "source pass" {
		t.Error("a typed password was not hashed exactly as typed")
	}
	if len(res.Passwords) != 0 {
		t.Error("a typed password would be shown")
	}
	if !strings.Contains(out, "Type it again") || strings.Count(out, "The two passwords differ.") != 1 {
		t.Error("a typed password was not asked for twice, or two that differ were not refused once")
	}
	if len(cfg.Mounts) != 2 {
		t.Fatalf("mounts = %+v", cfg.Mounts)
	}
	live, two := cfg.Mounts[0], cfg.Mounts[1]
	if live.StreamName != `The "Best" \ Radio` || live.StreamDescription != "Music — all day" || live.StreamGenre != "Jazz" || live.Fallback != "/backup" {
		t.Errorf("/live = %+v", live)
	}
	if two.Path != "/two" || two.FallbackFile != "loop.mp3" || two.Fallback != "" {
		t.Errorf("/two = %+v", two)
	}
	if res.AdminURL != "https://radio.example.com/admin/" {
		t.Errorf("AdminURL = %q", res.AdminURL)
	}
}

// TestReverseProxy checks that a proxy on the same machine is trusted,
// and that HTTPS, which the proxy handles, is not asked about.
func TestReverseProxy(t *testing.T) {
	cfg, _, _, printed, err := ask(t, Options{}, "local", "", "yes", "", "no", "", "", "no", "yes")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg.Server.Listen, []string{"127.0.0.1:8000", "[::1]:8000"}) || !reflect.DeepEqual(cfg.Server.TrustedProxies, []string{"127.0.0.1", "::1"}) {
		t.Errorf("listen %q, trusted_proxies %q", cfg.Server.Listen, cfg.Server.TrustedProxies)
	}
	if strings.Contains(printed, "Accept HTTPS") {
		t.Error("asked about HTTPS behind a reverse proxy")
	}
	if cfg.Admin.PasswordHash != "" || len(cfg.Mounts) != 0 {
		t.Error("made an administrator or a mount that was declined")
	}
}

// TestRefusedAnswers checks that each refused answer is explained, asked
// again, and leaves nothing of itself in the configuration.
func TestRefusedAnswers(t *testing.T) {
	cfg, _, _, printed, err := ask(t, Options{},
		"everyone", "all", "0", "8000",
		"maybe", "yes", "missing", "site.key", "site.crt", "", "site.crt", "site.key", "8000", "8443",
		"radio.example.com", "",
		"no",
		"a:b", "\x1b[A", strings.Repeat("x", 5000), "source", "",
		"yes", "/admin/x", "/live", "", "", "", "other", "mount", "/live", "", // /live may not fall back to itself.
		"yes", "", "/live", "/two", "", "", "", "file", "missing", "",
		"no", "yes")
	if err != nil {
		t.Fatalf("%v\n%s", err, printed)
	}
	for _, want := range []string{
		`"everyone" is not all, local or an IP address`,
		`"0" is not a port number`,
		`"maybe" is not yes or no.`,
		"There is no such file.",
		"cannot be used without its private key",
		"already names",
		"server.public_url must be",
		"must not contain a colon",
		"not text, as an arrow key can add",
		"longer than 1024 bytes",
		"Skywave reserves",
		"A mount needs a path",
		`"other" is not none, mount or file.`,
		"names the mount's own path",
		"which mount[1] already uses",
	} {
		if !strings.Contains(printed, want) {
			t.Errorf("the questions do not say %q", want)
		}
	}
	if len(cfg.Mounts) != 2 || cfg.Mounts[0].Path != "/live" || cfg.Mounts[0].Fallback != "" || cfg.Mounts[1].Path != "/two" || cfg.Mounts[1].FallbackFile != "" {
		t.Errorf("mounts = %+v", cfg.Mounts)
	}
	if got := cfg.Server.Listeners; len(got) != 2 || got[0].Address != "0.0.0.0:8443" {
		t.Errorf("listeners = %+v", got)
	}
}

func TestStopping(t *testing.T) {
	if _, _, _, _, err := ask(t, Options{}, "all", "8000"); !errors.Is(err, ErrInputEnded) {
		t.Errorf("input that ends early gives %v, want ErrInputEnded", err)
	}
	if _, _, _, _, err := ask(t, Options{}, "", "", "", "", "no", "", "", "no", "no"); !errors.Is(err, ErrDeclined) {
		t.Errorf("declining the last question gives %v, want ErrDeclined", err)
	}
}

// TestFailures checks that a question that cannot be written, an answer
// that cannot be read and a password that cannot be hashed stop the run.
func TestFailures(t *testing.T) {
	broken := errors.New("broken")
	check := func([]byte) []string { return nil }
	hash := func(string) (string, error) { return hashed, nil }
	r, w := io.Pipe()
	_ = r.CloseWithError(broken)
	for name, run := range map[string]func() error{
		"output": func() error {
			_, err := Run(strings.NewReader(""), w, Options{Check: check, Hash: hash})
			return err
		},
		"input": func() error {
			_, err := Run(r, io.Discard, Options{Check: check, Hash: hash})
			return err
		},
		"hash": func() error {
			_, err := Run(strings.NewReader(""), io.Discard, Options{Check: check, Hash: func(string) (string, error) { return "", broken }})
			return err
		},
	} {
		if err := run(); err == nil {
			t.Errorf("%s: the run succeeded", name)
		}
	}
}

// TestRealHash checks that a hash made by the auth package passes the
// configuration's own checks once rendered.
func TestRealHash(t *testing.T) {
	a := answers{sourceUser: "source"}
	var err error
	a.sourceHash, err = auth.HashPassword([]byte("pw"), auth.Params{Memory: 8, Time: 1, Threads: 1, SaltLen: 16, KeyLen: 32}, strings.NewReader(strings.Repeat("s", 16)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := config.Parse("x", a.render()); err != nil {
		t.Error(err)
	}
}

// TestAdminURL checks that the address given for the web admin uses HTTPS
// when it leads over a network and there is HTTPS.
func TestAdminURL(t *testing.T) {
	for _, tt := range []struct {
		hosts     []string
		tls       int
		publicURL string
		want      string
	}{
		{hosts: []string{"192.0.2.1"}, tls: 8443, want: "https://192.0.2.1:8443/admin/"},
		{hosts: []string{"2001:db8::1"}, tls: 8443, want: "https://[2001:db8::1]:8443/admin/"},
		{hosts: []string{"192.0.2.1"}, want: "http://192.0.2.1:8000/admin/"},
		{hosts: []string{"127.0.0.1"}, tls: 8443, want: "http://127.0.0.1:8000/admin/"},
		{hosts: []string{"0.0.0.0", "::"}, tls: 8443, want: "http://localhost:8000/admin/"},
		{hosts: []string{"192.0.2.1"}, tls: 8443, publicURL: "https://radio.example.com", want: "https://radio.example.com/admin/"},
	} {
		a := &answers{adminUser: "admin", hosts: tt.hosts, port: 8000, tlsPort: tt.tls, publicURL: tt.publicURL}
		if got := a.adminURL(); got != tt.want {
			t.Errorf("the address for %v with HTTPS port %d is %q, want %q", tt.hosts, tt.tls, got, tt.want)
		}
	}
}
