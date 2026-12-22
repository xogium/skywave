// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/admin/api"
	"github.com/xogium/skywave/internal/auth/authtest"
	"github.com/xogium/skywave/internal/eventually"
)

// stubAPI answers ctl's requests with canned JSON and records the last
// request it received.
type stubAPI struct {
	last struct {
		method, path, query, body, user, password, contentType string
	}
}

func (s *stubAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.last.method, s.last.path, s.last.query, s.last.body = r.Method, r.URL.Path, r.URL.RawQuery, string(body)
	s.last.user, s.last.password, _ = r.BasicAuth()
	s.last.contentType = r.Header.Get("Content-Type")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	answers := map[string]string{
		"/api/v1/status": `{"version": "v1.2.3", "started": "2026-01-02T03:04:05Z", "uptime_seconds": 3723, "listeners": 7, "max_listeners": 100, "mounts": 2}`,
		"/api/v1/mounts": `{"mounts": [
			{"path": "/live", "listed": true, "fallback": "/auto", "content_type": "audio/mpeg", "title": "Artist - Title",
			 "source": {"remote": "192.0.2.1:5000", "user_agent": "encoder/1", "content_type": "audio/mpeg", "connected_seconds": 65},
			 "playing_fallback": false, "listeners": 3, "max_listeners": 10},
			{"path": "/auto", "listed": false, "fallback": "", "content_type": "", "title": "", "source": null,
			 "playing_fallback": false, "listeners": 0, "max_listeners": 0},
			{"path": "/file", "listed": true, "fallback": "/auto", "fallback_file": "back.mp3", "content_type": "audio/mpeg", "title": "", "source": null,
			 "playing_fallback": true, "playing_fallback_file": true, "listeners": 1, "max_listeners": 0},
			{"path": "/both", "listed": true, "fallback": "/auto", "fallback_file": "back.mp3", "content_type": "audio/mpeg", "title": "", "source": null,
			 "playing_fallback": true, "playing_fallback_file": false, "listeners": 1, "max_listeners": 0}]}`,
		"/api/v1/mount": `{"path": "/live", "listed": true, "fallback": "", "content_type": "audio/mpeg", "title": "",
			"source": {"remote": "192.0.2.1:5000", "user_agent": "encoder/1", "connected_seconds": 5,
			"timing": {"audio_seconds": 4.5, "speed": 1.001, "burst_seconds": 0.25, "peak_burst_seconds": 1.5, "drift_ppm": 12.5, "jitter_ms": 3.25, "silence_seconds": 42.25},
			"srt": {"rtt_ms": 23.456, "latency_ms": 120, "packets_received": 5000, "packets_lost": 12, "packets_retransmitted": 11, "packets_dropped": 1}},
			"playing_fallback": false, "listeners": 0, "max_listeners": 0}`,
		"/api/v1/listeners":     `{"mount": "/live", "listeners": [{"id": 4, "remote": "192.0.2.10:40000", "user_agent": "player/1", "connected_seconds": 2, "bytes_sent": 1234}]}`,
		"/api/v1/kick-listener": `{"message": "The listener 4 was disconnected from /live."}`,
		"/api/v1/midroll":       `{"message": "The file ad.mp3 takes the place of the stream of /live for 20.0 seconds."}`,
		"/api/v1/metadata":      `{"message": "The title of /live was updated."}`,
		"/api/v1/reload": `{"message": "The configuration was reloaded.", "mounts_added": ["/a", "/b"], "mounts_listed": [], "mounts_removed": [],
			"mounts_kept": [], "buffer_pending": [], "fallback_switched": [], "listen_added": [], "listen_removed": ["192.0.2.1:8000"], "restart_pending": ["server.cache_dir"]}`,
	}
	switch {
	case r.URL.Path == "/api/v1/kill-source":
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"error": "The mount /live has no source."}`)
	case r.URL.Path == "/api/v1/move-listeners":
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = io.WriteString(w, `{"error": "Not reloaded.", "problems": ["The first.", "The second."]}`)
	case answers[r.URL.Path] != "":
		_, _ = io.WriteString(w, answers[r.URL.Path])
	default:
		http.NotFound(w, r)
	}
}

// runCtlAgainst runs skywave ctl with args against srv, with the
// password "pw" in the environment, and returns its status and output.
func runCtlAgainst(srv *httptest.Server, args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	env := func(k string) string {
		if k == passwordEnv {
			return "pw"
		}
		return ""
	}
	status := ctl(append([]string{"-server", srv.URL}, args...), env, srv.Client().Transport, &stdout, &stderr)
	return status, stdout.String(), stderr.String()
}

func TestCtlCommands(t *testing.T) {
	stub := &stubAPI{}
	srv := httptest.NewServer(stub)
	defer srv.Close()
	tests := []struct {
		args               []string
		method, path, sent string
		want               []string
	}{
		{[]string{"status"}, "GET", "/api/v1/status", "",
			[]string{"Skywave v1.2.3 has been running for 1h2m3s, since 2026-01-02T03:04:05Z.", "7 listeners are connected, of at most 100, across 2 mounts."}},
		{[]string{"mounts"}, "GET", "/api/v1/mounts", "",
			[]string{`/live, listed: source 192.0.2.1:5000 (encoder/1) connected for 1m5s; plays audio/mpeg; 3 listeners of at most 10; fallback /auto; title "Artist - Title".`,
				"/auto, created on the fly: no source; 0 listeners.",
				"/file, listed: no source, playing its fallback file back.mp3; plays audio/mpeg; 1 listeners; fallback /auto.",
				"/both, listed: no source, playing its fallback /auto; plays audio/mpeg; 1 listeners; fallback file back.mp3."}},
		{[]string{"mount", "/live"}, "GET", "/api/v1/mount", "mount=%2Flive",
			[]string{"Its source has sent 4.500 seconds of audio at 1.001 times real time; its burst is 0.250 seconds, at most 1.500 so far; its clock drifts by 12.5 ppm, with 3.2 ms of jitter; its latest 42.2 seconds of audio are digital silence.",
				"It streams over SRT with a round-trip time of 23.5 ms and a latency of 120 ms; of 5000 packets received, 12 were found missing, 11 arrived resent and 1 were dropped on arrival."}},
		{[]string{"listeners", "/live"}, "GET", "/api/v1/listeners", "mount=%2Flive",
			[]string{"/live has 1 listeners.", "Listener 4: 192.0.2.10:40000 (player/1), connected for 2s, 1234 bytes sent."}},
		{[]string{"kick", "/live", "4"}, "POST", "/api/v1/kick-listener", "id=4&mount=%2Flive",
			[]string{"The listener 4 was disconnected from /live."}},
		{[]string{"midroll", "/live"}, "POST", "/api/v1/midroll", "mount=%2Flive",
			[]string{"The file ad.mp3 takes the place of the stream of /live for 20.0 seconds."}},
		{[]string{"metadata", "/live", "A & B"}, "POST", "/api/v1/metadata", "mount=%2Flive&song=A+%26+B",
			[]string{"The title of /live was updated."}},
		{[]string{"reload"}, "POST", "/api/v1/reload", "",
			[]string{"The configuration was reloaded.", "Mounts added: /a, /b.", "Addresses no longer listened on: 192.0.2.1:8000.", "Waiting for the next start of Skywave: server.cache_dir."}},
	}
	for _, tt := range tests {
		t.Run(tt.args[0], func(t *testing.T) {
			status, out, errOut := runCtlAgainst(srv, tt.args...)
			if status != exitOK {
				t.Fatalf("status %d: %s", status, errOut)
			}
			sent := stub.last.query
			if tt.method == "POST" {
				sent = stub.last.body
				if stub.last.contentType != "application/x-www-form-urlencoded" {
					t.Errorf("Content-Type = %q", stub.last.contentType)
				}
			}
			if stub.last.method != tt.method || stub.last.path != tt.path || sent != tt.sent {
				t.Errorf("request = %s %s %q, want %s %s %q", stub.last.method, stub.last.path, sent, tt.method, tt.path, tt.sent)
			}
			if stub.last.user != "admin" || stub.last.password != "pw" {
				t.Errorf("credentials = %q %q", stub.last.user, stub.last.password)
			}
			for _, w := range tt.want {
				if !strings.Contains(out, w+"\n") {
					t.Errorf("output lacks %q:\n%s", w, out)
				}
			}
		})
	}
}

// TestPrintable checks that what a client calls itself cannot control the
// terminal that skywave ctl prints it on.
func TestPrintable(t *testing.T) {
	if got, want := printable("player\u009b31m é\x1b[2J\n\x7f"), "player\ufffd31m é\ufffd[2J\ufffd\ufffd"; got != want {
		t.Errorf("printable gives %q, want %q", got, want)
	}
	m := api.Mount{Path: "/live", ContentType: "audio/mpeg; x=\u009b", Source: &api.Source{Remote: "192.0.2.1:5000", UserAgent: "encoder\u009b"}}
	if got := describeMount(m); strings.ContainsRune(got, '\u009b') {
		t.Errorf("a mount is described as %q", got)
	}
}

func TestCtlJSON(t *testing.T) {
	srv := httptest.NewServer(&stubAPI{})
	defer srv.Close()
	status, out, _ := runCtlAgainst(srv, "-json", "status")
	if status != exitOK || !strings.Contains(out, `"version": "v1.2.3"`) || strings.Contains(out, "has been running") {
		t.Errorf("status %d, output:\n%s", status, out)
	}
}

// TestCtlNoRedirects checks that ctl does not follow a redirect, which
// would send the credentials on, and says why it stopped.
func TestCtlNoRedirects(t *testing.T) {
	var followed atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			followed.Store(true)
			return
		}
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	}))
	defer srv.Close()
	status, _, errOut := runCtlAgainst(srv, "status")
	if status != exitFailure || !strings.Contains(errOut, "redirect") || !strings.Contains(errOut, "/elsewhere") {
		t.Errorf("status %d, stderr %q", status, errOut)
	}
	if followed.Load() {
		t.Error("ctl followed the redirect")
	}
	if strings.Contains(errOut, "warning") {
		t.Errorf("ctl warned about a loopback address: %q", errOut)
	}
}

func TestLoopback(t *testing.T) {
	for host, want := range map[string]bool{"localhost": true, "127.0.0.1": true, "::1": true, "::ffff:127.0.0.1": true, "example.com": false, "192.0.2.1": false, "2001:db8::1": false} {
		if got := loopback(host); got != want {
			t.Errorf("loopback(%q) = %t, want %t", host, got, want)
		}
	}
}

func TestCtlRefused(t *testing.T) {
	srv := httptest.NewServer(&stubAPI{})
	defer srv.Close()
	status, _, errOut := runCtlAgainst(srv, "kill-source", "/live")
	if status != exitFailure || errOut != "The server refused the request with status 409: The mount /live has no source.\n" {
		t.Errorf("status %d, stderr %q", status, errOut)
	}
	status, _, errOut = runCtlAgainst(srv, "move", "/a", "/b")
	if status != exitFailure || !strings.Contains(errOut, "Problem: The first.\nProblem: The second.\n") {
		t.Errorf("status %d, stderr %q", status, errOut)
	}
	srv.Close()
	if status, _, errOut := runCtlAgainst(srv, "status"); status != exitFailure || !strings.Contains(errOut, "could not be reached") {
		t.Errorf("an unreachable server: status %d, stderr %q", status, errOut)
	}
}

func TestCtlUsage(t *testing.T) {
	noEnv := func(string) string { return "" }
	pwFile := filepath.Join(t.TempDir(), "pw")
	if err := os.WriteFile(pwFile, []byte("from-file\nsecond line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(t.TempDir(), "empty")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	long := filepath.Join(t.TempDir(), "long")
	if err := os.WriteFile(long, append(bytes.Repeat([]byte("x"), maxPasswordLen+1), '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		args []string
		want string
	}{
		{nil, "needs a command"},
		{[]string{"nope"}, `no command named "nope"`},
		{[]string{"kick", "/live"}, "takes 2 arguments (mount id), but was given 1"},
		{[]string{"mount"}, "takes 1 argument (path), but was given 0"},
		{[]string{"status", "now"}, "takes no arguments, but was given 1"},
		{[]string{"status", "-json"}, "takes flags before the command, but -json was given after status"},
		{[]string{"status"}, "no password was given"},
		{[]string{"-password-file", empty, "status"}, "is empty"},
		{[]string{"-password-file", long, "status"}, "is longer than 1024 bytes"},
		{[]string{"-password-file", pwFile, "-server", "ftp://example.com", "status"}, "-server must be a URL"},
	} {
		var stderr bytes.Buffer
		if got := ctl(tt.args, noEnv, http.DefaultTransport, io.Discard, &stderr); got != exitUsage || !strings.Contains(stderr.String(), tt.want) {
			t.Errorf("ctl %q = %d, %q; want %d and %q", tt.args, got, stderr.String(), exitUsage, tt.want)
		}
	}
	got, err := ctlPassword(pwFile, noEnv)
	if err != nil || got != "from-file" {
		t.Errorf("password from file = %q, %v", got, err)
	}
	var stdout bytes.Buffer
	if got := ctl([]string{"-h"}, noEnv, http.DefaultTransport, &stdout, &stdout); got != exitOK || !strings.Contains(stdout.String(), "kill-source mount: disconnect the mount's source.") {
		t.Errorf("ctl -h = %d, %q", got, stdout.String())
	}
	if u, err := serverURL("example.com:8000/"); err != nil || u.String() != "http://example.com:8000" {
		t.Errorf("serverURL without a scheme = %v, %v", u, err)
	}
}

func TestCtlAgainstServer(t *testing.T) {
	hash := authtest.Hash(t, "adminpw")
	addr := freeAddr(t)
	path := writeConfig(t, fmt.Sprintf("server.listen = [%q]\n[admin]\npassword_hash = %q\n", addr, hash))
	var logs lockedBuffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	status := make(chan int, 1)
	go func() { status <- serve(ctx, func() {}, make(chan os.Signal), path, true, &logs) }()
	eventually.True(t, 5*time.Second, "the server to serve", func() bool { return serves(addr) })

	env := func(k string) string {
		if k == passwordEnv {
			return "adminpw"
		}
		return ""
	}
	ctlRun := func(args ...string) (int, string) {
		var out bytes.Buffer
		got := ctl(append([]string{"-server", addr}, args...), env, http.DefaultTransport, &out, &out)
		return got, out.String()
	}
	if got, out := ctlRun("mounts"); got != exitOK || out != "There are no mounts.\n" {
		t.Errorf("mounts = %d %q", got, out)
	}
	rewriteConfig(t, path, fmt.Sprintf("server.listen = [%q]\n[admin]\npassword_hash = %q\n[[mount]]\npath = \"/live\"\n", addr, hash))
	if got, out := ctlRun("reload"); got != exitOK || !strings.Contains(out, "Mounts added: /live.") {
		t.Errorf("reload = %d %q", got, out)
	}
	if got, out := ctlRun("mounts"); got != exitOK || !strings.Contains(out, "/live, listed: no source; 0 listeners") {
		t.Errorf("mounts after the reload = %d %q", got, out)
	}
	if got, out := ctlRun("-user", "nobody", "status"); got != exitFailure || !strings.Contains(out, "status 401") {
		t.Errorf("a wrong user = %d %q", got, out)
	}
	cancel()
	if got := <-status; got != exitOK {
		t.Errorf("serve returned %d; logs:\n%s", got, logs.String())
	}
}
