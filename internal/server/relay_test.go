// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/observe/observetest"
)

// TestRelayMount relays an ICY stream to a listener and checks that the
// relay mount refuses a source of its own.
func TestRelayMount(t *testing.T) {
	frame := bytes.Repeat([]byte{9}, 417)
	copy(frame, []byte{0xFF, 0xFB, 0x90, 0x00})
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
	hash, err := auth.HashPassword([]byte("secret"), auth.Params{Memory: 64, Time: 1, Threads: 1, SaltLen: 16, KeyLen: 32}, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MountDefaults.SourcePasswordHash = hash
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
