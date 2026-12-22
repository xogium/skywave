// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package srt

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"math"
	"net"
	"os"
	"path/filepath"
	"strconv"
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
	handler  *Handler
	logs     *observetest.Logs
	cancel   context.CancelFunc
}

// change, when given, changes the Handler before it takes sources.
func newHarness(t *testing.T, sourceTimeout time.Duration, change ...func(*Handler)) *harness {
	t.Helper()
	return newHarnessWith(t, sourceTimeout, func(*Listener) {}, change...)
}

// newHarnessWith is newHarness with a change to the Listener before it
// takes sources.
func newHarnessWith(t *testing.T, sourceTimeout time.Duration, listen func(*Listener), change ...func(*Handler)) *harness {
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
	for _, f := range change {
		f(h)
	}
	l, err := h.Listen("127.0.0.1:0", 120*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	listen(l)
	ctx, cancel := context.WithCancel(context.Background())
	hn := &harness{addr: l.Addr().String(), registry: reg, listener: l, handler: h, logs: logs, cancel: cancel}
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

// announcing returns the address of a proxy to the harness that makes
// the caller's connection request announce mtu, a value gosrt's own
// caller refuses to be configured with.
func (h *harness) announcing(t *testing.T, mtu uint32) string {
	return h.proxy(t, func(b []byte) {
		// After the 16 bytes of an SRT control packet's header, a
		// handshake holds the MTU at byte 12 and its type at byte 20,
		// all ones in the conclusion that asks to connect.
		if len(b) >= 64 && binary.BigEndian.Uint16(b) == 0x8000 && binary.BigEndian.Uint32(b[36:]) == 0xffffffff {
			binary.BigEndian.PutUint32(b[28:], mtu)
		}
	})
}

// timestamping returns the address of a proxy to the harness that sets
// the timestamp of each data packet, in microseconds, to what stamp
// returns for its number, counted from 0, and the timestamp it had.
func (h *harness) timestamping(t *testing.T, stamp func(n, was uint32) uint32) string {
	var first uint32
	started := false
	return h.proxy(t, func(b []byte) {
		// The first bit is 0 in a data packet, before its sequence
		// number.
		if len(b) < 16 || b[0]&0x80 != 0 {
			return
		}
		seq := binary.BigEndian.Uint32(b)
		if !started {
			first, started = seq, true
		}
		binary.BigEndian.PutUint32(b[8:], stamp((seq-first)&0x7fffffff, binary.BigEndian.Uint32(b[8:])))
	})
}

// proxy returns the address of a UDP proxy to the harness that takes one
// caller and passes each of its packets to change before sending it on.
func (h *harness) proxy(t *testing.T, change func([]byte)) string {
	t.Helper()
	front, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = front.Close() })
	server, err := net.ResolveUDPAddr("udp4", h.addr)
	if err != nil {
		t.Fatal(err)
	}
	back, err := net.DialUDP("udp4", nil, server)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = back.Close() })
	caller := make(chan *net.UDPAddr, 1)
	go func() {
		b := make([]byte, 2000)
		for {
			n, from, err := front.ReadFromUDP(b)
			if err != nil {
				return
			}
			select {
			case caller <- from:
			default:
			}
			change(b[:n])
			_, _ = back.Write(b[:n])
		}
	}()
	go func() {
		b := make([]byte, 2000)
		var to *net.UDPAddr
		for {
			n, err := back.Read(b)
			if err != nil {
				return
			}
			if to == nil {
				to = <-caller
			}
			_, _ = front.WriteToUDP(b[:n], to)
		}
	}()
	return front.LocalAddr().String()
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

// TestSourcePacketSize checks that a source which announces packets too
// small to hold SRT's headers and some data is refused before gosrt sizes
// a buffer from the difference, which wraps around to 4 GiB below 44
// bytes, and that the smallest packets SRT allows are taken.
func TestSourcePacketSize(t *testing.T) {
	for _, tt := range []struct {
		mtu     uint32
		refused bool
	}{{0, true}, {43, true}, {44, true}, {gosrt.MIN_MSS_SIZE - 1, true}, {gosrt.MIN_MSS_SIZE, false}} {
		t.Run(strconv.Itoa(int(tt.mtu)), func(t *testing.T) {
			h := newHarness(t, 5*time.Second)
			cfg := gosrt.DefaultConfig()
			cfg.StreamId = "/live"
			cfg.Passphrase = passphrase
			c, err := gosrt.Dial("srt", h.announcing(t, tt.mtu), cfg)
			if err == nil {
				defer c.Close() //nolint:errcheck // Closing an SRT connection cannot fail.
			}
			if !tt.refused {
				if err != nil {
					t.Fatalf("the source was refused: %v\n%s", err, h.logs.String())
				}
				return
			}
			if err == nil {
				t.Error("the connection was accepted")
			}
			want := "announced packets of " + strconv.Itoa(int(tt.mtu)) + " bytes"
			eventually.True(t, 5*time.Second, "the refusal to be logged", func() bool {
				logs := h.logs.String()
				return strings.Contains(logs, "SW-SRT-ACCEPT-FAILED") && strings.Contains(logs, want)
			})
		})
	}
}

// TestSourceBufferFull checks that a source whose packets pile up in the
// receive buffer, since their timestamps advance slower than it sends
// them or lie far in the future, is disconnected at the limit, before
// and after its format is recognized, and that one with right timestamps
// that sends as much is not.
func TestSourceBufferFull(t *testing.T) {
	const limit = 500
	var base uint32
	slow := func(n, was uint32) uint32 {
		if n == 0 {
			base = was
		}
		return base + n*20_000
	}
	for _, tt := range []struct {
		name   string
		stamp  func(n, was uint32) uint32
		stream []byte
		full   bool
	}{
		{"right timestamps", func(_, was uint32) uint32 { return was }, frames(3), false},
		{"slow timestamps", slow, frames(3), true},
		{"timestamps in the future", func(n, was uint32) uint32 {
			if n < 20 {
				return was
			}
			return was + uint32(time.Hour/2/time.Microsecond)
		}, frames(3), true},
		{"slow timestamps of an unknown format", slow, []byte("not audio"), true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t, 30*time.Second, func(h *Handler) {
				h.bufferLimit = limit
				h.queueLimit = 1 << 30 // The packets hold far more audio than real time.
			})
			cfg := gosrt.DefaultConfig()
			cfg.StreamId = "/live"
			cfg.Passphrase = passphrase
			c, err := gosrt.Dial("srt", h.timestamping(t, tt.stamp), cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close() //nolint:errcheck // Closing an SRT connection cannot fail.
			full := func() bool { return strings.Contains(h.logs.String(), "SW-SRT-BUFFER-FULL") }
			for start := time.Now(); time.Since(start) < 3*time.Second && !full(); time.Sleep(time.Millisecond) {
				if _, err := c.Write(tt.stream); err != nil {
					break
				}
			}
			if !tt.full {
				if full() || h.registry.Lookup("/live").Feed() == nil {
					t.Errorf("the source was disconnected:\n%s", h.logs.String())
				}
				return
			}
			eventually.True(t, 5*time.Second, "the full buffer to be logged", full)
			eventually.True(t, 5*time.Second, "the source to be disconnected", func() bool {
				_, err := c.Write([]byte{0})
				return err != nil && h.registry.Lookup("/live").Feed() == nil
			})
			if logs := h.logs.String(); strings.Contains(logs, "SW-SRT-FORMAT-UNKNOWN") || strings.Contains(logs, "SW-SOURCE-TIMEOUT") {
				t.Errorf("the logs give another reason too:\n%s", logs)
			}
		})
	}
}

// TestSourceTooFarAhead checks that a source sending faster than real
// time, which a throttled mount reads at real-time pace, is disconnected
// for that reason once its queue is full, before it loses any audio.
func TestSourceTooFarAhead(t *testing.T) {
	h := newHarness(t, 30*time.Second, func(h *Handler) { h.queueLimit = 100_000 })
	c, err := h.dial("/live", passphrase)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close() //nolint:errcheck // Closing an SRT connection cannot fail.
	ended := func() bool {
		return strings.Contains(h.logs.String(), "more than Skywave holds.")
	}
	audio := frames(200)
	for start := time.Now(); time.Since(start) < 10*time.Second && !ended(); time.Sleep(time.Millisecond) {
		n := min(len(audio), 1316)
		if _, err := c.Write(audio[:n]); err != nil {
			break
		}
		if audio = audio[n:]; len(audio) == 0 {
			audio = frames(200)
		}
	}
	eventually.True(t, 5*time.Second, "the source to be disconnected", func() bool { return ended() && h.registry.Lookup("/live").Feed() == nil })
	logs := h.logs.String()
	if n := strings.Count(logs, "SW-SRT-UNPACED"); n != 1 {
		t.Errorf("the reason was logged %d times, want once:\n%s", n, logs)
	}
	for _, id := range []string{"SW-SOURCE-RESYNC", "SW-SOURCE-NO-FRAMES", "SW-SOURCE-CONNECTION-LOST"} {
		if strings.Contains(logs, id) {
			t.Errorf("the logs also hold %s:\n%s", id, logs)
		}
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

// TestOversizedPacket checks that a UDP packet larger than SRT allows,
// which on Windows ends gosrt's socket, does not stop the address from
// taking sources.
func TestOversizedPacket(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	var d net.Dialer
	c, err := d.DialContext(t.Context(), "udp4", h.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close() //nolint:errcheck // Nothing is read from it.
	if _, err := c.Write(make([]byte, 2000)); err != nil {
		t.Fatal(err)
	}
	h.streams(t)
}

// streams checks that a source connects to the harness and streams.
func (h *harness) streams(t *testing.T) {
	t.Helper()
	// While the address is bound again, a caller may get no answer.
	var c gosrt.Conn
	eventually.True(t, 20*time.Second, "a source to connect", func() bool {
		var err error
		c, err = h.dial("/live", passphrase)
		return err == nil
	})
	defer c.Close() //nolint:errcheck // Closing an SRT connection cannot fail.
	send(t, c, frames(4))
	eventually.True(t, 5*time.Second, "the source to attach", func() bool { return h.registry.Lookup("/live").Feed() != nil })
}

// failingListener is a socket that fails once fail is closed.
type failingListener struct {
	gosrt.Listener
	fail chan struct{}
}

func (f *failingListener) Accept2() (gosrt.ConnRequest, error) {
	type answer struct {
		req gosrt.ConnRequest
		err error
	}
	got := make(chan answer, 1)
	go func() {
		req, err := f.Listener.Accept2()
		got <- answer{req, err}
	}()
	select {
	case a := <-got:
		return a.req, a.err
	case <-f.fail:
		return nil, errors.New("the test socket failed")
	}
}

// failable makes the harness's socket fail once the channel it returns
// is closed, and its address refuse to be bound again the first refuse
// times.
func failable(t *testing.T, refuse int) (*harness, chan struct{}) {
	fail := make(chan struct{})
	h := newHarnessWith(t, 5*time.Second, func(l *Listener) {
		l.ln = &failingListener{l.ln, fail}
		bind := l.bind
		l.bind = func() (gosrt.Listener, error) {
			if refuse > 0 {
				refuse--
				return nil, errors.New("the test address is taken")
			}
			return bind()
		}
	})
	return h, fail
}

// TestSocketFails checks that when an address's socket fails, the
// sources on it end, the address is bound again, also when that takes
// more than one try, and takes sources as before.
func TestSocketFails(t *testing.T) {
	h, fail := failable(t, 2)
	c, err := h.dial("/live", passphrase)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close() //nolint:errcheck // Closing an SRT connection cannot fail.
	send(t, c, frames(4))
	m := h.registry.Lookup("/live")
	eventually.True(t, 5*time.Second, "the source to attach", func() bool { return m.Feed() != nil })
	close(fail)
	eventually.True(t, 5*time.Second, "the source on the failed socket to end", func() bool { return m.Feed() == nil })
	h.streams(t)
	logs := h.logs.String()
	for _, want := range []string{"SW-SRT-LISTEN-FAILED", "the test socket failed", "the test address is taken", "takes sources again"} {
		if !strings.Contains(logs, want) {
			t.Errorf("the log has no %q:\n%s", want, logs)
		}
	}
	if n := strings.Count(logs, "SW-SRT-REBIND-FAILED"); n != 1 {
		t.Errorf("two failures to bind were logged %d times, want once", n)
	}
	if h.listener.Closed() {
		t.Error("the listener counts as closed")
	}
}

// TestCloseWhileUnbound checks that a listener whose address cannot be
// bound again still closes, and that retiring it closes it for good.
func TestCloseWhileUnbound(t *testing.T) {
	h, fail := failable(t, math.MaxInt)
	close(fail)
	eventually.True(t, 5*time.Second, "the address to fail to bind", func() bool { return strings.Contains(h.logs.String(), "SW-SRT-REBIND-FAILED") })
	h.listener.Retire()
	if !h.listener.Closed() {
		t.Error("a retired listener without sources is not closed")
	}
	select {
	case <-h.listener.done:
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after the listener closed")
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
