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
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/observe"
)

// TestShoutcastAddress streams from a Shoutcast source on an address
// with a shoutcast_mount to a listener on the HTTP address, and checks
// that the address takes no HTTP requests and that shutdown waits for
// the source's connection.
func TestShoutcastAddress(t *testing.T) {
	var logs syncBuffer
	cfg := testConfig(1)
	hash, err := auth.HashPassword([]byte("secret"), auth.Params{Memory: 64, Time: 1, Threads: 1, SaltLen: 16, KeyLen: 32}, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MountDefaults.SourcePasswordHash = hash
	scAddr := freeAddr(t)
	cfg.Server.Listeners = []config.Listener{{Address: scAddr, ShoutcastMount: "/live"}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addrs, done := start(ctx, t, mustNew(t, cfg, observe.NewLogger(&logs, observe.Options{})))

	var d net.Dialer
	conn, err := d.DialContext(context.Background(), "tcp", scAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close() //nolint:errcheck // Test cleanup.
	if _, err := io.WriteString(conn, "secret\r\ncontent-type: audio/mpeg\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	if line, err := br.ReadString('\n'); err != nil || line != "OK2\r\n" {
		t.Fatalf("the source's login got %q, %v; want OK2", line, err)
	}
	frame := bytes.Repeat([]byte{7}, 417)
	copy(frame, []byte{0xFF, 0xFB, 0x90, 0x00})
	go func() {
		for range 200 {
			if _, err := conn.Write(frame); err != nil {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	waitLog(t, &logs, "A source connected and created the mount on the fly")

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addrs[0].String()+"/live", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 417)
	if _, err := io.ReadFull(resp.Body, got); err != nil || !bytes.Equal(got, frame) {
		t.Errorf("the listener received %x, %v; want the source's frame", got[:8], err)
	}
	_ = resp.Body.Close()

	// An HTTP request on the Shoutcast address is a wrong login.
	web, err := d.DialContext(context.Background(), "tcp", scAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer web.Close() //nolint:errcheck // Test cleanup.
	if _, err := io.WriteString(web, "GET /live HTTP/1.1\r\nHost: example.com\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	if line, _ := bufio.NewReader(web).ReadString('\n'); line != "invalid password\r\n" {
		t.Errorf("an HTTP request on the Shoutcast address got %q", line)
	}

	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v, want nil", err)
	}
	if !strings.Contains(logs.String(), "The source was disconnected because Skywave is shutting down.") {
		t.Errorf("Run returned before the Shoutcast source's handler finished:\n%s", logs.String())
	}
}
