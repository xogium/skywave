// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build darwin || linux || freebsd

package server

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/observe"
)

const (
	// envFileLimitChild makes TestFileLimitChild run a server.
	envFileLimitChild = "SKYWAVE_TEST_FILE_LIMIT_CHILD"
	// childFileLimit is the open-file limit the child server runs with.
	childFileLimit = 160
)

// TestFileLimit runs a server in a child process with a low open-file
// limit, so that the connections this process opens to it do not count
// against the same limit, and checks how it behaves at the limit: it
// refuses connections beyond its cap and keeps serving the others, and
// when it truly runs out of descriptors, it keeps serving the
// connections it has and accepts new ones once descriptors are free
// again.
func TestFileLimit(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestFileLimitChild$", "-test.timeout=0") //nolint:gosec // Runs this test binary.
	cmd.Env = append(os.Environ(), envFileLimitChild+"=1")
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = stdin.Close() // Tells the child to stop.
		_ = cmd.Wait()    // The child's result is checked through its output.
	}()
	child := newChildOutput(stdout)
	addr := strings.TrimPrefix(child.waitFor(t, "addr="), "addr=")

	// Fill the cap: the open-file limit less the reserved descriptors and
	// the one socket.
	capacity := childFileLimit - reservedFiles - 1
	conns := make([]*keptConn, 0, capacity)
	defer func() {
		for _, c := range conns {
			_ = c.Close() // Test cleanup.
		}
	}()
	for range capacity {
		c := dialKept(ctx, t, addr)
		if got := c.health(t); got != http.StatusOK {
			t.Fatalf("connection %d of %d got status %d, want 200", len(conns)+1, capacity, got)
		}
		conns = append(conns, c)
	}
	over := dialKept(ctx, t, addr)
	if _, err := over.request(); err == nil {
		t.Error("a connection beyond the cap was served")
	}
	_ = over.Close() // Refused already.
	child.waitFor(t, "id=SW-CONNECTION-LIMIT")
	if got := conns[0].health(t); got != http.StatusOK {
		t.Errorf("an open connection got %d at the cap, want 200", got)
	}

	// Free some room, then take every descriptor the child has left, so
	// that accepting fails.
	// Each connection is waited for, since a descriptor that the child
	// frees after taking the rest would let it accept.
	for _, c := range conns[len(conns)-20:] {
		c.finish(t)
	}
	conns = conns[:len(conns)-20]
	if _, err := fmt.Fprintln(stdin, "eat"); err != nil {
		t.Fatal(err)
	}
	child.waitFor(t, "ate ")
	waiting := dialKept(ctx, t, addr)
	defer func() { _ = waiting.Close() }() // Test cleanup.
	if err := waiting.send(); err != nil {
		t.Fatal(err)
	}
	child.waitFor(t, "id=SW-ACCEPT-FAILED")
	if got := conns[0].health(t); got != http.StatusOK {
		t.Errorf("an open connection got %d with no descriptors left, want 200", got)
	}
	if _, err := fmt.Fprintln(stdin, "free"); err != nil {
		t.Fatal(err)
	}
	child.waitFor(t, "freed")
	// Linux keeps the connection that could not be accepted in the
	// queue, so it is served once descriptors are free again; macOS
	// drops it. Either way, a new connection is accepted and served.
	fresh := dialKept(ctx, t, addr)
	defer func() { _ = fresh.Close() }() // Test cleanup.
	if got := fresh.health(t); got != http.StatusOK {
		t.Errorf("a new connection got %d once descriptors were free, want 200", got)
	}
	child.waitFor(t, "id=SW-ACCEPT-RECOVERED")
}

// TestFileLimitChild is the server TestFileLimit starts; it does
// nothing unless run as that child. It lowers its open-file limit, runs
// a server, prints its address and log, and on the lines "eat" and
// "free" on its standard input opens /dev/null until no descriptor is
// left, or closes those again. It stops at the end of its input.
func TestFileLimitChild(t *testing.T) {
	if os.Getenv(envFileLimitChild) == "" {
		t.Skip("run by TestFileLimit")
	}
	var rl syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &rl); err != nil {
		t.Fatal(err)
	}
	rl.Cur = childFileLimit
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &rl); err != nil {
		t.Fatal(err)
	}
	out := &lockedWriter{w: os.Stdout}
	cfg := testConfig(1)
	cfg.Server.MaxConnectionsPerAddress = 0
	cfg.Server.MaxListenersPerAddress = 0
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addrs, done := start(ctx, t, mustNew(t, cfg, observe.NewLogger(out, observe.Options{})))
	if _, err := fmt.Fprintf(out, "addr=%s\n", addrs[0]); err != nil {
		t.Fatal(err)
	}
	var eaten []*os.File
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		switch in.Text() {
		case "eat":
			for {
				f, err := os.Open(os.DevNull)
				if err != nil {
					if !errors.Is(err, syscall.EMFILE) {
						t.Fatal(err)
					}
					break
				}
				eaten = append(eaten, f)
			}
			if _, err := fmt.Fprintf(out, "ate %d\n", len(eaten)); err != nil {
				t.Fatal(err)
			}
		case "free":
			for _, f := range eaten {
				if err := f.Close(); err != nil {
					t.Fatal(err)
				}
			}
			eaten = nil
			if _, err := fmt.Fprintln(out, "freed"); err != nil {
				t.Fatal(err)
			}
		}
	}
	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v", err)
	}
}

// lockedWriter serializes writes to w.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// childOutput collects the lines a child process writes.
type childOutput struct {
	lines chan string
	seen  []string
}

func newChildOutput(r io.Reader) *childOutput {
	c := &childOutput{lines: make(chan string, 1024)}
	go func() {
		s := bufio.NewScanner(r)
		for s.Scan() {
			c.lines <- s.Text()
		}
		close(c.lines)
	}()
	return c
}

// waitFor returns the first line, from those not yet returned, that
// contains want, failing t after 10 seconds or at the end of output.
func (c *childOutput) waitFor(t *testing.T, want string) string {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case line, ok := <-c.lines:
			if !ok {
				t.Fatalf("the child ended without writing %q; it wrote:\n%s", want, strings.Join(c.seen, "\n"))
			}
			c.seen = append(c.seen, line)
			if strings.Contains(line, want) {
				return line
			}
		case <-timeout:
			t.Fatalf("the child did not write %q within 10 seconds; it wrote:\n%s", want, strings.Join(c.seen, "\n"))
		}
	}
}

// keptConn is a keep-alive HTTP/1.1 connection to the child server.
type keptConn struct {
	net.Conn
	br *bufio.Reader
}

func dialKept(ctx context.Context, t *testing.T, addr string) *keptConn {
	t.Helper()
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	return &keptConn{Conn: c, br: bufio.NewReader(c)}
}

// send writes a request for /health.
func (c *keptConn) send() error {
	_, err := io.WriteString(c, "GET /health HTTP/1.1\r\nHost: example.com\r\n\r\n")
	return err
}

// request sends a request for /health and returns the status.
func (c *keptConn) request() (int, error) {
	if err := c.send(); err != nil {
		return 0, err
	}
	if err := c.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return 0, err
	}
	resp, err := http.ReadResponse(c.br, nil)
	if err != nil {
		return 0, err
	}
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		return 0, err
	}
	return resp.StatusCode, resp.Body.Close()
}

// finish closes the connection once the server has closed its side.
func (c *keptConn) finish(t *testing.T) {
	t.Helper()
	tcp, ok := c.Conn.(*net.TCPConn)
	if !ok {
		t.Fatalf("the connection is a %T", c.Conn)
	}
	err := errors.Join(tcp.CloseWrite(), c.SetReadDeadline(time.Now().Add(5*time.Second)))
	if err == nil {
		_, err = io.Copy(io.Discard, c.br)
	}
	if err = errors.Join(err, c.Close()); err != nil {
		t.Fatalf("the server did not close a connection: %v", err)
	}
}

func (c *keptConn) health(t *testing.T) int {
	t.Helper()
	status, err := c.request()
	if err != nil {
		t.Fatal(err)
	}
	return status
}
