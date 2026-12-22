// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"bufio"
	"context"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/auth/authtest"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/eventually"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/observe/observetest"
	"github.com/xogium/skywave/internal/state"
)

// freeAddr returns a loopback address whose port was free a moment ago.
func freeAddr(t *testing.T) string {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

// reloadable writes a configuration file listening on addr, with extra
// TOML after the [server] keys, and returns a server for it that can
// reload, with the file's path.
func reloadable(t *testing.T, logs *observetest.Logs, addr, extra string) (*Server, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "skywave.toml")
	writeTOML(t, path, addr, extra)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(cfg, observe.NewLogger(logs, observe.Options{}), Options{ConfigPath: path})
	if err != nil {
		t.Fatal(err)
	}
	return s, path
}

// writeTOML writes a configuration listening on the addresses in
// listen, a TOML array's contents, with extra after the [server] keys.
func writeTOML(t *testing.T, path, listen, extra string) {
	t.Helper()
	content := fmt.Sprintf("[server]\nlisten = [%s]\nshutdown_timeout = \"2s\"\n%s\n[mount_defaults]\nsource_password_hash = %q\n", listen, extra, testHash)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// request sends a GET request for target with a header of headerBytes
// bytes on c and returns the response's status.
func request(t *testing.T, c net.Conn, br *bufio.Reader, headerBytes int) int {
	t.Helper()
	if _, err := fmt.Fprintf(c, "GET /nothing HTTP/1.1\r\nHost: example.com\r\nX-Pad: %s\r\n\r\n", strings.Repeat("a", headerBytes)); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func TestReloadHeaderLimitAppliesToNewConnections(t *testing.T) {
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := fmt.Sprintf("%q", freeAddr(t))
	s, path := reloadable(t, &logs, a, "")
	addrs, done := start(ctx, t, s)
	addr := addrs[0].String()

	var d net.Dialer
	old, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = old.Close() }() // Test cleanup.
	oldReader := bufio.NewReader(old)
	if got := request(t, old, oldReader, 100); got != http.StatusNotFound {
		t.Fatalf("status %d before the reload", got)
	}

	writeTOML(t, path, a, "max_header_bytes = 1024")
	if _, err := s.Reload(ctx); err != nil {
		t.Fatal(err)
	}

	// The open connection keeps the limit it was accepted with.
	if got := request(t, old, oldReader, 8000); got != http.StatusNotFound {
		t.Errorf("a large header on the open connection got %d, want 404", got)
	}
	fresh, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fresh.Close() }() // Test cleanup.
	if got := request(t, fresh, bufio.NewReader(fresh), 8000); got != http.StatusRequestHeaderFieldsTooLarge {
		t.Errorf("a large header on a new connection got %d, want 431", got)
	}

	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v", err)
	}
}

func TestReloadRejectedWhole(t *testing.T) {
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := fmt.Sprintf("%q", freeAddr(t))
	s, path := reloadable(t, &logs, a, "")
	_, done := start(ctx, t, s)

	var lc net.ListenConfig
	busy, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = busy.Close() }() // Test cleanup.
	writeTOML(t, path, fmt.Sprintf(`%s, %q`, a, busy.Addr().String()), "[[mount]]\npath = \"/added\"")
	_, err = s.Reload(ctx)
	var rej *RejectedError
	if !errors.As(err, &rej) || len(rej.Problems) != 1 || !strings.Contains(rej.Problems[0], busy.Addr().String()) {
		t.Fatalf("Reload = %v, want a rejection naming %s", err, busy.Addr())
	}
	if s.mounts.Lookup("/added") != nil {
		t.Error("a rejected reload added a mount")
	}
	if !strings.Contains(logs.String(), "id=SW-RELOAD-REJECTED") {
		t.Errorf("logs lack SW-RELOAD-REJECTED:\n%s", logs.String())
	}

	// A configuration with problems is rejected the same way.
	if err := os.WriteFile(path, []byte("[server]\nlisten = []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Reload(ctx); !errors.As(err, &rej) || len(rej.Problems) == 0 {
		t.Errorf("Reload of an invalid file = %v", err)
	}

	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v", err)
	}
	reloadCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	writeTOML(t, path, a, "")
	if _, err := s.Reload(reloadCtx); !errors.Is(err, ErrNotRunning) {
		t.Errorf("Reload after Run returned = %v, want ErrNotRunning", err)
	}
}

// TestReloadRejectedReleasesAddresses checks that a reload whose HTTP/3
// or SRT address is taken says so and leaves none of the other addresses
// it added bound, so that a reload with a free one then applies.
func TestReloadRejectedReleasesAddresses(t *testing.T) {
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first, plain, secure, srtAddr := freeAddr(t), freeAddr(t), freeTCPAndUDPAddr(t), freeTCPAndUDPAddr(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "skywave.toml")
	certs := certTable(t, dir, "a", x509.NewCertPool(), "stream.example.com")
	write := func() {
		writeTOML(t, path, fmt.Sprintf("%q, %q", first, plain), fmt.Sprintf(
			"[[server.listener]]\naddress = %q\ntls = true\nhttp3 = true\n[[server.srt]]\naddress = %q\n", secure, srtAddr)+certs)
	}
	writeTOML(t, path, fmt.Sprintf("%q", first), certs)
	s := serverAt(t, &logs, path)
	_, done := start(ctx, t, s)

	var lc net.ListenConfig
	for _, tc := range []struct{ busy, want string }{
		{secure, "Skywave could not take HTTP/3 on " + secure + ", which the configuration gives http3: "},
		{srtAddr, "Skywave could not take SRT sources on " + srtAddr + ", added to the configuration: "},
	} {
		busy, err := lc.ListenPacket(ctx, "udp", tc.busy)
		if err != nil {
			t.Fatal(err)
		}
		write()
		_, err = s.Reload(ctx)
		_ = busy.Close() // Closing it only frees the address.
		var rej *RejectedError
		if !errors.As(err, &rej) || len(rej.Problems) != 1 || !strings.HasPrefix(rej.Problems[0], tc.want) {
			t.Fatalf("Reload = %v, want a rejection starting with %q", err, tc.want)
		}
		for _, addr := range []string{plain, secure} {
			ln, err := lc.Listen(ctx, "tcp", addr)
			if err != nil {
				t.Errorf("a rejected reload left the TCP address %s bound: %v", addr, err)
				continue
			}
			_ = ln.Close() // Closing it only frees the address.
		}
		for _, addr := range []string{secure, srtAddr} {
			pc, err := lc.ListenPacket(ctx, "udp", addr)
			if err != nil {
				t.Errorf("a rejected reload left the UDP address %s bound: %v", addr, err)
				continue
			}
			_ = pc.Close() // Closing it only frees the address.
		}
	}
	applied, err := s.Reload(ctx)
	if err != nil {
		t.Fatalf("Reload with every address free = %v", err)
	}
	if want := []string{plain, secure}; !slices.Equal(applied.ListenAdded, want) {
		t.Errorf("the reload added %q, want %q", applied.ListenAdded, want)
	}

	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v", err)
	}
}

func TestReloadMountsAndAdmin(t *testing.T) {
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := fmt.Sprintf("%q", freeAddr(t))
	s, path := reloadable(t, &logs, a, "")
	addrs, done := start(ctx, t, s)

	writeTOML(t, path, a, fmt.Sprintf("[admin]\npassword_hash = %q\n[[mount]]\npath = \"/added\"", testHash))
	got, err := s.Reload(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Mounts.Added) != 1 || s.mounts.Lookup("/added") == nil {
		t.Errorf("Reloaded = %+v", got)
	}
	// The administrator now exists, so the API asks for credentials
	// instead of refusing with 403.
	resp, err := http.Get("http://" + addrs[0].String() + "/api/v1/status") //nolint:noctx // Short-lived test request.
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("status %d after adding an administrator, want 401", resp.StatusCode)
	}
	if !strings.Contains(logs.String(), "The configuration was reloaded.") || !strings.Contains(logs.String(), "mounts_added=[/added]") {
		t.Errorf("logs lack the reload:\n%s", logs.String())
	}

	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v", err)
	}
}

// TestConcurrentReloadsApplyNewestFile checks that when two reloads
// overlap, the server ends up running the newest version of the file:
// a reload that read the file before it changed must not be applied
// after one that read it since.
func TestConcurrentReloadsApplyNewestFile(t *testing.T) {
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := fmt.Sprintf("%q", freeAddr(t))
	s, path := reloadable(t, &logs, a, "")
	// The first reload waits after reading the file until released;
	// later ones go straight on.
	var calls atomic.Int32
	loaded, release := make(chan struct{}), make(chan struct{})
	s.afterLoad = func() {
		if calls.Add(1) == 1 {
			close(loaded)
			<-release
		}
	}
	_, done := start(ctx, t, s)

	writeTOML(t, path, a, "[[mount]]\npath = \"/first\"")
	older := make(chan error, 1)
	go func() {
		_, err := s.Reload(ctx)
		older <- err
	}()
	select {
	case <-loaded:
	case <-time.After(5 * time.Second):
		t.Fatal("the first reload did not read the file within 5 seconds")
	}

	writeTOML(t, path, a, "[[mount]]\npath = \"/second\"")
	newer := make(chan error, 1)
	go func() {
		_, err := s.Reload(ctx)
		newer <- err
	}()
	// Let the newer reload finish if it can before the older one goes
	// on; with reloads applied in turn, it waits for the older one.
	select {
	case err := <-newer:
		newer <- err
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	for _, ch := range []chan error{older, newer} {
		select {
		case err := <-ch:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("a reload did not finish within 5 seconds")
		}
	}

	if s.mounts.Lookup("/second") == nil || s.mounts.Lookup("/first") != nil {
		t.Errorf("after both reloads, /second exists: %t, /first exists: %t; want the newest file's mount only\n%s",
			s.mounts.Lookup("/second") != nil, s.mounts.Lookup("/first") != nil, logs.String())
	}

	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v", err)
	}
}

func TestReloadByAPI(t *testing.T) {
	hash := authtest.Hash(t, "adminpw")
	admin := fmt.Sprintf("[admin]\npassword_hash = %q", hash)
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := fmt.Sprintf("%q", freeAddr(t))
	s, path := reloadable(t, &logs, a, admin)
	addrs, done := start(ctx, t, s)
	post := func() (int, string) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addrs[0].String()+"/api/v1/reload", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.SetBasicAuth("admin", "adminpw")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }() // Test cleanup.
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(body)
	}

	writeTOML(t, path, a, admin+"\n[[mount]]\npath = \"/viaapi\"")
	if status, body := post(); status != http.StatusOK || !strings.Contains(body, `"/viaapi"`) {
		t.Errorf("reload = %d %s", status, body)
	}
	if s.mounts.Lookup("/viaapi") == nil {
		t.Error("the reload did not add the mount")
	}
	writeTOML(t, path, a, admin+"\nlisten_typo = 1")
	if status, body := post(); status != http.StatusUnprocessableEntity || !strings.Contains(body, "listen_typo") {
		t.Errorf("rejected reload = %d %s", status, body)
	}

	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v", err)
	}
}

// TestReloadClosesPendingConnections checks that a connection still
// waiting to send its PROXY header on an address that a reload removes
// is closed with the address, rather than left open until
// read_header_timeout or for good.
func TestReloadClosesPendingConnections(t *testing.T) {
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	kept, removed := fmt.Sprintf("%q", freeAddr(t)), freeAddr(t)
	listener := fmt.Sprintf("read_header_timeout = \"60s\"\nproxy_protocol_from = [\"127.0.0.0/8\"]\n\n[[server.listener]]\naddress = %q\nproxy_protocol = true\n", removed)
	s, path := reloadable(t, &logs, kept, listener)
	_, done := start(ctx, t, s)

	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", removed)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }() // Test cleanup; the server closes it first.
	// Give the accept loop time to take the connection and start
	// reading its PROXY header.
	time.Sleep(100 * time.Millisecond)

	writeTOML(t, path, kept, "")
	if _, err := s.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	// A close or a reset ends the read; only the deadline would mean the
	// connection was left open.
	var ne net.Error
	if _, err := c.Read(make([]byte, 1)); err == nil || (errors.As(err, &ne) && ne.Timeout()) {
		t.Errorf("reading the pending connection after its address was removed gave %v, want it closed", err)
	}

	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v", err)
	}
}

func TestStateDirectory(t *testing.T) {
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := filepath.Join(t.TempDir(), "state")
	a := fmt.Sprintf("%q", freeAddr(t))
	s, path := reloadable(t, &logs, a, fmt.Sprintf("state_dir = %q", dir))
	// The directory is made by the first change to the state, not at
	// the start.
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the server made its state directory before storing anything in it: %v", err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	_, done := start(ctx, t, s)

	// A state file that cannot be used rejects the reload.
	if err := os.WriteFile(filepath.Join(dir, state.FileName), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	var rej *RejectedError
	if _, err := s.Reload(ctx); !errors.As(err, &rej) || len(rej.Problems) != 1 || !strings.Contains(rej.Problems[0], "state.json is not valid") {
		t.Errorf("Reload with a broken state file = %v", err)
	}
	// So does require_two_step without a state directory.
	writeTOML(t, path, a, "[admin]\nrequire_two_step = true")
	if _, err := s.Reload(ctx); !errors.As(err, &rej) || !strings.Contains(strings.Join(rej.Problems, " "), "admin.require_two_step needs server.state_dir") {
		t.Errorf("Reload with require_two_step alone = %v", err)
	}
	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v", err)
	}

	// And it stops the start.
	writeTOML(t, path, a, fmt.Sprintf("state_dir = %q", dir))
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New(cfg, observe.NewLogger(&logs, observe.Options{}), Options{ConfigPath: path}); err == nil {
		t.Error("a server started with a broken state file")
	}
}

// TestReloadOutcomeWithoutCaller checks that a reload is logged and
// counted although whoever asked for it left before it was done.
func TestReloadOutcomeWithoutCaller(t *testing.T) {
	for _, tt := range []struct{ name, tables, log string }{
		{"applied", "[[mount]]\npath = \"/added\"", "The configuration was reloaded."},
		{"rejected", "[[mount]]\npath = \"no slash\"", "SW-RELOAD-REJECTED"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var logs observetest.Logs
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			a := fmt.Sprintf("%q", freeAddr(t))
			s, path := reloadable(t, &logs, a, "")
			_, done := start(ctx, t, s)
			writeTOML(t, path, a, tt.tables)
			// The request is made as Reload makes it, and its reply is
			// never read.
			s.reloads <- reloadRequest{reply: make(chan reloadReply, 1)}
			eventually.True(t, 5*time.Second, "the outcome to be logged", func() bool { return strings.Contains(logs.String(), tt.log) })
			if n := s.counters.ReloadsApplied.Load() + s.counters.ReloadsRejected.Load(); n != 1 {
				t.Errorf("%d reloads were counted, want 1", n)
			}
			cancel()
			if err := wait(t, done); err != nil {
				t.Errorf("Run returned %v", err)
			}
		})
	}
}

// TestReloadWarnsOfKeysKept checks that a reload that changes a password
// says when its account has keys, which still work, and only then.
func TestReloadWarnsOfKeysKept(t *testing.T) {
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := filepath.Join(t.TempDir(), "state")
	st, err := state.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	add := func(role string, passkeys ...bool) {
		t.Helper()
		if err := st.UpdateKeys(role, func(*state.Keys) (*state.Keys, bool, error) {
			k := &state.Keys{UserID: base64.RawURLEncoding.EncodeToString([]byte("the user of " + role + " here"))}
			for i, passkey := range passkeys {
				id := base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, "key %d of %s", i, role))
				k.Keys = append(k.Keys, state.Key{ID: id, PublicKey: id, Name: "Key", Passkey: passkey, Added: time.Now()})
			}
			return k, true, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	add(state.AdminRole, true, false, false)
	add("/live", true)
	other := authtest.Hash(t, "another password")
	a := fmt.Sprintf("%q", freeAddr(t))
	extra := func(admin, source string) string {
		return fmt.Sprintf("state_dir = %q\n[admin]\npassword_hash = %q\n[[mount]]\npath = \"/live\"\nsource_password_hash = %q\n[[mount]]\npath = \"/other\"\nsource_password_hash = %q", dir, admin, source, source)
	}
	s, path := reloadable(t, &logs, a, extra(testHash, testHash))
	_, done := start(ctx, t, s)
	for _, c := range []struct{ admin, source, want, mount string }{
		{testHash, testHash, "", ""},
		{other, testHash, "The password of the administrator changed", "passkeys=1 security_keys=2"},
		{other, other, "The password of the mount's source user changed", "passkeys=1 security_keys=0"},
	} {
		writeTOML(t, path, a, extra(c.admin, c.source))
		before := len(logs.String())
		if _, err := s.Reload(ctx); err != nil {
			t.Fatal(err)
		}
		got := logs.String()[before:]
		n := strings.Count(got, "SW-WEB-KEYS-KEPT")
		if c.want == "" && n != 0 || c.want != "" && (n != 1 || !strings.Contains(got, c.want) || !strings.Contains(got, c.mount)) {
			t.Errorf("a reload logged %d warnings, want %q with %q alone:\n%s", n, c.want, c.mount, got)
		}
	}
	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v", err)
	}
}

// TestReloadReportsMissingState checks that a state file which disappeared
// before a reload is reported, although the reload opens it anew.
func TestReloadReportsMissingState(t *testing.T) {
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := filepath.Join(t.TempDir(), "state")
	st, err := state.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	secret, err := auth.NewTOTPSecret()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateTOTP(state.AdminRole, func(*state.TOTP) (*state.TOTP, bool, error) {
		return &state.TOTP{Secret: auth.EncodeTOTPSecret(secret)}, true, nil
	}); err != nil {
		t.Fatal(err)
	}
	a := fmt.Sprintf("%q", freeAddr(t))
	s, _ := reloadable(t, &logs, a, fmt.Sprintf("state_dir = %q", dir))
	_, done := start(ctx, t, s)
	if _, err := s.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logs.String(), "SW-STATE-MISSING") {
		t.Errorf("a state file that is there was reported missing:\n%s", logs.String())
	}
	if err := os.Remove(st.Path()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := s.Reload(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if n := strings.Count(logs.String(), "SW-STATE-MISSING"); n != 1 {
		t.Errorf("the missing state file was reported %d times over two reloads, want 1:\n%s", n, logs.String())
	}
	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v", err)
	}
}
