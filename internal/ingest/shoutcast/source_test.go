// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package shoutcast

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/auth/authtest"
	"github.com/xogium/skywave/internal/codec/mp3/mp3test"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/eventually"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/netx"
	"github.com/xogium/skywave/internal/netx/netxtest"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/observe/observetest"
)

const password = "hackme"

// harness runs a Handler behind a TCP listener whose shoutcast_mount is
// /live, with a second listed mount, /two, whose shoutcast_id is 2.
type harness struct {
	addr     string
	registry *mount.Registry
	logs     *observetest.Logs
	cancel   context.CancelFunc
	// reads counts the reads of every connection that returned data.
	reads atomic.Int64
	done  sync.WaitGroup
}

func newHarness(t *testing.T, headerTimeout time.Duration) *harness {
	t.Helper()
	hash := authtest.Hash(t, password)
	defaults := config.DefaultMountSettings()
	defaults.SourcePasswordHash = hash
	live := config.Mount{Path: "/live", MountSettings: defaults}
	two := config.Mount{Path: "/two", ShoutcastID: 2, MountSettings: defaults}
	two.SourceUser = "dj"
	reg, err := mount.NewRegistry(defaults, []config.Mount{live, two}, 0)
	if err != nil {
		t.Fatal(err)
	}
	logs := &observetest.Logs{}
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
			tc, err := ln.Accept()
			if err != nil {
				return
			}
			c := netx.NewCountedConn(netxtest.CountReads(tc, &hn.reads), func() {})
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

// received returns the audio buffered in m's running stream.
func received(m *mount.Mount) []byte {
	rd, _, ok := m.Output().Join(1 << 30)
	if !ok {
		return nil
	}
	bufs, _ := rd.Read(nil, 1<<30)
	return bytes.Join(bufs, nil)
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
			frames := bytes.Join([][]byte{mp3test.Frame(1), mp3test.Frame(2), mp3test.Frame(3)}, nil)
			// The start of a fourth frame shows that the third is whole.
			if _, err := c.Write(append(frames, mp3test.Frame(4)[:4]...)); err != nil {
				t.Fatal(err)
			}
			eventually.True(t, 5*time.Second, "the frames to reach "+tt.mount, func() bool { return bytes.Equal(received(m), frames) })
			_ = c.Close()
			eventually.True(t, 5*time.Second, "the stream to end", func() bool { return m.Feed() == nil })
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
	eventually.True(t, 5*time.Second, "the source's connect line", func() bool { return strings.Contains(h.logs.String(), "A source connected") })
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
			eventually.True(t, 5*time.Second, "the refusal to be logged", func() bool { return strings.Contains(h.logs.String(), tt.logged) })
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
	eventually.True(t, 5*time.Second, "the first source to attach", func() bool { return h.registry.Lookup("/live").Feed() != nil })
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
	eventually.True(t, 5*time.Second, "the first source to attach", func() bool { return live.Feed() != nil })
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
	eventually.True(t, 5*time.Second, "the timeout to be logged", func() bool { return strings.Contains(h.logs.String(), "SW-SHOUTCAST-LOGIN-INVALID") })
}

func TestShoutcastSourceStopsOnShutdown(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c, _, _ := h.login(t, "hackme\r\n\r\n")
	defer c.Close() //nolint:errcheck // Test connection.
	eventually.True(t, 5*time.Second, "the source to attach", func() bool { return h.registry.Lookup("/live").Feed() != nil })
	h.cancel()
	eventually.True(t, 5*time.Second, "the source to be disconnected", func() bool {
		return strings.Contains(h.logs.String(), "The source was disconnected because Skywave is shutting down.")
	})
}

// TestSourcesReadInBatches sends frames one by one over each Shoutcast
// protocol and checks that they take far fewer reads than frames.
func TestSourcesReadInBatches(t *testing.T) {
	const frames = 60
	for _, tt := range []struct {
		name string
		// login logs a source in and returns how to send a frame.
		login func(*testing.T, *harness) func([]byte)
	}{
		{"Shoutcast 1", func(t *testing.T, h *harness) func([]byte) {
			c, _, reply := h.login(t, "hackme\r\ncontent-type: audio/mpeg\r\n\r\n")
			if reply != replyAccepted {
				t.Fatalf("reply = %q, want %q", reply, replyAccepted)
			}
			return func(f []byte) {
				if _, err := c.Write(f); err != nil {
					t.Fatal(err)
				}
			}
		}},
		{"Ultravox", func(t *testing.T, h *harness) func([]byte) {
			u := h.uvox(t)
			if r := u.login("1", password); r != "ACK:2.1:Allow" {
				t.Fatalf("the login got %q", r)
			}
			for _, step := range []struct {
				k    uint16
				text string
			}{{uvoxMimeType, "audio/mpeg"}, {uvoxStandby, ""}} {
				if r := u.ask(step.k, step.text); !strings.HasPrefix(r, "ACK") {
					t.Fatalf("0x%04x got %q", step.k, r)
				}
			}
			return func(f []byte) {
				if _, err := u.c.Write(uvoxMessage(0x7000, f)); err != nil {
					t.Fatal(err)
				}
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t, 5*time.Second)
			sendFrame := tt.login(t, h)
			before, start := h.reads.Load(), time.Now()
			var want []byte
			for i := range frames {
				f := mp3test.Frame(byte(i + 1))
				want = append(want, f...)
				sendFrame(f)
				time.Sleep(10 * time.Millisecond)
			}
			// The splitter keeps the last frame until it sees the next.
			want = want[:len(want)-mp3test.FrameSize]
			eventually.True(t, 5*time.Second, "the frames to reach /live", func() bool { return bytes.HasPrefix(received(h.registry.Lookup("/live")), want) })
			// A slow machine spreads the frames over more batches. Each
			// frame of the first 100 ms, before the source's pace is
			// known, takes a read.
			limit := int64(time.Since(start)/(100*time.Millisecond)) + 16
			if got := h.reads.Load() - before; got > limit {
				t.Errorf("%d frames took %d reads, want at most %d", frames, got, limit)
			}
		})
	}
}
