// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build soak

// The soak test runs a whole server for two weeks of simulated time and
// checks what only time brings out: counters that wrap, clocks that drift
// apart, and memory, goroutines or sessions that pile up. It runs only
// with -tags soak; scripts/soak.sh runs it.

package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/xogium/skywave/internal/auth/authtest"
	"github.com/xogium/skywave/internal/codec/flac/flactest"
	"github.com/xogium/skywave/internal/codec/mp3/mp3test"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/hls/hlstest"
)

const (
	// envSoakDays overrides the number of simulated days, 14 by default.
	envSoakDays  = "SKYWAVE_SOAK_DAYS"
	soakAddr     = "192.0.2.1:8000"
	soakPassword = "secret"
	day          = 24 * time.Hour
	// sendEvery is how often the encoders send what is due.
	sendEvery = 500 * time.Millisecond
	// Fallback and mid-roll file lengths, in frames of 1152 samples at
	// 44.1 kHz: about 26 and 8 seconds.
	fallbackFrames = 1000
	midrollFrames  = 300
)

// The encoders' clocks, in parts per million of real time: one runs fast
// and the other slow, within what sound cards do, so that over two weeks
// they end minutes away from the server's clock.
const (
	mp3PPM  = 100
	flacPPM = -200
)

// The kinds of MP3 frame a listener can receive; each frame also carries
// its number.
const (
	kindLive     = 'L'
	kindFallback = 'F'
	kindMidroll  = 'M'
)

// markedFrame returns an MP3 frame with its kind and number in its data.
func markedFrame(kind byte, n uint64) []byte {
	f := mp3test.Frame(0x11)
	f[40] = kind
	binary.BigEndian.PutUint64(f[41:], n)
	return f
}

// flacFrame returns a FLAC frame of 4096 samples at 44.1 kHz with the
// frame number n, coded as UTF-8 extended to 36 bits as RFC 9639 says.
func flacFrame(n uint64) []byte {
	h := []byte{0xFF, 0xF8, 0xC9, 0x88}
	if n < 0x80 {
		h = append(h, byte(n))
	} else {
		more := 1
		for n >= 1<<(6*more+6-more) {
			more++
		}
		h = append(h, byte((0xFF<<(7-more)|n>>(6*more))&0xFF))
		for i := more - 1; i >= 0; i-- {
			h = append(h, byte((0x80|n>>(6*i)&0x3F)&0xFF))
		}
	}
	h = append(h, flactest.CRC8(h))
	h = append(h, bytes.Repeat([]byte{0x55}, 100)...)
	c := flactest.CRC16(h)
	return append(h, byte(c>>8), byte(c&0xFF))
}

// flacAudio checks that a listener of /flac receives every frame of the
// one source the mount has, in order.
type flacAudio struct {
	rest   []byte
	next   uint64
	frames int64
	fail   func(format string, args ...any)
}

func (a *flacAudio) add(b []byte) {
	a.rest = append(a.rest, b...)
	if a.frames == 0 {
		// The stream begins with fLaC and STREAMINFO, and joins the
		// source's frames partway.
		i := bytes.Index(a.rest, []byte{0xFF, 0xF8, 0xC9, 0x88})
		if i < 0 {
			return
		}
		a.rest = a.rest[i:]
	}
	for {
		if a.frames == 0 {
			if len(a.rest) < 5 {
				return
			}
			// The simulation starts the listener within the first 128
			// frames, whose numbers take one byte.
			a.next = uint64(a.rest[4])
		}
		want := flacFrame(a.next)
		if len(a.rest) < len(want) {
			break
		}
		if !bytes.Equal(a.rest[:len(want)], want) {
			a.fail("FLAC frame %d is not what came after %d frames, but % x", a.next, a.frames, a.rest[:12])
			a.rest, a.frames = nil, 0
			return
		}
		a.rest = a.rest[len(want):]
		a.next++
		a.frames++
	}
	a.rest = append([]byte(nil), a.rest...)
}

// memListener is a net.Listener whose connections stay in memory, so
// that a goroutine waiting on one does not keep the fake clock from
// advancing, as one waiting on a socket would.
type memListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func (l *memListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}
func (l *memListener) Close() error { l.once.Do(func() { close(l.closed) }); return nil }
func (l *memListener) Addr() net.Addr {
	return net.TCPAddrFromAddrPort(netip.MustParseAddrPort(soakAddr))
}

// memConn gives a pipe the addresses of a TCP connection.
type memConn struct {
	net.Conn
	local, remote net.Addr
}

func (c memConn) LocalAddr() net.Addr  { return c.local }
func (c memConn) RemoteAddr() net.Addr { return c.remote }

// dial connects a client at address from.
func (l *memListener) dial(from netip.AddrPort) (net.Conn, error) {
	client, server := net.Pipe()
	addr := net.TCPAddrFromAddrPort(from)
	select {
	case l.conns <- memConn{Conn: server, local: l.Addr(), remote: addr}:
		return memConn{Conn: client, local: addr, remote: l.Addr()}, nil
	case <-l.closed:
		return nil, errors.New("the server no longer listens")
	}
}

// countingLog counts the log's lines by level, ID and message, and keeps
// the first of each kind, so that two weeks of them take no memory.
type countingLog struct {
	mu    sync.Mutex
	count map[string]int
	first map[string]string
}

func (c *countingLog) Enabled(_ context.Context, l slog.Level) bool { return l >= slog.LevelInfo }
func (c *countingLog) WithGroup(string) slog.Handler                { return c }
func (c *countingLog) WithAttrs(a []slog.Attr) slog.Handler         { return withAttrs{c, a} }
func (c *countingLog) Handle(_ context.Context, r slog.Record) error {
	key, line := r.Level.String()+" "+r.Message, r.Time.UTC().Format(time.RFC3339)
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "id" {
			key = r.Level.String() + " " + a.Value.String()
		}
		line += " " + a.String()
		return true
	})
	c.mu.Lock()
	defer c.mu.Unlock()
	c.count[key]++
	if _, ok := c.first[key]; !ok {
		c.first[key] = r.Message + " " + line
	}
	return nil
}

type withAttrs struct {
	*countingLog
	attrs []slog.Attr
}

func (w withAttrs) WithAttrs(a []slog.Attr) slog.Handler {
	return withAttrs{w.countingLog, slices.Concat(w.attrs, a)}
}
func (w withAttrs) Handle(ctx context.Context, r slog.Record) error {
	r = r.Clone()
	r.AddAttrs(w.attrs...)
	return w.countingLog.Handle(ctx, r)
}

// soak is the simulated station.
type soak struct {
	t      *testing.T
	ln     *memListener
	port   atomic.Uint32
	begin  time.Time
	ctx    context.Context
	actors sync.WaitGroup

	// outages is the time /live had no source while its listeners could
	// be sent nothing: within reconnect_grace and source_timeout.
	outages atomic.Int64
	titles  atomic.Int64
	churned atomic.Int64
}

// client returns an HTTP client whose connections come from host.
func (s *soak) client(host string) *http.Client {
	from := netip.MustParseAddr(host)
	return &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{IdleConnTimeout: 20 * time.Second, DisableCompression: true,
			DialContext: func(context.Context, string, string) (net.Conn, error) {
				return s.ln.dial(netip.AddrPortFrom(from, uint16(20000+s.port.Add(1)%40000)))
			}},
	}
}

// do sends a request and returns the status and the whole body.
func (s *soak) do(c *http.Client, method, target string, body io.Reader, header ...string) (int, http.Header, []byte) {
	req, err := http.NewRequestWithContext(s.ctx, method, "http://"+soakAddr+target, body)
	if err != nil {
		s.t.Error(err)
		return 0, nil, nil
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	if u, p, ok := strings.Cut(req.Header.Get("X-Login"), ":"); ok {
		req.Header.Del("X-Login")
		req.SetBasicAuth(u, p)
	}
	resp, err := c.Do(req)
	if err != nil {
		if s.ctx.Err() == nil {
			s.t.Errorf("after %v: %s %s: %v", time.Since(s.begin), method, target, err)
		}
		return 0, nil, nil
	}
	defer resp.Body.Close() //nolint:errcheck // Read to its end.
	b, err := io.ReadAll(resp.Body)
	if err != nil && s.ctx.Err() == nil {
		s.t.Errorf("after %v: reading %s: %v", time.Since(s.begin), target, err)
	}
	return resp.StatusCode, resp.Header, b
}

// sleep waits for d and reports whether the simulation goes on.
func (s *soak) sleep(d time.Duration) bool {
	select {
	case <-time.After(d):
		return true
	case <-s.ctx.Done():
		return false
	}
}

func (s *soak) every(d time.Duration, f func(i int)) {
	s.actors.Go(func() {
		for i := 0; s.sleep(d); i++ {
			f(i)
		}
	})
}

// source connects an encoder to path and sends frames, each lasting
// samples at 44.1 kHz, at a clock ppm off for d. Then it closes the
// connection, or goes silent on it when stall is set, until the server
// closes it.
func (s *soak) source(path, contentType string, setup []byte, frame func(uint64) []byte, samples, ppm int, d time.Duration, stall bool) {
	c, err := s.ln.dial(netip.AddrPortFrom(netip.MustParseAddr("192.0.2.50"), uint16(20000+s.port.Add(1)%40000)))
	if err != nil {
		return
	}
	defer c.Close() //nolint:errcheck // The stream has ended.
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		br := bufio.NewReader(c)
		status, err := br.ReadString('\n')
		if err == nil && !strings.Contains(status, " 200 ") {
			s.t.Errorf("after %v: the source of %s was answered %q", time.Since(s.begin), path, status)
		}
		_, _ = io.Copy(io.Discard, br)
	}()
	_, _ = fmt.Fprintf(c, "SOURCE %s HTTP/1.0\r\nAuthorization: Basic %s\r\nContent-Type: %s\r\nUser-Agent: soak\r\n\r\n", path, base64.StdEncoding.EncodeToString([]byte("source:"+soakPassword)), contentType)
	start := time.Now()
	buf := slices.Clone(setup)
	for n := uint64(0); ; {
		elapsed := time.Since(start)
		if elapsed >= d {
			break
		}
		due := uint64(elapsed.Seconds()*(1+float64(ppm)/1e6)*44100/float64(samples)) + 1
		for ; n < due; n++ {
			buf = append(buf, frame(n)...)
		}
		if _, err := c.Write(buf); err != nil {
			if s.ctx.Err() == nil {
				s.t.Errorf("after %v: the source of %s was cut off after %v: %v", time.Since(s.begin), path, elapsed, err)
			}
			return
		}
		buf = buf[:0]
		if !s.sleep(sendEvery) {
			return
		}
	}
	if stall {
		<-gone
	}
}

// liveSource keeps /live on the air: about a day at a time, ending in
// turn with a quick reconnection, an outage of some minutes and a
// connection that goes silent.
func (s *soak) liveSource(rng *rand.Rand) {
	s.actors.Go(func() {
		for i := 0; s.ctx.Err() == nil; i++ {
			s.source("/live", "audio/mpeg", nil, func(n uint64) []byte { return markedFrame(kindLive, n) }, 1152, mp3PPM,
				18*time.Hour+rng.N(12*time.Hour), i%3 == 2)
			s.outages.Add(int64(15 * time.Second))
			gap := time.Second
			if i%3 == 1 {
				gap = 2*time.Minute + rng.N(10*time.Minute)
			}
			s.sleep(gap)
		}
	})
}

// audio checks the frames a listener of /live receives: whole, in order,
// none twice, and none missing but where a file or another source's
// stream comes between.
type audio struct {
	rest   []byte
	frames int64
	// kind and n are the last frame's.
	kind byte
	n    uint64
	// beforeFile is the last live frame before a file.
	beforeFile uint64
	changes    map[string]int
	fail       func(format string, args ...any)
}

func (a *audio) add(b []byte) {
	a.rest = append(a.rest, b...)
	for len(a.rest) >= mp3test.FrameSize {
		f := a.rest[:mp3test.FrameSize]
		if !bytes.Equal(f[:4], []byte{0xFF, 0xFB, 0x90, 0x00}) {
			a.fail("frame %d does not start with a frame header but with % x", a.frames, f[:4])
			a.rest = nil
			return
		}
		a.next(f[40], binary.BigEndian.Uint64(f[41:]))
		a.rest = a.rest[mp3test.FrameSize:]
	}
	a.rest = append([]byte(nil), a.rest...)
}

func (a *audio) next(kind byte, n uint64) {
	defer func() { a.kind, a.n, a.frames = kind, n, a.frames+1 }()
	if a.frames == 0 {
		return
	}
	switch {
	case kind == a.kind && n == a.n+1:
	case kind != a.kind:
		a.changes[string(a.kind)+" to "+string(kind)]++
		if a.kind == kindLive {
			a.beforeFile = a.n
		}
		if kind == kindLive && a.kind == kindMidroll && n <= a.beforeFile && n > 1 {
			a.fail("live frame %d came again after a mid-roll that began after frame %d", n, a.beforeFile)
		}
	case kind == kindFallback && n == 0 && a.n == fallbackFrames-1:
		a.changes["fallback file again"]++
	case kind == kindLive && n < 200:
		a.changes["another source"]++
	default:
		a.fail("after %c frame %d came frame %d", kind, a.n, n)
	}
}

// listen plays path until until, or the simulation, ends, and returns
// what it received. With icy, it takes the titles out of the stream.
func (s *soak) listen(path, host string, icy bool, until time.Duration, got func([]byte)) (titles int) {
	ctx, cancel := context.WithTimeout(s.ctx, until)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+soakAddr+path, nil)
	if err != nil {
		s.t.Error(err)
		return 0
	}
	if icy {
		req.Header.Set("Icy-MetaData", "1")
	}
	c := s.client(host)
	defer c.CloseIdleConnections()
	joined := time.Since(s.begin)
	resp, err := c.Do(req)
	if err != nil {
		if ctx.Err() == nil {
			s.t.Errorf("after %v: a listener of %s could not join: %v", joined, path, err)
		}
		return 0
	}
	defer resp.Body.Close() //nolint:errcheck // The listener leaves.
	if resp.StatusCode != http.StatusOK {
		s.t.Errorf("after %v: a listener of %s was answered %s", joined, path, resp.Status)
		return 0
	}
	br := bufio.NewReaderSize(resp.Body, 16<<10)
	interval, _ := strconv.Atoi(resp.Header.Get("Icy-Metaint"))
	if !icy {
		interval = 16 << 10
	}
	buf := make([]byte, interval)
	for {
		if _, err = io.ReadFull(br, buf); err != nil {
			break
		}
		got(buf)
		if !icy {
			continue
		}
		size, err := br.ReadByte()
		if err != nil {
			break
		}
		block := make([]byte, int(size)*16)
		if _, err := io.ReadFull(br, block); err != nil {
			break
		}
		if bytes.HasPrefix(block, []byte("StreamTitle='")) {
			titles++
		}
	}
	if ctx.Err() == nil {
		s.t.Errorf("a listener of %s that joined after %v was disconnected after %v: %v", path, joined, time.Since(s.begin)-joined, err)
	}
	return titles
}

// hlsPlayer follows path's playlist as a player does, checking each
// against the one before, and fetches every segment, whose timestamps
// must follow each other, also where the 33 bits of a packed audio
// timestamp start over.
type hlsPlayer struct {
	s          *soak
	path, host string
	fmp4       bool
	segments   int
	wraps      int
	missed     uint64
	// worst is the largest difference seen between the end of the last
	// segment's program date and the time it was listed.
	worst time.Duration
}

func (p *hlsPlayer) run() {
	s := p.s
	c := s.client(p.host)
	var media string
	var prev hlstest.Media
	var nextSeq uint64
	var nextTime float64
	at := func(base, uri string) string {
		b, err := url.Parse(base)
		if err != nil {
			s.t.Fatal(err)
		}
		u, err := b.Parse(uri)
		if err != nil {
			s.t.Fatal(err)
		}
		return u.String()
	}
	master := p.path + "/hls.m3u8"
	for s.sleep(8 * time.Second) {
		if media == "" {
			status, _, body := s.do(c, http.MethodGet, master, nil)
			if status == http.StatusNotFound || status == 0 {
				continue
			}
			if status != http.StatusOK {
				s.t.Errorf("after %v: %s was answered %d", time.Since(s.begin), master, status)
				continue
			}
			media = at(master, hlstest.CheckMultivariant(s.t, body).URI)
			prev = hlstest.Media{}
		}
		status, _, body := s.do(c, http.MethodGet, media, nil)
		if status != http.StatusOK {
			if s.ctx.Err() == nil {
				s.t.Errorf("after %v: %s was answered %d", time.Since(s.begin), media, status)
			}
			media = ""
			continue
		}
		m := hlstest.CheckMedia(s.t, body)
		if len(prev.Segments) > 0 {
			hlstest.CheckReload(s.t, prev, m)
		}
		prev = m
		for i, seg := range m.Segments {
			if p.segments > 0 && seg.Seq < nextSeq || p.segments == 0 && i < len(m.Segments)-1 {
				continue
			}
			if p.segments > 0 && seg.Seq > nextSeq {
				p.missed += seg.Seq - nextSeq
			}
			status, _, b := s.do(c, http.MethodGet, at(media, seg.URI), nil)
			if status != http.StatusOK {
				if s.ctx.Err() == nil {
					s.t.Errorf("after %v: segment %s was answered %d", time.Since(s.begin), seg.URI, status)
				}
				continue
			}
			var begins float64
			if p.fmp4 {
				begins = float64(hlstest.DecodeTime(s.t, b)) / 44100
			} else {
				ts, _ := hlstest.Timestamp(s.t, b)
				begins = float64(ts) / 90000
			}
			if p.segments > 0 && seg.Seq == nextSeq {
				const wrap = float64(1<<33) / 90000
				off := begins - nextTime
				if !p.fmp4 && off < -wrap/2 {
					off += wrap
					p.wraps++
				}
				if off < -0.03 || off > 0.03 {
					s.t.Errorf("after %v: segment %s of %s starts at %.3f s, %.3f s from where the one before ends", time.Since(s.begin), seg.URI, p.path, begins, off)
				}
			}
			nextSeq, nextTime = seg.Seq+1, begins+seg.Duration
			p.segments++
		}
		if last := m.Segments[len(m.Segments)-1]; !last.Date.IsZero() {
			end := last.Date.Add(time.Duration(last.Duration * float64(time.Second)))
			if off := time.Since(end); off.Abs() > p.worst.Abs() {
				p.worst = off
			}
		}
	}
}

// cover returns a small PNG image that differs for each i.
func cover(i int) []byte {
	img := image.NewGray(image.Rect(0, 0, 64, 64))
	for x := range 64 {
		img.SetGray(x, i%64, color.Gray{Y: uint8(i >> 6 & 0xFF)})
	}
	var b bytes.Buffer
	_ = png.Encode(&b, img) // Writing to a buffer cannot fail.
	return b.Bytes()
}

func (s *soak) setTitle(c *http.Client, i int) {
	s.titles.Add(1)
	body, contentType := io.Reader(strings.NewReader(url.Values{"title": {fmt.Sprintf("Song %d", i)}, "artist": {"Artist"}}.Encode())), "application/x-www-form-urlencoded"
	if i%5 == 0 {
		var b bytes.Buffer
		fmt.Fprintf(&b, "--x\r\nContent-Disposition: form-data; name=\"title\"\r\n\r\nSong %d\r\n--x\r\nContent-Disposition: form-data; name=\"art\"; filename=\"a.png\"\r\n\r\n%s\r\n--x--\r\n", i, cover(i))
		body, contentType = &b, "multipart/form-data; boundary=x"
	}
	status, _, answer := s.do(c, http.MethodPost, "/live/metadata", body, "Content-Type", contentType, "X-Login", "source:"+soakPassword)
	// Without a source there is nothing to title.
	if status != http.StatusOK && status != http.StatusConflict && status != http.StatusNotFound && s.ctx.Err() == nil {
		s.t.Errorf("after %v: a title update was answered %d %s", time.Since(s.begin), status, answer)
	}
}

// usage is what the server and the simulation hold at one moment.
type usage struct {
	heap       uint64
	goroutines int
}

func measure() usage {
	var m runtime.MemStats
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&m)
	return usage{heap: m.HeapAlloc, goroutines: runtime.NumGoroutine()}
}

func soakConfig(t *testing.T) (*config.Config, string) {
	dir := t.TempDir()
	write := func(name string, content []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	file := func(name string, kind byte, frames uint64) string {
		var b []byte
		for n := range frames {
			b = append(b, markedFrame(kind, n)...)
		}
		return write(name, b)
	}
	hash := authtest.Hash(t, soakPassword)
	path := write("skywave.toml", fmt.Appendf(nil, `[server]
listen = [%q]
metrics_from = ["192.0.2.0/24"]
state_dir = %q

[admin]
password_hash = %q

[mount_defaults]
source_password_hash = %q
hls_segment = "4s"

[[mount]]
path = "/live"
fallback_file = %q
midroll_files = [%q]
midroll_interval = "1h"

[[mount]]
path = "/flac"
dejitter_buffer = "2s"
`, soakAddr, dir, hash, hash, file("fallback.mp3", kindFallback, fallbackFrames), file("midroll.mp3", kindMidroll, midrollFrames)))
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return cfg, path
}

func TestSoak(t *testing.T) {
	days := 14
	if v := os.Getenv(envSoakDays); v != "" {
		var err error
		if days, err = strconv.Atoi(v); err != nil || days < 2 {
			t.Fatalf("%s is %q, want a number of days, at least 2", envSoakDays, v)
		}
	}
	// The goroutines take turns, so more processors only add the cost of
	// waking each other.
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	// The heap is small and much passes through it. measure collects it
	// before it looks.
	defer debug.SetGCPercent(debug.SetGCPercent(1000))
	cfg, path := soakConfig(t)
	synctest.Test(t, func(t *testing.T) { runSoak(t, cfg, path, days) })
}

func runSoak(t *testing.T, cfg *config.Config, path string, days int) {
	logs := &countingLog{count: map[string]int{}, first: map[string]string{}}
	server, err := New(cfg, slog.New(logs), Options{ConfigPath: path})
	if err != nil {
		t.Fatal(err)
	}
	ln := &memListener{conns: make(chan net.Conn), closed: make(chan struct{})}
	server.bind = func(string) (net.Listener, error) { return ln, nil }
	serverCtx, stopServer := context.WithCancel(t.Context())
	defer stopServer()
	_, done := start(serverCtx, t, server)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	s := &soak{t: t, ln: ln, begin: time.Now(), ctx: ctx}
	rng := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // The run must be the same every time.

	s.liveSource(rand.New(rand.NewPCG(3, 4))) //nolint:gosec // As above.
	s.actors.Go(func() {
		s.source("/flac", "audio/flac", append([]byte("fLaC"), flactest.StreamInfo(true)...), flacFrame, 4096, flacPPM, 1000*day, false)
	})
	s.sleep(5 * time.Second)

	// A listener that stays the whole time, and one of /flac.
	loyal := &audio{changes: map[string]int{}, fail: func(format string, args ...any) {
		t.Errorf("after %v, the lasting listener: %s", time.Since(s.begin), fmt.Sprintf(format, args...))
	}}
	var titles int
	s.actors.Go(func() { titles = s.listen("/live", "198.51.100.1", true, 1000*day, loyal.add) })
	lossless := &flacAudio{fail: func(format string, args ...any) {
		t.Errorf("after %v, the listener of /flac: %s", time.Since(s.begin), fmt.Sprintf(format, args...))
	}}
	s.actors.Go(func() { s.listen("/flac", "198.51.100.2", false, 1000*day, lossless.add) })
	live := &hlsPlayer{s: s, path: "/live", host: "198.51.100.3"}
	flac := &hlsPlayer{s: s, path: "/flac", host: "198.51.100.4", fmp4: true}
	s.actors.Go(live.run)
	s.actors.Go(flac.run)

	// Listeners that come and go, from many addresses.
	s.every(7*time.Minute, func(i int) {
		path, host := []string{"/live", "/flac"}[i%2], fmt.Sprintf("203.0.%d.%d", i>>8&0xFF, i&0xFF)
		stay := time.Minute + rng.N(40*time.Minute)
		s.actors.Go(func() {
			a := &audio{changes: map[string]int{}, fail: func(format string, args ...any) { t.Errorf("a passing listener: "+format, args...) }}
			got := a.add
			if path == "/flac" {
				got = func([]byte) {}
			}
			s.listen(path, host, i%4 == 0, stay, got)
			s.churned.Add(1)
		})
	})
	encoder, monitor := s.client("192.0.2.50"), s.client("192.0.2.60")
	s.every(3*time.Minute, func(i int) { s.setTitle(encoder, i) })
	s.every(5*time.Minute, func(int) {
		for _, target := range []string{"/metrics", "/status-json.xsl", "/live/metadata", "/live/metadata-history", "/live/listen", "/"} {
			if status, _, body := s.do(monitor, http.MethodGet, target, nil); status != http.StatusOK && s.ctx.Err() == nil {
				t.Errorf("after %v: %s was answered %d %s", time.Since(s.begin), target, status, body)
			}
		}
	})
	// Password guesses, each from an address of its own, and a sign-in to
	// the web admin that is never signed out of.
	s.every(17*time.Minute, func(i int) {
		c := s.client(fmt.Sprintf("2001:db8::%x:1", i+1))
		defer c.CloseIdleConnections()
		if status, _, _ := s.do(c, http.MethodGet, "/api/v1/status", nil, "X-Login", "admin:wrong"); status != http.StatusUnauthorized && s.ctx.Err() == nil {
			t.Errorf("after %v: a wrong password was answered %d", time.Since(s.begin), status)
		}
	})
	s.every(6*time.Hour, func(int) {
		form := url.Values{"user": {"admin"}, "password": {soakPassword}}.Encode()
		if status, _, _ := s.do(monitor, http.MethodPost, "/admin/sign-in", strings.NewReader(form), "Content-Type", "application/x-www-form-urlencoded"); status != http.StatusSeeOther && s.ctx.Err() == nil {
			t.Errorf("after %v: signing in was answered %d", time.Since(s.begin), status)
		}
	})
	s.every(day, func(int) {
		if status, _, body := s.do(monitor, http.MethodPost, "/api/v1/reload", nil, "X-Login", "admin:"+soakPassword); status != http.StatusOK && s.ctx.Err() == nil {
			t.Errorf("after %v: the reload was answered %d %s", time.Since(s.begin), status, body)
		}
	})

	// The first day fills caches, histories and pools; from then on
	// nothing may grow. A failure ends the run.
	var baseline usage
	s.sleep(day)
	for d := 1; d <= days && !t.Failed(); d++ {
		u := measure()
		t.Logf("day %2d: %6d KiB of heap, %d goroutines, %d frames, %d HLS segments", d, u.heap>>10, u.goroutines, loyal.frames, live.segments)
		if d == 1 {
			baseline = u
		}
		if u.heap > baseline.heap+2<<20 {
			t.Errorf("the heap grew from %d KiB after a day to %d KiB after %d", baseline.heap>>10, u.heap>>10, d)
		}
		if u.goroutines > baseline.goroutines+40 {
			t.Errorf("%d goroutines run after %d days, against %d after one", u.goroutines, d, baseline.goroutines)
		}
		if d < days {
			s.sleep(day)
		}
	}
	status, _, body := s.do(monitor, http.MethodGet, "/api/v1/mounts", nil, "X-Login", "admin:"+soakPassword)
	if status != http.StatusOK || !json.Valid(body) {
		t.Errorf("the mounts were answered %d", status)
	}
	elapsed := time.Since(s.begin)
	t.Logf("mounts at the end: %s", body)

	stop()
	s.actors.Wait()
	stopServer()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v", err)
	}
	encoder.CloseIdleConnections()
	monitor.CloseIdleConnections()

	played := time.Duration(float64(loyal.frames) * 1152 / 44100 * float64(time.Second))
	t.Logf("%v passed; the lasting listener received %v of audio (%v), %d titles of %d; changes %v; %d passing listeners",
		elapsed, played, played-elapsed, titles, s.titles.Load(), loyal.changes, s.churned.Load())
	if low := elapsed - time.Duration(s.outages.Load()) - time.Minute; played < low {
		t.Errorf("the lasting listener received %v of audio in %v, less than %v", played, elapsed, low)
	}
	if want := int64(elapsed.Seconds() * (1 + flacPPM/1e6) * 44100 / 4096); lossless.frames < want-200 || lossless.frames > want+200 {
		t.Errorf("the listener of /flac received %d frames in %v, want about %d", lossless.frames, elapsed, want)
	}
	for _, p := range []*hlsPlayer{live, flac} {
		t.Logf("HLS %s: %d segments, %d missed, timestamps started over %d times, program dates at most %v from the clock", p.path, p.segments, p.missed, p.wraps, p.worst)
		if p.missed > 0 {
			t.Errorf("the HLS player of %s missed %d segments", p.path, p.missed)
		}
		if p.worst.Abs() > 30*time.Second {
			t.Errorf("the program dates of %s were %v from the clock", p.path, p.worst)
		}
	}
	keys := make([]string, 0, len(logs.count))
	for k := range logs.count {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		t.Logf("log %6d %s: %s", logs.count[k], k, logs.first[k])
		switch level, id, _ := strings.Cut(k, " "); {
		case level != "WARN" && level != "ERROR":
		case slices.Contains([]string{"SW-ADMIN-AUTH-FAILED", "SW-METADATA-REFUSED", "SW-SOURCE-TIMEOUT"}, id):
			// The guesses, titles during an outage, and silent sources.
		default:
			t.Errorf("the server logged a warning that nothing in the simulation calls for: %s", logs.first[k])
		}
	}
}
