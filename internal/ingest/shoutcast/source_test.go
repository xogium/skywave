// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package shoutcast

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/observe"
)

const password = "hackme"

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// harness runs a Handler behind a TCP listener whose shoutcast_mount is
// /live, with a second listed mount, /two, whose shoutcast_id is 2.
type harness struct {
	addr     string
	registry *mount.Registry
	logs     *syncBuffer
	cancel   context.CancelFunc
	done     sync.WaitGroup
}

func newHarness(t *testing.T, headerTimeout time.Duration) *harness {
	t.Helper()
	hash, err := auth.HashPassword([]byte(password), auth.Params{Memory: 64, Time: 1, Threads: 1, SaltLen: 16, KeyLen: 32}, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	defaults := config.DefaultMountSettings()
	defaults.SourcePasswordHash = hash
	live := config.Mount{Path: "/live", MountSettings: defaults}
	two := config.Mount{Path: "/two", ShoutcastID: 2, MountSettings: defaults}
	two.SourceUser = "dj"
	reg, err := mount.NewRegistry(defaults, []config.Mount{live, two}, 0)
	if err != nil {
		t.Fatal(err)
	}
	logs := &syncBuffer{}
	h := NewHandler(auth.NewVerifier(2), reg, &observe.Counters{}, observe.NoEvents{}, observe.NewLogger(logs, observe.Options{}))
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	hn := &harness{addr: ln.Addr().String(), registry: reg, logs: logs, cancel: cancel}
	hn.done.Go(func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			hn.done.Go(func() {
				h.Serve(ctx, c, Options{Mount: "/live", Address: ln.Addr().String(), HeaderTimeout: headerTimeout, MaxHeaderBytes: 4096})
			})
		}
	})
	t.Cleanup(func() {
		cancel()
		_ = ln.Close()
		hn.done.Wait()
	})
	return hn
}

// login connects, sends lines, and returns the connection with the
// server's reply up to its first empty line or the connection's end.
func (h *harness) login(t *testing.T, lines string) (net.Conn, *bufio.Reader, string) {
	t.Helper()
	var d net.Dialer
	c, err := d.DialContext(context.Background(), "tcp", h.addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if _, err := io.WriteString(c, lines); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	br := bufio.NewReader(c)
	var reply strings.Builder
	for {
		line, err := br.ReadString('\n')
		reply.WriteString(line)
		if err != nil || line == "\r\n" {
			break
		}
		if !strings.HasPrefix(line, "OK2") && !strings.HasPrefix(line, "icy-") {
			break
		}
	}
	return c, br, reply.String()
}

// mp3Frame returns a 417-byte MPEG-1 layer III frame at 128 kbit/s and
// 44.1 kHz, whose payload is filled with fill.
func mp3Frame(fill byte) []byte {
	f := bytes.Repeat([]byte{fill}, 417)
	copy(f, []byte{0xFF, 0xFB, 0x90, 0x00})
	return f
}

// received returns the audio buffered in m's running stream.
func received(m *mount.Mount) []byte {
	rd, _, ok := m.Output().Join(1 << 30)
	if !ok {
		return nil
	}
	bufs, _ := rd.Read(nil, 1<<30)
	return bytes.Join(bufs, nil)
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestShoutcastSourceStreams(t *testing.T) {
	for _, tt := range []struct{ name, login, mount string }{
		{"password", "hackme", "/live"},
		{"user and password", "source:hackme", "/live"},
		{"stream ID 1 without a mount for it", "hackme:#1", "/live"},
		{"stream ID of a listed mount", "dj:hackme:#2", "/two"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t, 5*time.Second)
			c, _, reply := h.login(t, tt.login+"\r\ncontent-type: audio/mpeg\r\nicy-name: Test\r\nuser-agent: encoder/1.0\r\n\r\n")
			if reply != replyAccepted {
				t.Fatalf("reply = %q, want %q", reply, replyAccepted)
			}
			m := h.registry.Lookup(tt.mount)
			frames := bytes.Join([][]byte{mp3Frame(1), mp3Frame(2), mp3Frame(3)}, nil)
			if _, err := c.Write(frames); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the frames to reach "+tt.mount, func() bool { return bytes.Equal(received(m), frames) })
			_ = c.Close()
			waitFor(t, "the stream to end", func() bool { return m.Feed() == nil })
			logs := h.logs.String()
			if !strings.Contains(logs, "A source connected.") || !strings.Contains(logs, "protocol=shoutcast") ||
				!strings.Contains(logs, "stream_name=Test") || !strings.Contains(logs, "user_agent=encoder/1.0") ||
				!strings.Contains(logs, "The source ended its stream.") || strings.Contains(logs, password) {
				t.Errorf("the stream was logged as:\n%s", logs)
			}
		})
	}
}

func TestShoutcastSourceDefaultsToMP3(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c, _, reply := h.login(t, "hackme\n\n")
	if reply != replyAccepted {
		t.Fatalf("reply = %q", reply)
	}
	// The connect line is logged once the source is attached.
	waitFor(t, "the source's connect line", func() bool { return strings.Contains(h.logs.String(), "A source connected") })
	_ = c.Close()
	if !strings.Contains(h.logs.String(), "content_type=audio/mpeg") {
		t.Errorf("a source without a content type was not taken as MP3:\n%s", h.logs.String())
	}
}

func TestShoutcastSourceRefused(t *testing.T) {
	for _, tt := range []struct{ name, lines, reply, logged string }{
		{"wrong password", "nope\r\n\r\n", replyWrongPassword, "A Shoutcast source gave a wrong user name or password"},
		{"wrong password for the user", "dj:nope:#2\r\n\r\n", replyWrongPassword, "SW-SOURCE-AUTH-FAILED"},
		{"unknown stream ID", "hackme:#3\r\n\r\n", replyUnknownStream, "SW-SHOUTCAST-STREAM-UNKNOWN"},
		{"invalid stream ID", "hackme:#0\r\n\r\n", replyInvalidRequest, "SW-SHOUTCAST-LOGIN-INVALID"},
		{"empty login", "\r\n", replyInvalidRequest, "SW-SHOUTCAST-LOGIN-INVALID"},
		{"long login", strings.Repeat("x", MaxLoginBytes+1) + "\r\n", replyInvalidRequest, "SW-SHOUTCAST-LOGIN-INVALID"},
		{"web page type", "hackme\r\ncontent-type: text/html\r\n\r\n", replyTypeRefused, "SW-SOURCE-TYPE-REFUSED"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t, 5*time.Second)
			_, br, reply := h.login(t, tt.lines)
			if reply == replyAccepted && tt.reply != replyAccepted {
				// The login was accepted; the refusal follows the headers.
				reply, _ = br.ReadString('\n')
			}
			if reply != tt.reply {
				t.Errorf("reply = %q, want %q", reply, tt.reply)
			}
			waitFor(t, "the refusal to be logged", func() bool { return strings.Contains(h.logs.String(), tt.logged) })
			if h.registry.Lookup("/live").Feed() != nil {
				t.Error("a refused source was attached")
			}
			if strings.Contains(h.logs.String(), "nope") || strings.Contains(h.logs.String(), password) {
				t.Errorf("a password was logged:\n%s", h.logs.String())
			}
		})
	}
}

func TestShoutcastSourceBusy(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	first, _, reply := h.login(t, "hackme\r\n\r\n")
	if reply != replyAccepted {
		t.Fatalf("reply = %q", reply)
	}
	defer first.Close() //nolint:errcheck // Test connection.
	waitFor(t, "the first source to attach", func() bool { return h.registry.Lookup("/live").Feed() != nil })
	second, br, reply := h.login(t, "hackme\r\n\r\n")
	defer second.Close() //nolint:errcheck // Test connection.
	if reply != replyAccepted {
		t.Fatalf("reply = %q", reply)
	}
	if line, _ := br.ReadString('\n'); line != replyBusy {
		t.Errorf("the second source got %q, want %q", line, replyBusy)
	}
	if !strings.Contains(h.logs.String(), "SW-SOURCE-BUSY") {
		t.Errorf("the refusal was not logged:\n%s", h.logs.String())
	}
}

func TestShoutcastSourceForRemovedMount(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	first, _, reply := h.login(t, "hackme\r\n\r\n")
	if reply != replyAccepted {
		t.Fatalf("reply = %q", reply)
	}
	defer first.Close() //nolint:errcheck // Test connection.
	live := h.registry.Lookup("/live")
	waitFor(t, "the first source to attach", func() bool { return live.Feed() != nil })
	u, err := h.registry.Prepare(live.Config().MountSettings, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	h.registry.Apply(u)
	second, br, reply := h.login(t, "hackme\r\n\r\n")
	defer second.Close() //nolint:errcheck // Test connection.
	if reply != replyAccepted {
		t.Fatalf("reply = %q", reply)
	}
	if line, _ := br.ReadString('\n'); line != replyRemoved {
		t.Errorf("the second source got %q, want %q", line, replyRemoved)
	}
	if !strings.Contains(h.logs.String(), "SW-SOURCE-MOUNT-REMOVED") {
		t.Errorf("the refusal was not logged:\n%s", h.logs.String())
	}
}

func TestShoutcastLoginTimeout(t *testing.T) {
	h := newHarness(t, 100*time.Millisecond)
	_, _, reply := h.login(t, "hack")
	if reply != replyInvalidRequest {
		t.Errorf("reply = %q, want %q", reply, replyInvalidRequest)
	}
	waitFor(t, "the timeout to be logged", func() bool { return strings.Contains(h.logs.String(), "SW-SHOUTCAST-LOGIN-INVALID") })
}

func TestShoutcastSourceStopsOnShutdown(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c, _, _ := h.login(t, "hackme\r\n\r\n")
	defer c.Close() //nolint:errcheck // Test connection.
	waitFor(t, "the source to attach", func() bool { return h.registry.Lookup("/live").Feed() != nil })
	h.cancel()
	waitFor(t, "the source to be disconnected", func() bool {
		return strings.Contains(h.logs.String(), "The source was disconnected because Skywave is shutting down.")
	})
}
