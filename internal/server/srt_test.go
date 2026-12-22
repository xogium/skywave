// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	gosrt "github.com/datarhei/gosrt"

	"github.com/xogium/skywave/internal/codec/mp3/mp3test"
	"github.com/xogium/skywave/internal/eventually"
	"github.com/xogium/skywave/internal/observe/observetest"
)

const srtPassphrase = "correct horse battery"

// freeUDPAddr returns a loopback UDP address whose port was free a
// moment ago.
func freeUDPAddr(t *testing.T) string {
	t.Helper()
	var lc net.ListenConfig
	pc, err := lc.ListenPacket(context.Background(), "udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := pc.LocalAddr().String()
	if err := pc.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

// srtTOML returns the TOML for a /live mount with an SRT passphrase
// file in dir, and for an SRT address at addr unless it is empty.
func srtTOML(t *testing.T, dir, addr string) string {
	t.Helper()
	file := filepath.Join(dir, "passphrase")
	if err := os.WriteFile(file, []byte(srtPassphrase+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	if addr != "" {
		fmt.Fprintf(&b, "[[server.srt]]\naddress = %q\n", addr)
	}
	fmt.Fprintf(&b, "[[mount]]\npath = \"/live\"\nsrt_passphrase_file = %q\n", file)
	return b.String()
}

// srtSource dials addr as an SRT source for /live and sends MP3 frames
// every few milliseconds until the connection fails.
func srtSource(addr string) (gosrt.Conn, error) {
	cfg := gosrt.DefaultConfig()
	cfg.StreamId = "/live"
	cfg.Passphrase = srtPassphrase
	c, err := gosrt.Dial("srt", addr, cfg)
	if err != nil {
		return nil, err
	}
	go func() {
		frame := mp3test.Frame(7)
		for {
			if _, err := c.Write(frame); err != nil {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	return c, nil
}

// TestSRTAddress streams from an SRT source to an HTTP listener, then
// removes the SRT address by a reload, which keeps the source but takes
// no new one and closes the address once the source has gone, adds it
// back, and shuts down with a source connected.
func TestSRTAddress(t *testing.T) {
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	httpAddr := fmt.Sprintf("%q", freeAddr(t))
	srtAddr := freeUDPAddr(t)
	dir := t.TempDir()
	s, path := reloadable(t, &logs, httpAddr, srtTOML(t, dir, srtAddr))
	addrs, done := start(ctx, t, s)
	if len(addrs) != 2 || addrs[1].String() != srtAddr {
		t.Fatalf("bound %v, want the HTTP address and %s", addrs, srtAddr)
	}

	first, err := srtSource(srtAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close() //nolint:errcheck // Test cleanup.
	waitLog(t, &logs, "protocol=srt")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addrs[0].String()+"/live", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]byte, mp3test.FrameSize)
	if _, err := io.ReadFull(resp.Body, got); err != nil || !bytes.Equal(got, mp3test.Frame(7)) {
		t.Errorf("the listener received %x, %v; want the source's frame", got[:8], err)
	}
	_ = resp.Body.Close()

	// Removed from the configuration, the address keeps its source.
	writeTOML(t, path, httpAddr, srtTOML(t, dir, ""))
	if _, err := s.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	waitLog(t, &logs, "Stopped taking new SRT sources")
	if _, err := srtSource(srtAddr); err == nil {
		t.Fatal("a removed SRT address accepted a new source")
	}
	m := s.mounts.Lookup("/live")
	if m.Feed() == nil {
		t.Fatal("the reload ended the SRT source")
	}
	_ = first.Close()
	eventually.True(t, 10*time.Second, "the source to end", func() bool { return m.Feed() == nil })

	// Listed again, the address takes sources again, bound anew if it
	// has closed meanwhile.
	writeTOML(t, path, httpAddr, srtTOML(t, dir, srtAddr))
	if _, err := s.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	var second gosrt.Conn
	eventually.True(t, 5*time.Second, "the address to take sources again", func() bool {
		second, err = srtSource(srtAddr)
		return err == nil
	})
	defer second.Close() //nolint:errcheck // Test cleanup.
	eventually.True(t, 5*time.Second, "the new source to attach", func() bool { return m.Feed() != nil })

	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v", err)
	}
}

// TestReloadRestartPending checks that a reload names the settings that
// wait for the next start, each time, and no others.
func TestReloadRestartPending(t *testing.T) {
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	httpAddr, srtAddr, dir := fmt.Sprintf("%q", freeAddr(t)), freeUDPAddr(t), t.TempDir()
	toml := func(cache, latency string) string {
		return fmt.Sprintf("cache_dir = %q\n[[server.srt]]\naddress = %q\nlatency = %q\n[[mount]]\npath = \"/live\"\nhls = true\nhls_rewind = \"5m\"\nhls_rewind_storage = \"disk\"\n",
			filepath.Join(dir, cache), srtAddr, latency)
	}
	s, path := reloadable(t, &logs, httpAddr, toml("a", "120ms"))
	_, done := start(ctx, t, s)
	both := []string{"server.cache_dir", "the latency of the SRT address " + srtAddr}
	for _, tt := range []struct {
		cache, latency string
		want           []string
	}{{"a", "120ms", nil}, {"b", "200ms", both}, {"b", "200ms", both}, {"a", "120ms", nil}} {
		writeTOML(t, path, httpAddr, toml(tt.cache, tt.latency))
		got, err := s.Reload(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got.RestartPending, tt.want) {
			t.Errorf("with the directory %s and a latency of %s, %q waits, want %q", tt.cache, tt.latency, got.RestartPending, tt.want)
		}
	}
	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v", err)
	}
}

// TestSRTListenFailure checks that an SRT address that cannot be bound
// stops the server from starting.
func TestSRTListenFailure(t *testing.T) {
	var lc net.ListenConfig
	pc, err := lc.ListenPacket(context.Background(), "udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close() //nolint:errcheck // Test cleanup.
	var logs observetest.Logs
	s, _ := reloadable(t, &logs, fmt.Sprintf("%q", freeAddr(t)), srtTOML(t, t.TempDir(), pc.LocalAddr().String()))
	err = s.Run(context.Background())
	var lerr *ListenError
	if !errors.As(err, &lerr) || lerr.Address != pc.LocalAddr().String() {
		t.Fatalf("Run returned %v, want a ListenError for the SRT address", err)
	}
}
