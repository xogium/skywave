// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build unix

// The rules are for Landlock and name Unix paths, which package filepath
// changes on Windows.

package sandbox

import (
	"slices"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/config"
)

// fakeEnv is an environment and a set of links for the rules to see.
func fakeEnv(vars, links map[string]string) Env {
	return Env{
		Getenv: func(name string) string { return vars[name] },
		EvalSymlinks: func(p string) (string, error) {
			if target, ok := links[p]; ok {
				return target, nil
			}
			return p, nil
		},
	}
}

func TestSystem(t *testing.T) {
	r := System(fakeEnv(map[string]string{
		"SSL_CERT_FILE": "/opt/certs/roots.pem",
		"SSL_CERT_DIR":  "/opt/certs/a:/opt/certs/b",
		"NOTIFY_SOCKET": "/run/systemd/notify",
	}, nil))
	for _, p := range []string{"/etc", "/usr/share/zoneinfo", "/proc/self/statm", "/opt/certs/roots.pem", "/opt/certs/a", "/opt/certs/b"} {
		if !slices.Contains(r.Read, p) {
			t.Errorf("System does not let the process read %s: %q", p, r.Read)
		}
	}
	if !slices.Equal(r.Write, []string{"/dev/null"}) {
		t.Errorf("System lets the process write %q, want /dev/null alone", r.Write)
	}
	if !slices.Equal(r.Sockets, []string{"/run/systemd/notify"}) {
		t.Errorf("System lets the process connect to %q", r.Sockets)
	}
	r = System(fakeEnv(nil, map[string]string{
		"/etc/resolv.conf": "/run/systemd/resolve/stub-resolv.conf",
		"/etc/hosts":       "/etc/hosts.d/hosts",
		"/etc/ssl/certs":   "/nix/store/certs",
	}))
	for _, p := range []string{"/run/systemd/resolve", "/nix/store/certs"} {
		if !slices.Contains(r.Read, p) {
			t.Errorf("System does not let the process read %s, where a link in /etc leads: %q", p, r.Read)
		}
	}
	if slices.Contains(r.Read, "/etc/hosts.d") {
		t.Errorf("System lists a directory already beneath /etc: %q", r.Read)
	}
	if r := System(fakeEnv(map[string]string{"NOTIFY_SOCKET": "@/org/example/notify"}, nil)); len(r.Sockets) != 0 {
		t.Errorf("an abstract NOTIFY_SOCKET gave the socket rules %q", r.Sockets)
	}
}

func TestServe(t *testing.T) {
	cfg := &config.Config{}
	cfg.Server.StateDir = "/var/lib/skywave"
	cfg.Server.CacheDir = "/var/cache/skywave"
	cfg.TLS.Certificates = []config.Certificate{{CertificateFile: "/etc/skywave/example.com.crt", KeyFile: "/srv/keys/example.com.key"}}
	cfg.Mounts = []config.Mount{{Path: "/live", FallbackFile: "/srv/music/loop.ogg", MidrollFiles: []string{"/srv/ads/one.ogg"}}}
	links := map[string]string{
		"/etc/skywave/skywave.toml": "/srv/config/skywave.toml",
		"/srv/music/loop.ogg":       "/srv/library/loop.ogg",
	}
	env := fakeEnv(nil, links)

	r := Serve(cfg, "/etc/skywave/skywave.toml", env)
	for _, p := range []string{"/etc", "/etc/skywave", "/srv/config", "/srv/keys", "/srv/music", "/srv/library", "/srv/ads"} {
		if !slices.Contains(r.Read, p) {
			t.Errorf("serve may not read %s: %q", p, r.Read)
		}
	}
	if want := []string{"/dev/null", "/var/lib/skywave"}; !slices.Equal(r.Write, want) {
		t.Errorf("serve may write %q, want %q, with no mount keeping its rewind on disk", r.Write, want)
	}
	cfg.Mounts[0].HLS, cfg.Mounts[0].HLSRewind, cfg.Mounts[0].HLSRewindStorage = true, config.Duration(time.Minute), config.StorageDisk
	r = Serve(cfg, "/etc/skywave/skywave.toml", env)
	if want := []string{"/dev/null", "/var/cache/skywave", "/var/lib/skywave"}; !slices.Equal(r.Write, want) {
		t.Errorf("serve may write %q, want %q", r.Write, want)
	}

	// A configuration may not open the root directory, whether a
	// setting names it or a file lies directly in it.
	wide := &config.Config{}
	wide.Server.StateDir = "/"
	wide.Admin.EditConfig = true
	wide.Mounts = []config.Mount{{Path: "/live", FallbackFile: "/loop.ogg"}}
	r = Serve(wide, "/skywave.toml", fakeEnv(map[string]string{"SSL_CERT_DIR": "/"}, nil))
	if slices.Contains(r.Read, "/") || slices.Contains(r.Write, "/") {
		t.Errorf("a configuration opened the root directory: read %q, write %q", r.Read, r.Write)
	}

	cfg.Admin.EditConfig = true
	r = Serve(cfg, "/etc/skywave/skywave.toml", env)
	if !slices.Contains(r.Write, "/etc/skywave") || slices.Contains(r.Write, "/srv/config") {
		t.Errorf("with edit_config, serve may write %q, want the directory of the link and not of the file it leads to", r.Write)
	}
	if slices.Contains(r.Read, "/etc/skywave") {
		t.Errorf("a directory that serve may write is listed for reading too: %q", r.Read)
	}
}

func TestClean(t *testing.T) {
	r := Rules{
		Read:  []string{"/b", "/a/../b", "/c", "", "/d/"},
		Write: []string{"/c", "/c"},
	}.clean()
	if want := []string{"/b", "/d"}; !slices.Equal(r.Read, want) {
		t.Errorf("Read is %q, want %q", r.Read, want)
	}
	if want := []string{"/c"}; !slices.Equal(r.Write, want) {
		t.Errorf("Write is %q, want %q", r.Write, want)
	}
}

func TestGaps(t *testing.T) {
	present := map[string]bool{
		"/etc": true, "/etc/skywave": true, "/srv/music": true, "/srv/music/new": true,
		"/srv/other": true, "/var/lib/skywave": true, "/var/lib/elsewhere": true, "/run/notify": true,
	}
	exists := func(p string) bool { return present[p] }
	allowed := Rules{
		Read:    []string{"/etc", "/srv/music", "/usr/share/zoneinfo"},
		Write:   []string{"/var/lib/skywave"},
		Sockets: []string{"/run/notify"},
	}.Existing(exists)
	if slices.Contains(allowed.Read, "/usr/share/zoneinfo") {
		t.Errorf("Existing kept a missing entry: %q", allowed.Read)
	}
	gaps := allowed.Gaps(Rules{
		Read:    []string{"/etc/skywave", "/srv/music/new", "/srv/other", "/var/lib/skywave", "/usr/share/zoneinfo", "/srv/missing"},
		Write:   []string{"/var/lib/skywave", "/var/lib/elsewhere", "/etc/skywave"},
		Sockets: []string{"/run/notify"},
	}, exists)
	want := []Gap{{Path: "/srv/other"}, {Path: "/var/lib/elsewhere", Write: true}, {Path: "/etc/skywave", Write: true}}
	if !slices.Equal(gaps, want) {
		t.Errorf("Gaps returned %+v, want %+v", gaps, want)
	}
	if !beneath("/a/b", "/") || beneath("/ab", "/a") || !beneath("/a", "/a") {
		t.Error("beneath is wrong about the root, a shared prefix or the directory itself")
	}
}

func TestCommand(t *testing.T) {
	env := fakeEnv(nil, map[string]string{"/home/me/key": "/srv/keys/key"})
	r := Command(env, []string{"/home/me/key"}, []string{"/home/me/out"})
	for _, p := range []string{"/etc", "/home/me/key", "/srv/keys/key"} {
		if !slices.Contains(r.Read, p) {
			t.Errorf("Command does not let the command read %s: %q", p, r.Read)
		}
	}
	if want := []string{"/dev/null", "/home/me/out"}; !slices.Equal(r.Write, want) {
		t.Errorf("Command lets the command write %q, want %q", r.Write, want)
	}
}

func TestCheck(t *testing.T) {
	cfg := &config.Config{}
	cfg.Server.StateDir = "/var/lib/skywave"
	cfg.Admin.EditConfig = true
	cfg.Mounts = []config.Mount{{Path: "/live", FallbackFile: "/srv/music/loop.ogg"}}
	env := fakeEnv(nil, map[string]string{"/etc/skywave/skywave.toml": "/srv/config/skywave.toml"})
	r := Check(cfg, "/etc/skywave/skywave.toml", env, true)
	if !slices.Equal(r.Write, []string{"/dev/null"}) {
		t.Errorf("check may write %q, want /dev/null alone", r.Write)
	}
	for _, p := range []string{"/etc/skywave", "/srv/config", "/srv/music", "/var/lib/skywave"} {
		if !slices.Contains(r.Read, p) {
			t.Errorf("check may not read %s: %q", p, r.Read)
		}
	}
	r = Check(cfg, "/etc/skywave/skywave.toml", env, false)
	if slices.Contains(r.Read, "/srv/music") || !slices.Contains(r.Read, "/srv/config") {
		t.Errorf("check -no-files may read %q, want the configuration's directories and not the mounts'", r.Read)
	}
}
