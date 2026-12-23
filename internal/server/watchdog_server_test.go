// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/observe/observetest"
	"github.com/xogium/skywave/internal/sdnotify"
)

// watchdogServer starts a server with extra TOML after its [server]
// keys whose watchdog expects a ping every interval, and returns it, its
// address, its log and the pings it sends.
func watchdogServer(t *testing.T, interval time.Duration, extra string) (*Server, string, *observetest.Logs, *pings) {
	t.Helper()
	logs := &observetest.Logs{}
	addr := freeAddr(t)
	s, _ := reloadable(t, logs, `"`+addr+`"`, extra)
	c, n := notifySocket(t)
	s.notifier, s.watchdogInterval = n, interval

	p := &pings{}
	read := make(chan struct{})
	go func() {
		defer close(read)
		buf := make([]byte, 4096)
		for {
			k, err := c.Read(buf)
			if err != nil {
				return
			}
			if string(buf[:k]) == sdnotify.WatchdogPing {
				_ = p.ping() // Recording cannot fail.
			}
		}
	}()

	ctx, cancel := context.WithCancel(context.Background())
	_, done := start(ctx, t, s)
	t.Cleanup(func() {
		cancel()
		if err := wait(t, done); err != nil {
			t.Errorf("Run returned %v", err)
		}
		_ = c.Close() // Ends the reading goroutine.
		<-read
	})
	return s, addr, logs, p
}

// TestWatchdogCatchesAStuckAcceptLoop checks the watchdog of a running
// server against a real stall: the lock that the accept loop takes to
// log a refused connection is held, a connection is refused, and the
// accept loop waits. The pings stop, the log says why, and they resume
// once the lock is released, when the server accepts connections again.
func TestWatchdogCatchesAStuckAcceptLoop(t *testing.T) {
	s, addr, logs, p := watchdogServer(t, testInterval, "max_connections_per_address = 1")
	waitFor(t, "the first ping", func() bool { return len(p.since(time.Time{})) > 0 })

	var d net.Dialer
	first, err := d.DialContext(context.Background(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Close() }() // Test cleanup.

	limits := s.limits.Load()
	limits.logged.mu.Lock()
	locked := true
	defer func() {
		if locked {
			limits.logged.mu.Unlock()
		}
	}()
	refused, err := d.DialContext(context.Background(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = refused.Close() }() // Test cleanup.
	stuckAt := time.Now()

	time.Sleep(2 * testInterval)
	if late := p.since(stuckAt.Add(testInterval/2 + testInterval/4 + 50*time.Millisecond)); len(late) > 0 {
		t.Errorf("the server pinged %v after its accept loop was stuck", late[0].Sub(stuckAt))
	}
	// The round of checks passed the accept loops, which had not been
	// stuck for long yet, and waits at the connection limits' lock.
	if got := logs.String(); !strings.Contains(got, "id=SW-WATCHDOG-STUCK") || !strings.Contains(got, `check="connection limits"`) {
		t.Errorf("logs lack SW-WATCHDOG-STUCK naming the connection limits:\n%s", got)
	}

	limits.logged.mu.Unlock()
	locked = false
	released := time.Now()
	waitFor(t, "a ping after the lock was released", func() bool { return len(p.since(released)) > 0 })
	_ = first.Close() // Makes room for the next connection.
	waitFor(t, "a connection being accepted again", func() bool {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://"+addr+"/nothing-here", nil)
		if err != nil {
			return false
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return false
		}
		_ = resp.Body.Close() // Test request.
		return resp.StatusCode == http.StatusNotFound
	})
	waitFor(t, "SW-WATCHDOG-RECOVERED", func() bool { return strings.Contains(logs.String(), "id=SW-WATCHDOG-RECOVERED") })
}

// TestWatchdogUnderLoad checks that a busy server keeps pinging: with
// every CPU kept busy, the heap churning, requests, listeners, failed
// source sign-ins and reloads arriving all at once, the service manager
// never goes three quarters of an interval without a ping. Pings leave
// every quarter, so a single late one makes a gap of a little over half.
func TestWatchdogUnderLoad(t *testing.T) {
	if testing.Short() {
		t.Skip("loads the machine for a few seconds")
	}
	const interval = time.Second
	s, addr, logs, p := watchdogServer(t, interval, "[[mount]]\npath = \"/live\"")
	waitFor(t, "the first ping", func() bool { return len(p.since(time.Time{})) > 0 })

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	// Busy loops on every CPU, and garbage for the collector.
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			var keep [][]byte
			for ctx.Err() == nil {
				keep = append(keep, make([]byte, 64<<10))
				if len(keep) > 64 {
					keep = keep[:0]
				}
			}
		})
	}
	client := &http.Client{Timeout: 5 * time.Second}
	request := func(method, path string, auth bool) {
		req, err := http.NewRequestWithContext(ctx, method, "http://"+addr+path, nil)
		if err != nil {
			return
		}
		if auth {
			req.SetBasicAuth("source", "wrong")
		}
		resp, err := client.Do(req)
		if err != nil {
			return
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16)) // Load only.
		_ = resp.Body.Close()                                        // Load only.
	}
	for i := range 32 {
		wg.Go(func() {
			for ctx.Err() == nil {
				switch i % 4 {
				case 0:
					request(http.MethodGet, "/nothing-here", false)
				case 1:
					request(http.MethodGet, "/live", false)
				case 2:
					request(http.MethodPut, "/live", true)
				default:
					request(http.MethodGet, fmt.Sprintf("/live.m3u8?i=%d", i), false)
				}
			}
		})
	}
	// Each reload sends two notifications at once. FreeBSD can lose one
	// sent before the one ahead of it is read, and so could lose pings.
	if runtime.GOOS != "freebsd" {
		wg.Go(func() {
			for ctx.Err() == nil {
				_, _ = s.Reload(ctx) // Its outcome is logged; load only.
			}
		})
	}
	start := time.Now()
	<-ctx.Done()
	end := time.Now()
	wg.Wait()

	if gap := p.longestGap(start, end); gap > interval*3/4 {
		t.Errorf("under load, the longest time without a ping was %v, more than three quarters of the interval of %v", gap, interval)
	}
	if got := logs.String(); strings.Contains(got, "SW-WATCHDOG-STUCK") {
		t.Errorf("under load, the watchdog found something stuck:\n%s", got)
	}
}

// TestAcceptStuck checks the accept loops' check: an accept loop waiting
// for a connection, or handing one on for less than the limit, passes,
// and one handing a connection on for longer is named.
func TestAcceptStuck(t *testing.T) {
	now := time.Now()
	waiting := &socket{address: "192.0.2.1:8000"}
	busy := &socket{address: "192.0.2.2:8000"}
	busy.busySince.Store(now.Add(-time.Second).UnixNano())
	stuck := &socket{address: "192.0.2.3:8000"}
	stuck.busySince.Store(now.Add(-20 * time.Second).UnixNano())

	var r running
	if err := r.acceptStuck(now, 15*time.Second); err != nil {
		t.Errorf("with no sockets, acceptStuck = %v", err)
	}
	r.sockets = []*socket{waiting, busy}
	r.publishSockets()
	if err := r.acceptStuck(now, 15*time.Second); err != nil {
		t.Errorf("with no accept loop stuck, acceptStuck = %v", err)
	}
	r.sockets = append(r.sockets, stuck)
	r.publishSockets()
	err := r.acceptStuck(now, 15*time.Second)
	if err == nil || !strings.Contains(err.Error(), "192.0.2.3:8000") || !strings.Contains(err.Error(), "20s") {
		t.Errorf("with an accept loop stuck for 20 seconds, acceptStuck = %v", err)
	}
}
