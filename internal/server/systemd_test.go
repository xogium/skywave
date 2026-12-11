// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"net"
	"os"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/sdnotify"
)

// TestStuckUnderSystemd runs a server the way skywave serve does under
// systemd, telling it when it is ready and pinging its watchdog, then
// makes its accept loop stuck for good, as a deadlock would, and waits.
// scripts/systemd-check.sh runs it as a service with a short WatchdogSec
// and checks that systemd ends it for missing its pings. It runs only
// when SKYWAVE_STUCK_UNDER_SYSTEMD is set, and never returns then.
func TestStuckUnderSystemd(t *testing.T) {
	if os.Getenv("SKYWAVE_STUCK_UNDER_SYSTEMD") == "" {
		t.Skip("runs under systemd from scripts/systemd-check.sh")
	}
	n, err := sdnotify.FromEnv()
	if err != nil || n == nil {
		t.Fatalf("NOTIFY_SOCKET is not usable: %v", err)
	}
	interval, err := sdnotify.Watchdog()
	if err != nil || interval == 0 {
		t.Fatalf("WATCHDOG_USEC is not usable: %v", err)
	}
	cfg := testConfig(1)
	cfg.Server.MaxConnectionsPerAddress = 1
	s, err := New(cfg, observe.NewLogger(os.Stderr, observe.Options{}), Options{Notifier: n, Watchdog: interval})
	if err != nil {
		t.Fatal(err)
	}
	addrs, _ := start(context.Background(), t, s)

	// Healthy for two intervals, during which systemd must not act.
	time.Sleep(2 * interval)
	s.log.Info("The test holds the lock that the accept loop takes to log a refused connection, and makes it refuse one.")
	s.limits.Load().logged.mu.Lock()
	var d net.Dialer
	for range 2 {
		if _, err := d.DialContext(context.Background(), "tcp", addrs[0].String()); err != nil {
			t.Fatal(err)
		}
	}
	select {}
}
