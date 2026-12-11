// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package srt

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	gosrt "github.com/datarhei/gosrt"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/auth/authtest"
	"github.com/xogium/skywave/internal/codec/mp3/mp3test"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/eventually"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/observe/observetest"
)

const passphrase = "correct horse battery"

// harness runs a Handler on an SRT address of the loopback interface,
// with two listed mounts: /live, which has an srt_passphrase_file, and
// /plain, which has none. It logs through the throttle, as skywave serve
// does.
type harness struct {
	addr     string
	registry *mount.Registry
	listener *Listener
	logs     *observetest.Logs
	cancel   context.CancelFunc
}

func newHarness(t *testing.T, sourceTimeout time.Duration) *harness {
	t.Helper()
	file := filepath.Join(t.TempDir(), "passphrase")
	if err := os.WriteFile(file, []byte(passphrase+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	defaults := config.DefaultMountSettings()
	defaults.SourcePasswordHash = authtest.Hash(t, "hackme")
	defaults.SourceTimeout = config.Duration(sourceTimeout)
	live := config.Mount{Path: "/live", SRTPassphraseFile: file, MountSettings: defaults}
	plain := config.Mount{Path: "/plain", MountSettings: defaults}
	reg, err := mount.NewRegistry(defaults, []config.Mount{live, plain}, 10)
	if err != nil {
		t.Fatal(err)
	}
	logs := &observetest.Logs{}
	h := NewHandler(auth.NewVerifier(2), reg, &observe.Counters{}, observe.NoEvents{}, slog.New(observe.NewThrottleHandler(observe.NewLogger(logs, observe.Options{}).Handler())))
	l, err := h.Listen("127.0.0.1:0", 120*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	hn := &harness{addr: l.Addr().String(), registry: reg, listener: l, logs: logs, cancel: cancel}
	var sources sync.WaitGroup
	go l.Serve(ctx, func(run func()) { sources.Go(run) })
	t.Cleanup(func() {
		cancel()
		l.Close()
		sources.Wait()
	})
	return hn
}

// TestRefusalsThrottled checks that one address asking again and again
// for a mount it cannot have gets the refusal logged only as often as
// the throttle allows.
func TestRefusalsThrottled(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	const tries = observe.ThrottleLines + 2
	for range tries {
		if c, err := h.dial("/other", passphrase); err == nil {
			_ = c.Close()
			t.Fatal("the connection was accepted")
		}
	}
	// Each refusal is logged before the request is rejected, so every
	// line is in by the time the last dial fails.
	if n := strings.Count(h.logs.String(), "SW-SRT-MOUNT-REFUSED"); n != observe.ThrottleLines {
		t.Errorf("%d requests from one address logged SW-SRT-MOUNT-REFUSED %d times, want %d", tries, n, observe.ThrottleLines)
	}
}

// dial connects to the harness as an SRT caller with streamID, encrypted
// with pass unless it is empty.
func (h *harness) dial(streamID, pass string) (gosrt.Conn, error) {
	cfg := gosrt.DefaultConfig()
	cfg.StreamId = streamID
	cfg.Passphrase = pass
	return gosrt.Dial("srt", h.addr, cfg)
}

// send writes b to c in pieces small enough for the caller's send queue.
func send(t *testing.T, c gosrt.Conn, b []byte) {
	t.Helper()
	for len(b) > 0 {
		n := min(len(b), 1316)
		if _, err := c.Write(b[:n]); err != nil {
			t.Fatal(err)
		}
		b = b[n:]
		time.Sleep(time.Millisecond)
	}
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

func frames(n int) []byte {
	var b []byte
	for i := range n {
		b = append(b, mp3test.Frame(byte(i+1))...)
	}
	return b
}

func TestSourceStreams(t *testing.T) {
	for _, streamID := range []string{"/live", "live", "#!::r=/live,m=publish,u=studio"} {
		t.Run(streamID, func(t *testing.T) {
			h := newHarness(t, 5*time.Second)
			c, err := h.dial(streamID, passphrase)
			if err != nil {
				t.Fatal(err)
			}
			m := h.registry.Lookup("/live")
			audio := frames(6)
			// The start of a seventh frame shows that the sixth is whole.
			send(t, c, append(audio, mp3test.Frame(7)[:4]...))
			eventually.True(t, 5*time.Second, "the frames to reach /live", func() bool { return bytes.Equal(received(m), audio) })
			st := m.Status()
			if st.Source == nil || st.Source.Link == nil {
				t.Fatalf("/live's status lacks the SRT link: %+v", st.Source)
			}
			if l := st.Source.Link; l.Received == 0 || l.Latency <= 0 {
				t.Errorf("/live's SRT link = %+v, want packets received and a latency", *l)
			}
			if err := c.Close(); err != nil {
				t.Errorf("closing the connection failed: %v", err)
			}
			eventually.True(t, 10*time.Second, "the stream to end", func() bool { return m.Feed() == nil })
			eventually.True(t, 5*time.Second, "the end of the stream to be logged", func() bool { return strings.Contains(h.logs.String(), "srt_packets=") })
			logs := h.logs.String()
			for _, want := range []string{"A source connected.", "protocol=srt", "content_type=audio/mpeg", "stream_id=", "srt_rtt=", "srt_latency=", "srt_dropped="} {
				if !strings.Contains(logs, want) {
					t.Errorf("logs lack %q:\n%s", want, logs)
				}
			}
			if strings.Contains(streamID, "u=studio") && !strings.Contains(logs, "user=studio") {
				t.Errorf("logs lack the user name:\n%s", logs)
			}
		})
	}
}

func TestSourceRefused(t *testing.T) {
	for _, tt := range []struct {
		name, streamID, pass, id string
	}{
		{"wrong passphrase", "/live", "not the passphrase", "SW-SOURCE-AUTH-FAILED"},
		{"no encryption", "/live", "", "SW-SRT-UNENCRYPTED"},
		{"mount without a passphrase file", "/plain", passphrase, "SW-SRT-MOUNT-REFUSED"},
		{"unlisted mount", "/other", passphrase, "SW-SRT-MOUNT-REFUSED"},
		{"mode request", "#!::r=/live,m=request,s=a-token", passphrase, "SW-SRT-STREAMID-INVALID"},
		{"unlisted mount with a token", "#!::r=/other,s=a-token", passphrase, "SW-SRT-MOUNT-REFUSED"},
		{"no mount named", "", passphrase, "SW-SRT-STREAMID-INVALID"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t, 5*time.Second)
			c, err := h.dial(tt.streamID, tt.pass)
			if err == nil {
				_ = c.Close()
				t.Fatal("the connection was accepted")
			}
			eventually.True(t, 5*time.Second, "the refusal to be logged", func() bool { return strings.Contains(h.logs.String(), tt.id) })
			for _, path := range []string{"/live", "/plain"} {
				if h.registry.Lookup(path).Feed() != nil {
					t.Errorf("%s has a source", path)
				}
			}
			if strings.Contains(h.logs.String(), passphrase) {
				t.Error("the logs hold the passphrase")
			}
			if strings.Contains(h.logs.String(), "a-token") {
				t.Errorf("the logs hold the value of a stream ID key Skywave does not read:\n%s", h.logs.String())
			}
		})
	}
}

func TestSourceWithUnknownFormat(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c, err := h.dial("/live", passphrase)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close() //nolint:errcheck // Closing an SRT connection cannot fail.
	send(t, c, bytes.Repeat([]byte("<html>not audio</html>"), sniffLimit/16))
	eventually.True(t, 10*time.Second, "the refusal to be logged", func() bool { return strings.Contains(h.logs.String(), "SW-SRT-FORMAT-UNKNOWN") })
	if h.registry.Lookup("/live").Feed() != nil {
		t.Error("/live has a source")
	}
}

func TestSourceTimeout(t *testing.T) {
	h := newHarness(t, 300*time.Millisecond)
	c, err := h.dial("/live", passphrase)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close() //nolint:errcheck // Closing an SRT connection cannot fail.
	m := h.registry.Lookup("/live")
	send(t, c, frames(4))
	eventually.True(t, 5*time.Second, "the source to attach", func() bool { return m.Feed() != nil })
	// The caller stays connected, sending only keepalives.
	eventually.True(t, 5*time.Second, "the silent source to be dropped", func() bool { return m.Feed() == nil })
	if logs := h.logs.String(); !strings.Contains(logs, "within source_timeout") {
		t.Errorf("the source did not end on its source_timeout:\n%s", logs)
	}
}

func TestRetireKeepsSources(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c, err := h.dial("/live", passphrase)
	if err != nil {
		t.Fatal(err)
	}
	m := h.registry.Lookup("/live")
	send(t, c, frames(4))
	eventually.True(t, 5*time.Second, "the source to attach", func() bool { return m.Feed() != nil })
	h.listener.Retire()
	if h.listener.Closed() {
		t.Fatal("the listener closed while a source streams")
	}
	if c2, err := h.dial("/live", passphrase); err == nil {
		_ = c2.Close()
		t.Fatal("a retired listener accepted a source")
	}
	send(t, c, frames(2))
	if m.Feed() == nil {
		t.Fatal("the source ended when its listener was retired")
	}
	_ = c.Close()
	eventually.True(t, 10*time.Second, "the retired listener to close", h.listener.Closed)
}

func TestUnretire(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c, err := h.dial("/live", passphrase)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close() //nolint:errcheck // Closing an SRT connection cannot fail.
	send(t, c, frames(4))
	eventually.True(t, 5*time.Second, "the source to attach", func() bool { return h.registry.Lookup("/live").Feed() != nil })
	h.listener.Retire()
	if !h.listener.Unretire() {
		t.Fatal("a retired listener with a source could not take sources again")
	}
	_ = c.Close()
	eventually.True(t, 10*time.Second, "the stream to end", func() bool { return h.registry.Lookup("/live").Feed() == nil })
	if h.listener.Closed() {
		t.Fatal("a listener taken back closed when its last source ended")
	}
	h.listener.Retire()
	if !h.listener.Closed() || h.listener.Unretire() {
		t.Fatal("a retired listener without sources did not close for good")
	}
}

// trickle is a connection that gives one byte of b per read, then
// io.EOF.
type trickle struct{ b []byte }

func (t *trickle) Read(p []byte) (int, error) {
	if len(t.b) == 0 {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}
	p[0], t.b = t.b[0], t.b[1:]
	return 1, nil
}

func (t *trickle) Close() error { return nil }

// TestSniffTrickle checks that a stream read a byte at a time is
// recognized with everything read so far kept, and that data that never
// is recognized costs time in proportion to its length, not its square.
func TestSniffTrickle(t *testing.T) {
	stream := frames(5)
	head, contentType, err := sniff(t.Context(), newReader(&trickle{b: stream}), time.Minute)
	if err != nil || contentType != "audio/mpeg" {
		t.Fatalf("sniffing MP3 frames read a byte at a time = %q, %v", contentType, err)
	}
	if !bytes.HasPrefix(stream, head) || len(head) == 0 {
		t.Errorf("sniff returned %d bytes that are not the start of the stream", len(head))
	}

	start := time.Now()
	_, _, err = sniff(t.Context(), newReader(&trickle{b: make([]byte, sniffLimit)}), time.Minute)
	if err == nil {
		t.Fatal("sniff recognized a stream of zero bytes")
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("giving up on %d unrecognizable bytes read one at a time took %v", sniffLimit, took)
	}
}
