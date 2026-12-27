// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build loadtest

// The load and memory tests stream to many listeners and measure the
// server's Go heap and allocations. They run only with -tags loadtest
// and without -race, which would distort the numbers; scripts/load.sh
// runs them.

package server

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/auth/authtest"
	"github.com/xogium/skywave/internal/codec/mp3/mp3test"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/h3/h3test"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/netx/netxtest"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/stream"
)

// Budgets from the design: Go heap per progressive listener, excluding
// kernel socket buffers, and allocations per chunk delivered to one
// listener, which must stay near zero because audio is never copied
// per listener.
const (
	heapBudgetPerListener  = 16 << 10
	allocBudgetPerDelivery = 0.05
)

// heapBudgetPerSmallListener is the budget of a listener on a mount
// whose chunks are one small page each. Measured at about 3 KiB, it
// catches a connection that keeps room for the hundreds of chunks it was
// sent on connecting.
const heapBudgetPerSmallListener = 6 << 10

// Budgets of a listener on an HTTP/2 connection, which a TLS listener
// offers only with http2 set. net/http keeps per-connection HTTP/2
// state that cannot be tuned: frame and response buffers, a write
// scheduler and two more goroutines, and it allocates each DATA frame.
// These bounds catch a regression in Skywave's part of the path.
const (
	heapBudgetPerHTTP2Listener  = 40 << 10
	allocBudgetPerHTTP2Delivery = 3
)

// Budgets of a listener on an HTTP/3 connection, which a TLS listener
// offers only with http3 set. Each QUIC connection keeps its own
// state in the QUIC implementation: packet and stream buffers, loss
// recovery and congestion control, and goroutines for its streams;
// each packet is encrypted on its own. Measured at 45 to 50 KiB of
// heap once the packets queued for the socket have left, about 30 KiB
// of goroutine stack, six goroutines and 8.4 allocations per chunk per
// listener on the test's 400 kbit/s stream, these bounds catch a
// regression in Skywave's part of the path.
const (
	heapBudgetPerHTTP3Listener  = 72 << 10
	allocBudgetPerHTTP3Delivery = 11
)

// Environment variables of the client process.
const (
	envClientAddr  = "SKYWAVE_LOADTEST_ADDR"
	envClientCount = "SKYWAVE_LOADTEST_CLIENTS"
	// envClientICY, when set, makes the clients ask for ICY metadata.
	envClientICY = "SKYWAVE_LOADTEST_ICY"
	// envClientWire says how the clients connect: "tls" with TLS and
	// HTTP/1.1, "h2" with TLS and HTTP/2, "h3" with HTTP/3, plain TCP
	// otherwise.
	envClientWire = "SKYWAVE_LOADTEST_WIRE"
	// envListeners overrides the number of listeners, 1000 by default.
	envListeners = "SKYWAVE_LOADTEST_LISTENERS"
)

// How the clients connect to the server.
const (
	wirePlain = ""
	wireTLS   = "tls"
	wireH2    = "h2"
	wireH3    = "h3"
)

// Stream shape: chunks of chunkSize bytes every chunkInterval, about
// 400 kbit/s, the rate of a high-quality MP3 stream. smallChunkSize is
// the size of a chunk on a mount whose chunks are one frame or page
// each, such as an Opus page of 20 ms at 60 kbit/s.
const (
	chunkSize      = 1024
	smallChunkSize = 150
	chunkInterval  = 20 * time.Millisecond
)

// TestLoadClientProcess is not a test: it is the listener side of the
// load tests, run in its own process so that its connections do not
// count against the server's heap. It connects the requested number of
// listeners, prints "ready" once every response head has arrived, and
// reads until it is killed or the server has closed every connection.
func TestLoadClientProcess(t *testing.T) {
	addr := os.Getenv(envClientAddr)
	if addr == "" {
		t.Skip("runs only as the client process of the load tests")
	}
	n, err := strconv.Atoi(os.Getenv(envClientCount))
	if err != nil {
		t.Fatalf("%s is not a number: %v", envClientCount, err)
	}
	request := "GET /live HTTP/1.1\r\nHost: example.com\r\n\r\n"
	if os.Getenv(envClientICY) != "" {
		request = "GET /live HTTP/1.1\r\nHost: example.com\r\nIcy-MetaData: 1\r\n\r\n"
	}
	var heads, streams sync.WaitGroup
	if wire := os.Getenv(envClientWire); wire == wireH2 || wire == wireH3 {
		connectMultiplexed(t, addr, n, os.Getenv(envClientICY) != "", wire, &streams)
		fmt.Println("ready")
		streams.Wait()
		return
	}
	for i := range n {
		var d net.Dialer
		var c net.Conn
		var err error
		if os.Getenv(envClientWire) == wireTLS {
			td := tls.Dialer{NetDialer: &d, Config: &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}} //nolint:gosec // The server's certificate is generated by the test.
			c, err = td.DialContext(context.Background(), "tcp", addr)
		} else {
			c, err = d.DialContext(context.Background(), "tcp", addr)
		}
		if err != nil {
			t.Fatalf("listener %d could not connect: %v", i, err)
		}
		if _, err := io.WriteString(c, request); err != nil {
			t.Fatalf("listener %d could not send its request: %v", i, err)
		}
		heads.Add(1)
		streams.Go(func() {
			br := bufio.NewReaderSize(c, 4096)
			for {
				line, err := br.ReadString('\n')
				if err != nil {
					fmt.Fprintf(os.Stderr, "a listener could not read its response head: %v\n", err)
					os.Exit(1)
				}
				if line == "\r\n" {
					break
				}
			}
			heads.Done()
			// Runs until the server closes the connection or the
			// process is killed; either way the stream is over.
			_, _ = io.Copy(io.Discard, br)
			_ = c.Close() // The server already closed its side.
		})
	}
	heads.Wait()
	fmt.Println("ready")
	// Waiting on the streams, rather than blocking forever, lets the
	// process end normally once the server has shut down.
	streams.Wait()
}

// connectMultiplexed connects n listeners over HTTP/2, or HTTP/3 when
// wire is wireH3, each on a connection of its own as separate players
// would be, and returns once every response head has arrived; streams
// tracks their reading.
func connectMultiplexed(t *testing.T, addr string, n int, icy bool, wire string, streams *sync.WaitGroup) {
	t.Helper()
	major := 2
	if wire == wireH3 {
		major = 3
	}
	for i := range n {
		client := multiplexedClient(t, wire)
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://"+addr+"/live", nil) //nolint:gosec // The test's own server, named by the parent process.
		if err != nil {
			t.Fatal(err)
		}
		if icy {
			req.Header.Set("Icy-MetaData", "1")
		}
		resp, err := client.Do(req) //nolint:gosec // The test's own server, named by the parent process.
		if wire == wireH3 && isTimeout(err) {
			// macOS can give the client's UDP socket, which is bound for
			// IPv4 and IPv6, a port that an IPv4 socket already has: the
			// server's, or one of another program. The answers then go to
			// that socket. A new client gets another port.
			fmt.Fprintf(os.Stderr, "listener %d connects again from another port: %v\n", i, err)
			resp, err = multiplexedClient(t, wire).Do(req) //nolint:gosec // As above.
		}
		if err != nil {
			t.Fatalf("listener %d could not connect: %v", i, err)
		}
		if resp.ProtoMajor != major || resp.StatusCode != http.StatusOK {
			t.Fatalf("listener %d got %s %s, want HTTP/%d 200", i, resp.Proto, resp.Status, major)
		}
		streams.Go(func() {
			// Runs until the server ends the stream or the process
			// is killed; either way the stream is over.
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close() // The server already ended the stream.
		})
	}
}

// multiplexedClient returns an HTTP/2 client, or an HTTP/3 one when wire
// is wireH3, with no connection yet.
func multiplexedClient(t *testing.T, wire string) *http.Client {
	t.Helper()
	if wire == wireH3 {
		return h3test.ClientTLS(t, &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13}) //nolint:gosec // The server's certificate is generated by the test.
	}
	return &http.Client{Transport: &http.Transport{
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}, //nolint:gosec // The server's certificate is generated by the test.
		ForceAttemptHTTP2: true,
	}}
}

// loadServer is a server with one mount at /live fed directly, without
// a source connection.
type loadServer struct {
	srv    *Server
	source *mount.Source
	addr   string
	chunks atomic.Int64
	// paused makes the feeder skip its chunks while it is set.
	paused atomic.Bool
	stop   func()
}

func startLoadServer(t *testing.T, listeners int, wire string, chunk int) *loadServer {
	t.Helper()
	hash := authtest.Hash(t, "secret")
	cfg := testConfig(1)
	cfg.Server.MaxListeners = listeners + 16
	// Every listener connects from the loopback address.
	cfg.Server.MaxListenersPerAddress = 0
	cfg.Server.MaxConnectionsPerAddress = 0
	mc := config.Mount{MountSettings: config.DefaultMountSettings()}
	mc.Path, mc.SourcePasswordHash = "/live", hash
	cfg.Mounts = []config.Mount{mc}
	if wire != wirePlain {
		certFile, keyFile := netxtest.WriteCert(t, t.TempDir(), "load", "stream.example.com")
		cfg.Server.Listen = nil
		cfg.Server.Listeners = []config.Listener{{Address: "127.0.0.1:0", TLS: true, HTTP2: wire == wireH2, HTTP3: wire == wireH3}}
		cfg.TLS.Certificates = []config.Certificate{{CertificateFile: certFile, KeyFile: keyFile}}
	}
	s := mustNew(t, cfg, observe.NewLogger(io.Discard, observe.Options{}))
	ctx, cancel := context.WithCancel(context.Background())
	addrs, done := start(ctx, t, s)
	src, err := s.mounts.Lookup("/live").Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	// Every ICY listener shares this block; changing titles costs one
	// block per change, not one per listener.
	s.mounts.Lookup("/live").Feed().SetMetadata(meta.NewBlock("Load Test Artist - Load Test Title"))
	ls := &loadServer{srv: s, source: src, addr: addrs[0].String()}
	if wire == wireH3 {
		// The UDP socket, listed after the TCP one; with port 0 each
		// gets a port of its own.
		ls.addr = addrs[1].String()
	}
	// Fill the ring first, so that its memory is part of the baseline.
	for range 2 * mc.BufferSize / chunk {
		src.Write(make([]byte, chunk))
	}
	feeding := make(chan struct{})
	var fed sync.WaitGroup
	fed.Go(func() {
		tick := time.NewTicker(chunkInterval)
		defer tick.Stop()
		for {
			select {
			case <-tick.C:
				if ls.paused.Load() {
					continue
				}
				src.Write(make([]byte, chunk))
				ls.chunks.Add(1)
			case <-feeding:
				return
			}
		}
	})
	ls.stop = func() {
		close(feeding)
		fed.Wait()
		src.Close()
		cancel()
		if err := wait(t, done); err != nil {
			t.Errorf("Run returned %v", err)
		}
	}
	return ls
}

// chunksFed returns how many chunks the feeder has written.
func (ls *loadServer) chunksFed() int64 { return ls.chunks.Load() }

// startClients runs the client process with n listeners and waits until
// every listener has its response head and is counted by the server.
func startClients(t *testing.T, ls *loadServer, n int, icy bool, wire string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestLoadClientProcess$", "-test.timeout=0") //nolint:gosec // Runs this test binary.
	cmd.Env = append(os.Environ(), envClientAddr+"="+ls.addr, envClientCount+"="+strconv.Itoa(n))
	if icy {
		cmd.Env = append(cmd.Env, envClientICY+"=1")
	}
	cmd.Env = append(cmd.Env, envClientWire+"="+wire)
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("could not start the client process: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait() // Killed on purpose; its exit status says nothing.
	})
	ready := make(chan error, 1)
	go func() {
		br := bufio.NewReader(out)
		line, err := br.ReadString('\n')
		if err == nil && strings.TrimSpace(line) != "ready" {
			// The reason follows the line that says the test failed.
			rest, _ := io.ReadAll(br) // What was read before an error is still worth showing.
			err = fmt.Errorf("the client process printed %q instead of ready", line+string(rest))
		}
		ready <- err
	}()
	select {
	case err := <-ready:
		if err != nil {
			t.Fatalf("the client process failed: %v", err)
		}
	case <-time.After(60 * time.Second):
		t.Fatal("the listeners did not all connect within 60 seconds")
	}
	deadline := time.Now().Add(10 * time.Second)
	for ls.srv.stream.Listeners() != int64(n) {
		if time.Now().After(deadline) {
			t.Fatalf("the server counts %d listeners, want %d", ls.srv.stream.Listeners(), n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func listenerCount(t *testing.T) int {
	t.Helper()
	if v := os.Getenv(envListeners); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			t.Fatalf("%s must be a positive number, but it is %q", envListeners, v)
		}
		return n
	}
	return 1000
}

// memStats returns the memory statistics after a full collection.
func memStats() runtime.MemStats {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m
}

// TestListenerMemoryBudget connects many listeners to a streaming mount
// and checks the server's Go heap per listener against the budget.
func TestListenerMemoryBudget(t *testing.T) { checkMemoryBudget(t, false, wirePlain, chunkSize) }

// TestICYListenerMemoryBudget is TestListenerMemoryBudget with listeners
// that ask for ICY metadata.
func TestICYListenerMemoryBudget(t *testing.T) { checkMemoryBudget(t, true, wirePlain, chunkSize) }

// TestSmallListenerMemoryBudget is TestListenerMemoryBudget on a mount
// whose chunks are one small page each, so that the burst a listener
// gets on connecting holds hundreds of them.
func TestSmallListenerMemoryBudget(t *testing.T) {
	checkMemoryBudget(t, false, wirePlain, smallChunkSize)
}

// TestSmallICYListenerMemoryBudget is TestSmallListenerMemoryBudget
// with listeners that ask for ICY metadata.
func TestSmallICYListenerMemoryBudget(t *testing.T) {
	checkMemoryBudget(t, true, wirePlain, smallChunkSize)
}

// TestTLSListenerMemoryBudget is TestListenerMemoryBudget with listeners
// that connect with TLS.
func TestTLSListenerMemoryBudget(t *testing.T) { checkMemoryBudget(t, false, wireTLS, chunkSize) }

// TestHTTP2ListenerMemoryBudget is TestListenerMemoryBudget with
// listeners that connect with TLS and HTTP/2, each on its own
// connection.
func TestHTTP2ListenerMemoryBudget(t *testing.T) { checkMemoryBudget(t, false, wireH2, chunkSize) }

// drainTimeout bounds the wait for the packets queued to HTTP/3 listeners
// to leave once the stream pauses. Memory that is still there after it is
// held by the listeners.
const drainTimeout = 15 * time.Second

func checkMemoryBudget(t *testing.T, icy bool, wire string, chunk int) {
	n := listenerCount(t)
	ls := startLoadServer(t, n, wire, chunk)
	defer ls.stop()
	time.Sleep(200 * time.Millisecond) // Let the server settle.
	before := memStats()
	goroutinesBefore := runtime.NumGoroutine()

	startClients(t, ls, n, icy, wire)
	time.Sleep(time.Second) // Stream for a while, so every listener is in its steady state.
	budget := heapBudgetPerListener
	if wire == wirePlain && chunk == smallChunkSize {
		budget = heapBudgetPerSmallListener
	}
	switch wire {
	case wireH2:
		budget = heapBudgetPerHTTP2Listener
	case wireH3:
		budget = heapBudgetPerHTTP3Listener
		// The QUIC implementation queues up to eight packet buffers per
		// connection for the socket, of 20 KiB each where the system can
		// segment packets itself, as Linux does. How full the queues are
		// says how busy the machine is, not what a listener costs, so
		// the stream pauses for them to empty.
		ls.paused.Store(true)
	}
	after := memStats()
	perListener := func() int64 {
		return (int64(after.HeapAlloc) - int64(before.HeapAlloc)) / int64(n) //nolint:gosec // Heap sizes fit in int64.
	}
	for deadline := time.Now().Add(drainTimeout); wire == wireH3 && perListener() > int64(budget) && time.Now().Before(deadline); {
		time.Sleep(100 * time.Millisecond)
		after = memStats()
	}

	heap := perListener()
	stack := (int64(after.StackInuse) - int64(before.StackInuse)) / int64(n) //nolint:gosec // Stack sizes fit in int64.
	t.Logf("%d listeners: %d bytes of Go heap and %d bytes of goroutine stack per listener; %.1f goroutines per listener",
		n, heap, stack, float64(runtime.NumGoroutine()-goroutinesBefore)/float64(n))
	if heap > int64(budget) {
		t.Errorf("each listener uses %d bytes of Go heap, over the budget of %d bytes", heap, budget)
	}
}

// TestHTTP3ListenerMemoryBudget is TestListenerMemoryBudget with
// listeners that connect with HTTP/3, each on its own connection.
func TestHTTP3ListenerMemoryBudget(t *testing.T) { checkMemoryBudget(t, false, wireH3, chunkSize) }

// TestListenerAllocations streams to many listeners and checks that
// delivering a chunk to a listener allocates nothing.
func TestListenerAllocations(t *testing.T) { checkAllocations(t, false, wirePlain) }

// TestICYListenerAllocations is TestListenerAllocations with listeners
// that ask for ICY metadata.
func TestICYListenerAllocations(t *testing.T) { checkAllocations(t, true, wirePlain) }

// TestTLSListenerAllocations is TestListenerAllocations with listeners
// that connect with TLS.
func TestTLSListenerAllocations(t *testing.T) { checkAllocations(t, false, wireTLS) }

// TestHTTP2ListenerAllocations is TestListenerAllocations with listeners
// that connect with TLS and HTTP/2.
func TestHTTP2ListenerAllocations(t *testing.T) { checkAllocations(t, false, wireH2) }

// TestHTTP3ListenerAllocations is TestListenerAllocations with listeners
// that connect with HTTP/3.
func TestHTTP3ListenerAllocations(t *testing.T) { checkAllocations(t, false, wireH3) }

func checkAllocations(t *testing.T, icy bool, wire string) {
	n := listenerCount(t)
	ls := startLoadServer(t, n, wire, chunkSize)
	defer ls.stop()
	startClients(t, ls, n, icy, wire)
	time.Sleep(500 * time.Millisecond) // Past the burst, into the live stream.

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	chunksBefore := ls.chunksFed()
	time.Sleep(2 * time.Second)
	runtime.ReadMemStats(&after)
	chunks := ls.chunksFed() - chunksBefore

	deliveries := float64(chunks) * float64(n)
	perDelivery := float64(after.Mallocs-before.Mallocs) / deliveries
	t.Logf("%d listeners, %d chunks: %d allocations, %.4f per chunk per listener",
		n, chunks, after.Mallocs-before.Mallocs, perDelivery)
	if chunks == 0 {
		t.Fatal("no chunks were fed during the measurement")
	}
	budget := allocBudgetPerDelivery
	switch wire {
	case wireH2:
		budget = allocBudgetPerHTTP2Delivery
	case wireH3:
		budget = allocBudgetPerHTTP3Delivery
	}
	if perDelivery > budget {
		t.Errorf("delivering a chunk to a listener costs %.4f allocations, over the budget of %.2f", perDelivery, budget)
	}
}

// TestHLSSessionMemoryBudget starts many HLS sessions on a mount and
// checks the server's Go heap per session against the listener budget.
// A session holds no connection or goroutine between requests, so one
// client connection makes them all, one after the other.
func TestHLSSessionMemoryBudget(t *testing.T) {
	n := listenerCount(t)
	hash := authtest.Hash(t, "secret")
	cfg := testConfig(1)
	cfg.Server.MaxListeners = n + 16
	// Every listener connects from the loopback address.
	cfg.Server.MaxListenersPerAddress = 0
	cfg.Server.MaxConnectionsPerAddress = 0
	mc := config.Mount{MountSettings: config.DefaultMountSettings()}
	mc.Path, mc.SourcePasswordHash = "/live", hash
	cfg.Mounts = []config.Mount{mc}
	s := mustNew(t, cfg, observe.NewLogger(io.Discard, observe.Options{}))
	ctx, cancel := context.WithCancel(context.Background())
	addrs, done := start(ctx, t, s)
	defer func() {
		cancel()
		if err := wait(t, done); err != nil {
			t.Errorf("Run returned %v", err)
		}
	}()
	src, err := s.mounts.Lookup("/live").Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	// MPEG-1 Layer III frames at 128 kbit/s and 44.1 kHz: a full window
	// of segments and the ones kept after it, so the segments are part
	// of the baseline.
	frame := mp3test.Frame(0)
	for range 40 * 31 * 4 {
		src.WriteMedia(append([]byte(nil), frame...), true, stream.Media{Samples: 1152, Rate: 44100})
	}
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 1}}
	defer client.CloseIdleConnections()
	get := func() {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addrs[0].String()+"/live/hls.m3u8", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, err = io.Copy(io.Discard, resp.Body)
		if cerr := resp.Body.Close(); err == nil {
			err = cerr
		}
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("the playlist answered %d, %v", resp.StatusCode, err)
		}
	}
	get() // The client's connection and the sweep goroutine are part of the baseline.
	before := memStats()
	for range n {
		get()
	}
	after := memStats()
	if got := s.stream.Sessions(); got != n+1 {
		t.Fatalf("%d HLS sessions, want %d", got, n+1)
	}
	heap := (int64(after.HeapAlloc) - int64(before.HeapAlloc)) / int64(n) //nolint:gosec // Heap sizes fit in int64.
	t.Logf("%d HLS sessions: %d bytes of Go heap per session", n, heap)
	if heap > heapBudgetPerListener {
		t.Errorf("each HLS session uses %d bytes of Go heap, over the budget of %d bytes", heap, heapBudgetPerListener)
	}
}

// isTimeout reports whether err is a deadline that passed.
func isTimeout(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}
