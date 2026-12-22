// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build interop

package interop

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/eventually"
)

const password = "interop-secret"

// quickTimeout, in a mount's table, is for tests that go on once a source
// has left. On macOS, a source that closes its connection without having
// read the server's reply may leave it open on the server's side, since
// the system loses the reset that ends it. The server then notices after
// source_timeout, which is 10 seconds unless it is set.
const quickTimeout = "source_timeout = \"2s\"\n"

// need returns the path of tool, or skips or fails the test when it is
// not installed.
func need(t *testing.T, tool string) string {
	t.Helper()
	path, err := exec.LookPath(tool)
	if err == nil {
		return path
	}
	if slices.Contains(strings.Split(os.Getenv("SKYWAVE_INTEROP_REQUIRE"), ","), tool) {
		t.Fatalf("%s is required by SKYWAVE_INTEROP_REQUIRE but is not installed: %v", tool, err)
	}
	t.Skipf("%s is not installed", tool)
	return ""
}

// optional returns the path of tool, or "" when it is not installed;
// unlike need it does not skip the test, but it still fails when
// SKYWAVE_INTEROP_REQUIRE lists the tool.
func optional(t *testing.T, tool string) string {
	t.Helper()
	path, err := exec.LookPath(tool)
	if err == nil {
		return path
	}
	if slices.Contains(strings.Split(os.Getenv("SKYWAVE_INTEROP_REQUIRE"), ","), tool) {
		t.Fatalf("%s is required by SKYWAVE_INTEROP_REQUIRE but is not installed: %v", tool, err)
	}
	t.Logf("%s is not installed; skipping its checks", tool)
	return ""
}

// tempDir returns a directory for the test's files, as t.TempDir does. When
// the test fails, they are copied to a directory named after it under
// SKYWAVE_INTEROP_KEEP, if that is set, before they are removed.
func tempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	keep := os.Getenv("SKYWAVE_INTEROP_KEEP")
	if keep == "" {
		return dir
	}
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		// Each call of t.TempDir in a test gives another last element.
		// CI cannot store files whose names hold some characters.
		name := strings.Map(func(r rune) rune {
			if strings.ContainsRune(`":<>|*?\`, r) {
				return '_'
			}
			return r
		}, t.Name())
		to := filepath.Join(keep, filepath.FromSlash(name), filepath.Base(dir))
		if err := os.CopyFS(to, os.DirFS(dir)); err != nil {
			t.Logf("the test's files could not all be kept: %v", err)
			return
		}
		t.Logf("the test's files are kept in %s", to)
	})
	return dir
}

// lockedBuffer collects the server's log.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// server is a running skywave serve process.
type server struct {
	addr string
	logs *lockedBuffer
}

var (
	buildOnce sync.Once
	binary    string
	buildErr  error
)

// skywaveBinary builds the skywave command once per test run.
func skywaveBinary(t *testing.T) string {
	t.Helper()
	buildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "skywave-interop-")
		if err != nil {
			buildErr = err
			return
		}
		binary = filepath.Join(dir, "skywave")
		cmd := exec.CommandContext(context.Background(), "go", "build", "-o", binary, "github.com/xogium/skywave/cmd/skywave") //nolint:gosec // The output path is a temporary directory made here.
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			buildErr = fmt.Errorf("go build failed: %w\n%s", err, out)
		}
	})
	if buildErr != nil {
		t.Fatal(buildErr)
	}
	return binary
}

// freePort returns a loopback port that was free a moment ago.
func freePort(t *testing.T) int {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}

// startServer runs skywave serve with one mount per path, all with the
// same source password, until the test ends.
func startServer(t *testing.T, paths ...string) *server {
	t.Helper()
	var mounts strings.Builder
	for _, p := range paths {
		fmt.Fprintf(&mounts, "\n[[mount]]\npath = %q\n", p)
	}
	return startServerWith(t, mounts.String())
}

// startServerWith starts skywave serve like startServer, with extra added
// to the end of its configuration.
func startServerWith(t *testing.T, extra string) *server {
	t.Helper()
	return startServerAt(t, "127.0.0.1:"+strconv.Itoa(freePort(t)), extra)
}

// startServerAt starts skywave serve like startServerWith, listening on
// addr.
func startServerAt(t *testing.T, addr, extra string) *server {
	t.Helper()
	return startServerKeys(t, addr, "", extra)
}

// startServerKeys starts skywave serve like startServerAt, with
// serverKeys, whole lines, in the [server] table.
func startServerKeys(t *testing.T, addr, serverKeys, extra string) *server {
	t.Helper()
	bin := skywaveBinary(t)
	hashCmd := exec.CommandContext(context.Background(), bin, "hash-password") //nolint:gosec // bin is the skywave binary built by this test.
	hashCmd.Stdin = strings.NewReader(password + "\n")
	out, err := hashCmd.Output()
	if err != nil {
		t.Fatalf("skywave hash-password failed: %v", err)
	}
	hash := strings.TrimSpace(string(out))

	var cfg strings.Builder
	fmt.Fprintf(&cfg, "[server]\nlisten = [%q]\n%s\n[mount_defaults]\nsource_password_hash = %q\n", addr, serverKeys, hash)
	cfg.WriteString(extra)
	cfgPath := filepath.Join(tempDir(t), "skywave.toml")
	if err := os.WriteFile(cfgPath, []byte(cfg.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, bin, "serve", "-config", cfgPath) //nolint:gosec // bin is the skywave binary built by this test.
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 10 * time.Second
	logs := &lockedBuffer{}
	cmd.Stderr = logs
	if err := cmd.Start(); err != nil {
		t.Fatalf("could not start skywave serve: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		// After a cancellation Wait reports the context's error even
		// when the process exits cleanly, so the exit status decides.
		_ = cmd.Wait()
		if code := cmd.ProcessState.ExitCode(); code != 0 {
			t.Errorf("skywave serve exited with status %d after SIGINT, want 0", code)
		}
		if t.Failed() {
			t.Logf("server log:\n%s", logs.String())
			if err := os.WriteFile(filepath.Join(filepath.Dir(cfgPath), "server.log"), []byte(logs.String()), 0o600); err != nil {
				t.Logf("the server's log could not be written to a file: %v", err)
			}
		}
	})
	eventually.True(t, 10*time.Second, "skywave serve to listen", func() bool {
		return strings.Contains(logs.String(), "Listening for connections.")
	})
	return &server{addr: addr, logs: logs}
}

// startSource runs a source command until the test ends or it exits.
func startSource(t *testing.T, name string, args ...string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // name is a tool found by need; args are built by the test.
	var out lockedBuffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatalf("could not start %s: %v", name, err)
	}
	exited := make(chan error, 1)
	var at time.Time
	go func() {
		err := cmd.Wait()
		at = time.Now()
		exited <- err
	}()
	t.Cleanup(func() {
		// A tool that exited before the test stopped it is reported with
		// its exit status and the time, to compare with the server's log:
		// its stream ending early, or late, is otherwise hard to explain.
		var how string
		select {
		case err := <-exited:
			how = fmt.Sprintf("exited on its own (%v)", err)
			if err == nil {
				how = "exited on its own with status 0"
			}
			how += " at " + at.UTC().Format("2006-01-02T15:04:05.000Z")
			cancel()
		default:
			cancel()
			how = fmt.Sprintf("was stopped by the test (%v)", <-exited)
		}
		if t.Failed() {
			t.Logf("%s %s; its output:\n%s", name, how, out.String())
		}
	})
}

// waitSource waits until a source is connected to path: until a HEAD
// request for it succeeds.
func waitSource(t *testing.T, s *server, path string) {
	t.Helper()
	url := "http://" + s.addr + path
	eventually.True(t, 30*time.Second, "the source to connect to "+path, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodHead, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			return false
		}
		_ = r.Body.Close()
		return r.StatusCode == http.StatusOK
	})
}

// record connects a listener to path once the mount has a source, and
// saves what arrives within d to a file, whose path it returns.
func record(t *testing.T, s *server, path string, d time.Duration) string {
	t.Helper()
	waitSource(t, s, path)
	url := "http://" + s.addr + path
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("listener request for %s failed: %v", path, err)
	}
	defer resp.Body.Close() //nolint:errcheck // Read until the deadline; nothing to report on close.
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("listener got status %d for %s", resp.StatusCode, path)
	}
	file := filepath.Join(tempDir(t), "recording")
	f, err := os.Create(file) //nolint:gosec // The path is in the test's own temporary directory.
	if err != nil {
		t.Fatal(err)
	}
	n, err := io.Copy(f, resp.Body)
	if err != nil && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("listener stopped after %d bytes: %v", n, err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatalf("the listener received nothing from %s", path)
	}
	return file
}

// sourceLine waits for the server to log that a source connected to
// path, and returns that log line.
func sourceLine(t *testing.T, s *server, path string) string {
	t.Helper()
	var found string
	eventually.True(t, 5*time.Second, "the source to be logged", func() bool {
		sc := bufio.NewScanner(strings.NewReader(s.logs.String()))
		for sc.Scan() {
			line := sc.Text()
			if strings.Contains(line, "A source connected") && strings.Contains(line, "mount="+path+" ") {
				found = line
				return true
			}
		}
		return false
	})
	return found
}
