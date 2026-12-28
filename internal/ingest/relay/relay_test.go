// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package relay

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/art"
	"github.com/xogium/skywave/internal/codec/mp3/mp3test"
	"github.com/xogium/skywave/internal/codec/ogg"
	"github.com/xogium/skywave/internal/codec/ogg/oggtest"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/eventually"
	"github.com/xogium/skywave/internal/ingest/pump"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/observe/observetest"
)

// testHash is a valid argon2id hash; no test logs in with it.
const testHash = "$argon2id$v=19$m=64,t=1,p=1$c2FsdHNhbHRzYWx0c2FsdA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

// icyBlock returns text as an ICY metadata block with its length byte.
func icyBlock(text string) []byte {
	units := (len(text) + 15) / 16
	out := []byte{byte(units)} //nolint:gosec // Test blocks are short.
	out = append(out, text...)
	return append(out, make([]byte, units*16-len(text))...)
}

// upstream is a server that answers each connection with serve, keeping
// it open until serve returns.
type upstream struct {
	addr     string
	mu       sync.Mutex
	requests []string
}

func newUpstream(t *testing.T, serve func(n int, req string, c net.Conn)) *upstream {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	u := &upstream{addr: ln.Addr().String()}
	var wg sync.WaitGroup
	wg.Go(func() {
		for n := 0; ; n++ {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			br := bufio.NewReader(c)
			var req strings.Builder
			for {
				line, err := br.ReadString('\n')
				req.WriteString(line)
				if err != nil || line == "\r\n" {
					break
				}
			}
			u.mu.Lock()
			u.requests = append(u.requests, req.String())
			u.mu.Unlock()
			wg.Go(func() {
				defer func() { _ = c.Close() }()
				serve(n, req.String(), c)
			})
		}
	})
	t.Cleanup(func() { _ = ln.Close(); wg.Wait() })
	return u
}

func (u *upstream) count() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.requests)
}

func (u *upstream) request(i int) string {
	u.mu.Lock()
	defer u.mu.Unlock()
	if i >= len(u.requests) {
		return ""
	}
	return u.requests[i]
}

// artwork returns the artwork_url of the mount's metadata.
func (h *harness) artwork() string {
	b := h.reg.Lookup("/relayed").Output().Metadata()
	if b == nil {
		return ""
	}
	for _, f := range b.Fields() {
		if f.Name == meta.FieldArtworkURL {
			return f.Value
		}
	}
	return ""
}

// harness runs a Manager over a registry with the mount /relayed.
type harness struct {
	art    *art.Store
	logs   *observetest.Logs
	reg    *mount.Registry
	mg     *Manager
	events *observetest.Events
	cancel context.CancelFunc
}

func newHarness(t *testing.T, relayURL, passwordFile string) *harness {
	t.Helper()
	mc := config.Mount{Path: "/relayed", RelayURL: relayURL, RelayPasswordFile: passwordFile, MountSettings: config.DefaultMountSettings()}
	mc.SourcePasswordHash = testHash
	reg, err := mount.NewRegistry(mc.MountSettings, []config.Mount{mc}, 0)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := Prepare([]config.Mount{mc})
	if err != nil {
		t.Fatal(err)
	}
	ev := &observetest.Events{}
	store := art.NewStore(art.Settings{MaxBytes: 1 << 16, MaxTotal: 1 << 20})
	logs := &observetest.Logs{}
	mg := NewManager(Options{
		Mounts: reg, Pump: pump.New(&observe.Counters{}, ev), Events: ev, Log: observe.NewLogger(logs, observe.Options{}), Art: store,
		retry: func(int) time.Duration { return 10 * time.Millisecond }, failedAfter: 50 * time.Millisecond,
	})
	ctx, cancel := context.WithCancel(context.Background())
	mg.Start(ctx, plan)
	h := &harness{art: store, logs: logs, reg: reg, mg: mg, events: ev, cancel: cancel}
	t.Cleanup(func() { cancel(); mg.Wait() })
	return h
}

func (h *harness) received() []byte {
	rd, _, ok := h.reg.Lookup("/relayed").Output().Join(1 << 30)
	if !ok {
		return nil
	}
	// A Read stops where the metadata changes.
	var all [][]byte
	for {
		bufs, err := rd.Read(nil, 1<<30)
		if err != nil || len(bufs) == 0 {
			return bytes.Join(all, nil)
		}
		all = append(all, bufs...)
	}
}

// streamICY answers with an ICY stream of frames, each followed by an
// ICY block, the first carrying title, then waits for done.
func streamICY(title string, frames int, done <-chan struct{}) func(int, string, net.Conn) {
	return func(_ int, _ string, c net.Conn) {
		var b bytes.Buffer
		b.WriteString("ICY 200 OK\r\ncontent-type: audio/mpeg\r\nicy-metaint: 417\r\n\r\n")
		for i := range frames {
			b.Write(mp3test.Frame(byte(i + 1)))
			if i == 0 {
				b.Write(icyBlock(title))
			} else {
				b.WriteByte(0)
			}
		}
		if _, err := c.Write(b.Bytes()); err != nil {
			return
		}
		<-done
	}
}

func TestRelayStreams(t *testing.T) {
	done := make(chan struct{})
	defer close(done)
	up := newUpstream(t, streamICY("StreamTitle='Artist - Song';StreamUrl='https://example.com/a.jpg';", 20, done))
	dir := t.TempDir()
	pwFile := filepath.Join(dir, "relay-password")
	if err := os.WriteFile(pwFile, []byte("hackme\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, "http://relay@"+up.addr+"/live", pwFile)
	// The last of the 20 frames waits for a header after it, which the
	// upstream never sends.
	eventually.True(t, 5*time.Second, "the relayed audio", func() bool { return bytes.Contains(h.received(), mp3test.Frame(19)) })
	if got := h.received(); bytes.Contains(got, []byte("StreamTitle")) {
		t.Error("the ICY metadata block reached the mount's audio")
	}
	m := h.reg.Lookup("/relayed")
	eventually.True(t, 5*time.Second, "the relayed metadata", func() bool {
		b := m.Output().Metadata()
		return b != nil && b.Title() == "Artist - Song"
	})
	var art string
	for _, f := range m.Output().Metadata().Fields() {
		if f.Name == meta.FieldArtworkURL {
			art = f.Value
		}
	}
	if art != "https://example.com/a.jpg" {
		t.Errorf("artwork_url = %q, want the StreamUrl", art)
	}
	req := up.request(0)
	for _, want := range []string{"GET /live HTTP/1.0\r\n", "Icy-MetaData: 1\r\n", "Authorization: Basic cmVsYXk6aGFja21l\r\n", "User-Agent: Skywave\r\n"} {
		if !strings.Contains(req, want) {
			t.Errorf("the relay's request lacks %q:\n%s", want, req)
		}
	}
	if !h.events.Has(observe.EventSourceConnected) {
		t.Error("no source_connected event")
	}
}

func TestRelayReconnects(t *testing.T) {
	done := make(chan struct{})
	defer close(done)
	up := newUpstream(t, func(n int, _ string, c net.Conn) {
		if n == 0 {
			// The first stream ends at once.
			_, _ = io.WriteString(c, "HTTP/1.0 200 OK\r\nContent-Type: audio/mpeg\r\n\r\n")
			_, _ = c.Write(bytes.Repeat(mp3test.Frame(1), 5))
			return
		}
		streamICY("StreamTitle='Second';", 5, done)(n, "", c)
	})
	h := newHarness(t, "http://"+up.addr+"/live", "")
	eventually.True(t, 5*time.Second, "a second connection", func() bool { return up.count() >= 2 })
	eventually.True(t, 5*time.Second, "the second stream's metadata", func() bool {
		b := h.reg.Lookup("/relayed").Output().Metadata()
		return b != nil && b.Title() == "Second"
	})
}

func TestRelayKilledReconnects(t *testing.T) {
	done := make(chan struct{})
	defer close(done)
	up := newUpstream(t, streamICY("StreamTitle='Live';", 5, done))
	h := newHarness(t, "http://"+up.addr+"/live", "")
	eventually.True(t, 5*time.Second, "the relay to attach", func() bool { return up.count() == 1 && len(h.received()) > 0 })
	eventually.True(t, 5*time.Second, "the source to be disconnected", func() bool { return h.reg.Lookup("/relayed").KillSource() })
	eventually.True(t, 5*time.Second, "the relay to reconnect", func() bool { return up.count() >= 2 })
	if !h.events.Has(observe.EventSourceEnded, observe.Field{Name: "reason", Value: "killed"}) {
		t.Error("no source_ended event with reason killed")
	}
}

func TestRelayFailedAndRecovered(t *testing.T) {
	done := make(chan struct{})
	defer close(done)
	var mu sync.Mutex
	serving := false
	up := newUpstream(t, func(n int, _ string, c net.Conn) {
		mu.Lock()
		ok := serving
		mu.Unlock()
		if !ok {
			_, _ = io.WriteString(c, "HTTP/1.0 404 Not Found\r\n\r\n")
			return
		}
		streamICY("StreamTitle='Back';", 5, done)(n, "", c)
	})
	h := newHarness(t, "http://"+up.addr+"/live", "")
	eventually.True(t, 5*time.Second, "relay_failed", func() bool { return h.events.Has(observe.EventRelayFailed) })
	if st := h.mg.Status()["/relayed"]; !st.Failed || st.Failures == 0 {
		t.Errorf("Status after relay_failed = %+v, want failed with failures counted", st)
	}
	if h.events.Has(observe.EventRelayRecovered) {
		t.Fatal("relay_recovered came before the upstream served a stream")
	}
	mu.Lock()
	serving = true
	mu.Unlock()
	eventually.True(t, 5*time.Second, "relay_recovered", func() bool { return h.events.Has(observe.EventRelayRecovered) })
	if st := h.mg.Status()["/relayed"]; st.Failed {
		t.Errorf("Status after relay_recovered = %+v, want not failed", st)
	}
}

// TestRelayWithoutAudioFails checks that an upstream that answers with a
// stream but sends no audio counts as one without a stream: relay_failed
// is sent, and relay_recovered only once audio arrives.
func TestRelayWithoutAudioFails(t *testing.T) {
	done := make(chan struct{})
	defer close(done)
	var serving atomic.Bool
	up := newUpstream(t, func(n int, _ string, c net.Conn) {
		if !serving.Load() {
			_, _ = io.WriteString(c, "HTTP/1.0 200 OK\r\nContent-Type: audio/mpeg\r\n\r\n")
			return
		}
		streamICY("StreamTitle='Back';", 5, done)(n, "", c)
	})
	h := newHarness(t, "http://"+up.addr+"/live", "")
	eventually.True(t, 5*time.Second, "relay_failed", func() bool { return h.events.Has(observe.EventRelayFailed) })
	tried := up.count()
	eventually.True(t, 5*time.Second, "more attempts", func() bool { return up.count() >= tried+3 })
	if h.events.Has(observe.EventRelayRecovered) {
		t.Error("relay_recovered came without any audio")
	}
	if !strings.Contains(h.logs.String(), "ended before any audio arrived") {
		t.Errorf("the log does not say why the attempts failed:\n%s", h.logs.String())
	}
	serving.Store(true)
	eventually.True(t, 5*time.Second, "relay_recovered", func() bool { return h.events.Has(observe.EventRelayRecovered) })
}

// TestRelayPanicEndsAttempt checks that a panic in a relay ends that
// attempt only, and that the relay tries again.
func TestRelayPanicEndsAttempt(t *testing.T) {
	mc := config.Mount{Path: "/relayed", RelayURL: "http://192.0.2.1/live", MountSettings: config.DefaultMountSettings()}
	mc.SourcePasswordHash = testHash
	reg, err := mount.NewRegistry(mc.MountSettings, []config.Mount{mc}, 0)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := Prepare([]config.Mount{mc})
	if err != nil {
		t.Fatal(err)
	}
	logs := &observetest.Logs{}
	var dials atomic.Int32
	mg := NewManager(Options{
		Mounts: reg, Pump: pump.New(&observe.Counters{}, nil), Log: observe.NewLogger(logs, observe.Options{}),
		Dial: func(context.Context, string, string) (net.Conn, error) {
			dials.Add(1)
			panic("boom")
		},
		retry: func(int) time.Duration { return time.Millisecond },
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer func() { cancel(); mg.Wait() }()
	mg.Start(ctx, plan)
	eventually.True(t, 5*time.Second, "three attempts", func() bool { return dials.Load() >= 3 })
	for _, want := range []string{"id=SW-HTTP-PANIC", "mount=/relayed", "panic=boom", "stack="} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("the log lacks %q:\n%s", want, logs.String())
		}
	}
}

func TestRelayRefusesContentType(t *testing.T) {
	up := newUpstream(t, func(_ int, _ string, c net.Conn) {
		_, _ = io.WriteString(c, "HTTP/1.0 200 OK\r\nContent-Type: text/html\r\n\r\n<html>")
	})
	h := newHarness(t, "http://"+up.addr+"/live", "")
	eventually.True(t, 5*time.Second, "a few attempts", func() bool { return up.count() >= 3 })
	if h.events.Has(observe.EventSourceConnected) {
		t.Error("a text/html upstream was attached to the mount")
	}
}

func TestApply(t *testing.T) {
	done := make(chan struct{})
	defer close(done)
	up := newUpstream(t, streamICY("StreamTitle='Live';", 5, done))
	h := newHarness(t, "http://"+up.addr+"/live", "")
	eventually.True(t, 5*time.Second, "the relay to attach", func() bool { return h.events.Has(observe.EventSourceConnected) })

	same, err := Prepare([]config.Mount{{Path: "/relayed", RelayURL: "http://" + up.addr + "/live"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := h.mg.Apply(same); len(got.Started)+len(got.Stopped)+len(got.Restarted) != 0 {
		t.Errorf("Apply of the same relays changed %+v", got)
	}
	moved, err := Prepare([]config.Mount{{Path: "/relayed", RelayURL: "http://" + up.addr + "/other"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := h.mg.Apply(moved); len(got.Restarted) != 1 {
		t.Errorf("Apply of a changed relay_url = %+v, want one restart", got)
	}
	eventually.True(t, 5*time.Second, "the restarted relay", func() bool { return strings.HasPrefix(up.request(up.count()-1), "GET /other ") })
	if !h.events.Has(observe.EventSourceEnded, observe.Field{Name: "reason", Value: "relay_changed"}) {
		t.Error("no source_ended event with reason relay_changed")
	}
	// A relay that stops before its stream attached ends no source.
	eventually.True(t, 5*time.Second, "the restarted relay to attach", func() bool {
		attached := 0
		for _, e := range h.events.Get() {
			if e.Name == observe.EventSourceConnected {
				attached++
			}
		}
		return attached == 2
	})
	if got := h.mg.Apply(&Plan{}); len(got.Stopped) != 1 {
		t.Errorf("Apply without relays = %+v, want one stop", got)
	}
	eventually.True(t, 5*time.Second, "the removed relay to end", func() bool {
		return h.events.Has(observe.EventSourceEnded, observe.Field{Name: "reason", Value: "relay_removed"})
	})
}

func TestPrepare(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	good := write("good", "secret\r\n")
	plan, err := Prepare([]config.Mount{
		{Path: "/local"},
		{Path: "/relayed", RelayURL: "https://relay@example.com/live", RelayPasswordFile: good},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.relays) != 1 || plan.relays[0].Password != "secret" || plan.relays[0].Mount != "/relayed" {
		t.Errorf("Prepare = %+v", plan.relays)
	}
	for _, tt := range []struct{ name, file string }{
		{"missing", filepath.Join(dir, "missing")},
		{"empty", write("empty", "\n")},
		{"two lines", write("two", "a\nb\n")},
		{"too large", write("large", strings.Repeat("a", maxPasswordBytes+1))},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Prepare([]config.Mount{{Path: "/relayed", RelayURL: "https://relay@example.com/live", RelayPasswordFile: tt.file}})
			if err == nil || !strings.Contains(err.Error(), "mount /relayed has a relay_password_file") {
				t.Errorf("Prepare = %v, want an error naming the mount", err)
			}
		})
	}
}

func TestBackoff(t *testing.T) {
	for _, tt := range []struct {
		failures int
		base     time.Duration
	}{{1, FirstRetry}, {2, 2 * FirstRetry}, {3, 4 * FirstRetry}, {7, MaxRetry}, {100, MaxRetry}} {
		for range 20 {
			d := backoff(tt.failures)
			lo, hi := tt.base*8/10, tt.base*12/10
			if d < lo || d > hi {
				t.Errorf("backoff(%d) = %v, want between %v and %v", tt.failures, d, lo, hi)
			}
		}
	}
}

func TestMetadataBlock(t *testing.T) {
	for _, tt := range []struct {
		name, block, title, art string
		fields                  int
		none                    bool
	}{
		{name: "title", block: "StreamTitle='A - B';", title: "A - B"},
		{name: "utf-8 title", block: "StreamTitle='Beyoncé – Déjà Vu';", title: "Beyoncé – Déjà Vu"},
		{name: "windows-1252 title", block: "StreamTitle='Beyonc\xe9 \x96 D\xe9j\xe0 Vu';", title: "Beyoncé – Déjà Vu"},
		{name: "no title", block: "StreamUrl='https://example.com/a.jpg';", none: true},
		{name: "art", block: "StreamTitle='A';StreamUrl='http://example.com/a.png';", title: "A", art: "http://example.com/a.png", fields: 1},
		{name: "art not http", block: "StreamTitle='A';StreamUrl='javascript:alert(1)';", title: "A"},
		{name: "json", block: `StreamTitle='A - B';json='{"artist":"A","title":"B","album":"C"}';`, title: "A - B", fields: 3},
		{name: "bad json", block: `StreamTitle='A';json='{';`, title: "A"},
		{name: "art path", block: "StreamTitle='A';StreamUrl='/art/live/1.jpg';", title: "A", art: "http://example.com/art/live/1.jpg", fields: 1},
		{name: "art in json", block: `StreamTitle='A';json='{"artwork_url":"https://example.net/b.jpg"}';`, title: "A", art: "https://example.net/b.jpg", fields: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := metadataBlock([]byte(tt.block), mustURL(t, "http://example.com/live"))
			if tt.none {
				if b != nil {
					t.Errorf("metadataBlock = %q, want nil", b.Title())
				}
				return
			}
			if b == nil || b.Title() != tt.title {
				t.Fatalf("metadataBlock = %v, want title %q", b, tt.title)
			}
			if len(b.Fields()) != tt.fields {
				t.Errorf("fields = %v, want %d", b.Fields(), tt.fields)
			}
			var art string
			for _, f := range b.Fields() {
				if f.Name == meta.FieldArtworkURL {
					art = f.Value
				}
			}
			if art != tt.art {
				t.Errorf("artwork_url = %q, want %q", art, tt.art)
			}
		})
	}
}

// pngImage is the start of a PNG file, which is all the art store
// looks at.
var pngImage = append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'}, bytes.Repeat([]byte{1}, 100)...)

func TestRelayStoresArt(t *testing.T) {
	done := make(chan struct{})
	defer close(done)
	stream := streamICY("StreamTitle='With Art';StreamUrl='/cover.png';", 5, done)
	up := newUpstream(t, func(n int, req string, c net.Conn) {
		if strings.HasPrefix(req, "GET /cover.png ") {
			_, _ = fmt.Fprintf(c, "HTTP/1.1 200 OK\r\nContent-Type: image/png\r\nContent-Length: %d\r\n\r\n", len(pngImage))
			_, _ = c.Write(pngImage)
			return
		}
		stream(n, req, c)
	})
	h := newHarness(t, "http://"+up.addr+"/live", "")
	eventually.True(t, 5*time.Second, "the stored art", func() bool { return strings.HasPrefix(h.artwork(), "/art/relayed/") })
	sum := sha256.Sum256(pngImage)
	if want := "/art/relayed/" + hex.EncodeToString(sum[:]) + ".png"; h.artwork() != want {
		t.Errorf("artwork_url = %q, want %q", h.artwork(), want)
	}
	if h.art.Get("/relayed", hex.EncodeToString(sum[:])) == nil {
		t.Error("the art store does not hold the image")
	}
	if b := h.reg.Lookup("/relayed").Output().Metadata(); b.Title() != "With Art" {
		t.Errorf("title = %q", b.Title())
	}
}

func TestRelayArtFailed(t *testing.T) {
	done := make(chan struct{})
	defer close(done)
	stream := streamICY("StreamTitle='Missing Art';StreamUrl='/missing.png';", 5, done)
	up := newUpstream(t, func(n int, req string, c net.Conn) {
		if strings.HasPrefix(req, "GET /missing.png ") {
			_, _ = io.WriteString(c, "HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\n\r\n")
			return
		}
		stream(n, req, c)
	})
	h := newHarness(t, "http://"+up.addr+"/live", "")
	want := "http://" + up.addr + "/missing.png"
	eventually.True(t, 5*time.Second, "the upstream's artwork_url", func() bool { return h.artwork() == want })
	if !strings.Contains(h.logs.String(), "SW-RELAY-ART-FAILED") {
		t.Errorf("the failure was not logged:\n%s", h.logs.String())
	}
}

// TestRelayFields checks that a relay takes every update another Skywave
// accepts, up to the most fields one may hold, and says why it leaves out
// those it cannot use, once for each stream.
func TestRelayFields(t *testing.T) {
	block := func(n int, art string) string {
		fields := map[string]string{"song": "Full"}
		for i := range n {
			fields[fmt.Sprintf("field_%d", i)] = "x"
		}
		js, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		return "StreamTitle='Full';" + art + "json='" + string(js) + "';"
	}
	for _, tt := range []struct {
		name, block string
		fields      int
		log         string
	}{
		{"most fields", block(meta.MaxFields, ""), meta.MaxFields, ""},
		{"too many fields", block(meta.MaxFields+1, ""), 0, "more than 32 fields"},
		{"no room for the art", block(meta.MaxFields, "StreamUrl='https://example.com/a.jpg';"), meta.MaxFields, "more than 32 fields"},
		{"not an object", "StreamTitle='Full';json='[]';", 0, "not an object"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			done := make(chan struct{})
			defer close(done)
			// The last block repeats the problem with another title.
			up := newUpstream(t, func(_ int, _ string, c net.Conn) {
				var b bytes.Buffer
				b.WriteString("ICY 200 OK\r\ncontent-type: audio/mpeg\r\nicy-metaint: 417\r\n\r\n")
				for i, data := range []string{tt.block, "", strings.Replace(tt.block, "Full", "Last", 1), "", ""} {
					b.Write(mp3test.Frame(byte(i + 1)))
					if data == "" {
						b.WriteByte(0)
					} else {
						b.Write(icyBlock(data))
					}
				}
				if _, err := c.Write(b.Bytes()); err == nil {
					<-done
				}
			})
			h := newHarness(t, "http://"+up.addr+"/live", "")
			var got *meta.Block
			eventually.True(t, 5*time.Second, "the last title", func() bool {
				got = h.reg.Lookup("/relayed").Output().Metadata()
				return got != nil && got.Title() == "Last"
			})
			if n := len(got.Fields()); n != tt.fields {
				t.Errorf("the mount has %d fields, want %d", n, tt.fields)
			}
			logs, want := h.logs.String(), 0
			if tt.log != "" {
				want = 1
			}
			if n := strings.Count(logs, "SW-RELAY-FIELDS-LEFT-OUT"); n != want || !strings.Contains(logs, tt.log) {
				t.Errorf("the fields left out were logged %d times, want %d with %q:\n%s", n, want, tt.log, logs)
			}
		})
	}
}

// TestRelayArtRedirect checks that cover art redirected on the
// upstream's own host is fetched, and that art redirected to another
// host is not: the other host gets no request, and artwork_url keeps
// the upstream's URL.
func TestRelayArtRedirect(t *testing.T) {
	t.Run("same host", func(t *testing.T) {
		done := make(chan struct{})
		defer close(done)
		stream := streamICY("StreamTitle='Moved Art';StreamUrl='/moved.png';", 5, done)
		up := newUpstream(t, func(n int, req string, c net.Conn) {
			switch {
			case strings.HasPrefix(req, "GET /moved.png "):
				_, _ = io.WriteString(c, "HTTP/1.1 302 Found\r\nLocation: /cover.png\r\nContent-Length: 0\r\n\r\n")
			case strings.HasPrefix(req, "GET /cover.png "):
				_, _ = fmt.Fprintf(c, "HTTP/1.1 200 OK\r\nContent-Type: image/png\r\nContent-Length: %d\r\n\r\n", len(pngImage))
				_, _ = c.Write(pngImage)
			default:
				stream(n, req, c)
			}
		})
		h := newHarness(t, "http://"+up.addr+"/live", "")
		eventually.True(t, 5*time.Second, "the stored art", func() bool { return strings.HasPrefix(h.artwork(), "/art/relayed/") })
	})
	t.Run("other host", func(t *testing.T) {
		var asked atomic.Bool
		other := newUpstream(t, func(_ int, _ string, c net.Conn) {
			asked.Store(true)
			_, _ = fmt.Fprintf(c, "HTTP/1.1 200 OK\r\nContent-Type: image/png\r\nContent-Length: %d\r\n\r\n", len(pngImage))
			_, _ = c.Write(pngImage)
		})
		_, port, err := net.SplitHostPort(other.addr)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		defer close(done)
		stream := streamICY("StreamTitle='Moved Art';StreamUrl='/moved.png';", 5, done)
		up := newUpstream(t, func(n int, req string, c net.Conn) {
			if strings.HasPrefix(req, "GET /moved.png ") {
				// The same machine under another name, as a host on
				// the server's own network would be.
				_, _ = io.WriteString(c, "HTTP/1.1 302 Found\r\nLocation: http://localhost:"+port+"/cover.png\r\nContent-Length: 0\r\n\r\n")
				return
			}
			stream(n, req, c)
		})
		h := newHarness(t, "http://"+up.addr+"/live", "")
		want := "http://" + up.addr + "/moved.png"
		eventually.True(t, 5*time.Second, "the upstream's artwork_url", func() bool { return h.artwork() == want })
		eventually.True(t, 5*time.Second, "the refusal to be logged", func() bool { return strings.Contains(h.logs.String(), "SW-RELAY-ART-FAILED") })
		if asked.Load() {
			t.Error("the other host was asked for the image")
		}
	})
}

// TestRelayOggJoinedLate relays an Ogg stream that has run for hours, as
// another server sends it to a listener: its headers, then pages whose
// granule positions count from its start. The relay must not take that
// time for audio sent ahead of real time, which would have it stop
// reading.
func TestRelayOggJoinedLate(t *testing.T) {
	t.Parallel()
	const pages = 40
	up := newUpstream(t, func(_ int, _ string, c net.Conn) {
		_, _ = io.WriteString(c, "HTTP/1.0 200 OK\r\nContent-Type: audio/ogg\r\n\r\n")
		_, _ = c.Write(oggtest.Page(1, 0, oggtest.BOS, 0, false, []byte("OpusHead\x01\x02\x38\x01\x80\xbb\x00\x00\x00\x00\x00")))
		_, _ = c.Write(oggtest.Page(1, 1, 0, 0, false, []byte("OpusTags\x00\x00\x00\x00\x00\x00\x00\x00")))
		for i := range pages { // 100 ms of audio every 100 ms.
			granule := int64(3*3600*48000 + (i+1)*4800)
			if _, err := c.Write(oggtest.Page(1, uint32(1000+i), 0, granule, false, oggtest.OpusSecond(byte(i))[:5]...)); err != nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		time.Sleep(time.Second)
	})
	h := newHarness(t, "http://"+up.addr+"/live.ogg", "")
	eventually.True(t, 15*time.Second, "all pages of the stream", func() bool {
		return len(ogg.Serials(h.received())) == 2+pages
	})
	if strings.Contains(h.logs.String(), "SW-SOURCE-UNPACED") {
		t.Errorf("the relay took the stream for one sent faster than real time:\n%s", h.logs.String())
	}
}
