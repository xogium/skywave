// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/auth/authtest"
	"github.com/xogium/skywave/internal/codec/mp3/mp3test"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/observe/observetest"
)

// TestRelayMount relays an ICY stream to a listener and checks that the
// relay mount refuses a source of its own.
func TestRelayMount(t *testing.T) {
	frame := mp3test.Frame(9)
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	upstreamDone := make(chan struct{})
	go func() {
		defer close(upstreamDone)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close() //nolint:errcheck // Test upstream.
				br := bufio.NewReader(c)
				for {
					line, err := br.ReadString('\n')
					if err != nil || line == "\r\n" {
						break
					}
				}
				if _, err := io.WriteString(c, "ICY 200 OK\r\ncontent-type: audio/mpeg\r\n\r\n"); err != nil {
					return
				}
				for {
					select {
					case <-stop:
						return
					default:
					}
					if _, err := c.Write(frame); err != nil {
						return
					}
					time.Sleep(20 * time.Millisecond)
				}
			}()
		}
	}()
	defer func() { close(stop); _ = ln.Close(); <-upstreamDone }()

	var logs observetest.Logs
	cfg := testConfig(1)
	hash := authtest.Hash(t, "secret")
	cfg.MountDefaults.SourcePasswordHash = hash
	// The upstream is on this machine.
	cfg.Server.AllowPrivateDestinations = true
	relayed := config.Mount{Path: "/relayed", RelayURL: "http://" + ln.Addr().String() + "/live", MountSettings: cfg.MountDefaults}
	cfg.Mounts = append(cfg.Mounts, relayed)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addrs, done := start(ctx, t, mustNew(t, cfg, observe.NewLogger(&logs, observe.Options{})))
	waitLog(t, &logs, "protocol=relay")

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addrs[0].String()+"/relayed", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 417)
	if _, err := io.ReadFull(resp.Body, got); err != nil || !bytes.Equal(got, frame) {
		t.Errorf("the listener received %x, %v; want the relayed frame", got[:8], err)
	}
	_ = resp.Body.Close()

	put, err := http.NewRequestWithContext(ctx, http.MethodPut, "http://"+addrs[0].String()+"/relayed", bytes.NewReader(frame))
	if err != nil {
		t.Fatal(err)
	}
	put.SetBasicAuth("source", "secret")
	put.Header.Set("Content-Type", "audio/mpeg")
	resp, err = http.DefaultClient.Do(put)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("a source for the relay mount got status %d, want 403", resp.StatusCode)
	}
	waitLog(t, &logs, "SW-SOURCE-RELAY-MOUNT")

	metrics, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addrs[0].String()+MetricsPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err = http.DefaultClient.Do(metrics)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`skywave_mount_relay_failed{mount="/relayed"} 0`, `skywave_mount_relay_connect_failures_total{mount="/relayed"} 0`} {
		if !bytes.Contains(body, []byte(want)) {
			t.Errorf("/metrics lacks %s", want)
		}
	}
	if bytes.Contains(body, []byte(`skywave_mount_relay_failed{mount="/live"}`)) {
		t.Error("/metrics has relay metrics for a mount without a relay")
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	waitLog(t, &logs, "The source was disconnected because Skywave is shutting down.")
}

// TestRelayPrivateDestination checks that a relay whose upstream is on
// this machine does not connect to it by default, and logs why.
func TestRelayPrivateDestination(t *testing.T) {
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var accepted atomic.Int64
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			_ = c.Close() // Test upstream; it answers nothing.
		}
	}()
	defer ln.Close() //nolint:errcheck // Test cleanup.

	var logs observetest.Logs
	cfg := testConfig(1)
	cfg.Mounts = append(cfg.Mounts, config.Mount{Path: "/relayed", RelayURL: "http://" + ln.Addr().String() + "/live", MountSettings: cfg.MountDefaults})
	ctx, cancel := context.WithCancel(context.Background())
	_, done := start(ctx, t, mustNew(t, cfg, observe.NewLogger(&logs, observe.Options{})))
	waitLog(t, &logs, "id=SW-DESTINATION-REFUSED")
	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v", err)
	}
	if n := accepted.Load(); n != 0 {
		t.Errorf("the relay connected %d times to an upstream on this machine", n)
	}
	if !strings.Contains(logs.String(), "mount=/relayed") || !strings.Contains(logs.String(), "127.0.0.1 is a loopback address") {
		t.Errorf("the refusal does not name the mount and the address:\n%s", logs.String())
	}
}
