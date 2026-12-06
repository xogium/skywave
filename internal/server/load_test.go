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
	"crypto/rand"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/observe"
)

// Budgets from the design: Go heap per progressive listener, excluding
// kernel socket buffers, and allocations per chunk delivered to one
// listener, which must stay near zero because audio is never copied
// per listener.
const (
	heapBudgetPerListener  = 16 << 10
	allocBudgetPerDelivery = 0.05
)

// Environment variables of the client process.
const (
	envClientAddr  = "SKYWAVE_LOADTEST_ADDR"
	envClientCount = "SKYWAVE_LOADTEST_CLIENTS"
	// envClientICY, when set, makes the clients ask for ICY metadata.
	envClientICY = "SKYWAVE_LOADTEST_ICY"
	// envListeners overrides the number of listeners, 1000 by default.
	envListeners = "SKYWAVE_LOADTEST_LISTENERS"
)

// Stream shape: chunks of chunkSize bytes every chunkInterval, about
// 400 kbit/s, the rate of a high-quality MP3 stream.
const (
	chunkSize     = 1024
	chunkInterval = 20 * time.Millisecond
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
	for i := range n {
		var d net.Dialer
		c, err := d.DialContext(context.Background(), "tcp", addr)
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

// loadServer is a server with one mount at /live fed directly, without
// a source connection.
type loadServer struct {
	srv    *Server
	source *mount.Source
	addr   string
	chunks atomic.Int64
	stop   func()
}

func startLoadServer(t *testing.T, listeners int) *loadServer {
	t.Helper()
	hash, err := auth.HashPassword([]byte("secret"), auth.Params{Memory: 64, Time: 1, Threads: 1, SaltLen: 16, KeyLen: 32}, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cfg := testConfig(1)
	cfg.Server.MaxListeners = listeners + 16
	mc := config.Mount{MountSettings: config.DefaultMountSettings()}
	mc.Path, mc.SourcePasswordHash = "/live", hash
	cfg.Mounts = []config.Mount{mc}
	s := mustNew(t, cfg, observe.NewLogger(io.Discard, observe.Options{}))
	ctx, cancel := context.WithCancel(context.Background())
	addrs, done := start(ctx, t, s)
	src, err := s.mounts.Lookup("/live").Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	// Every ICY listener shares this block; changing titles costs one
	// block per change, not one per listener.
	s.mounts.Lookup("/live").Current().SetMetadata(meta.NewBlock("Load Test Artist - Load Test Title"))
	ls := &loadServer{srv: s, source: src, addr: addrs[0].String()}
	// Fill the ring first, so that its memory is part of the baseline.
	for range 2 * mc.BufferSize / chunkSize {
		src.Write(make([]byte, chunkSize))
	}
	feeding := make(chan struct{})
	var fed sync.WaitGroup
	fed.Go(func() {
		tick := time.NewTicker(chunkInterval)
		defer tick.Stop()
		for {
			select {
			case <-tick.C:
				src.Write(make([]byte, chunkSize))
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
func startClients(t *testing.T, ls *loadServer, n int, icy bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestLoadClientProcess$", "-test.timeout=0") //nolint:gosec // Runs this test binary.
	cmd.Env = append(os.Environ(), envClientAddr+"="+ls.addr, envClientCount+"="+strconv.Itoa(n))
	if icy {
		cmd.Env = append(cmd.Env, envClientICY+"=1")
	}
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
		line, err := bufio.NewReader(out).ReadString('\n')
		if err == nil && strings.TrimSpace(line) != "ready" {
			err = fmt.Errorf("the client process printed %q instead of ready", line)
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
func TestListenerMemoryBudget(t *testing.T) { checkMemoryBudget(t, false) }

// TestICYListenerMemoryBudget is TestListenerMemoryBudget with listeners
// that ask for ICY metadata.
func TestICYListenerMemoryBudget(t *testing.T) { checkMemoryBudget(t, true) }

func checkMemoryBudget(t *testing.T, icy bool) {
	n := listenerCount(t)
	ls := startLoadServer(t, n)
	defer ls.stop()
	time.Sleep(200 * time.Millisecond) // Let the server settle.
	before := memStats()
	goroutinesBefore := runtime.NumGoroutine()

	startClients(t, ls, n, icy)
	time.Sleep(time.Second) // Stream for a while, so every listener is in its steady state.
	after := memStats()

	heap := (int64(after.HeapAlloc) - int64(before.HeapAlloc)) / int64(n)    //nolint:gosec // Heap sizes fit in int64.
	stack := (int64(after.StackInuse) - int64(before.StackInuse)) / int64(n) //nolint:gosec // Stack sizes fit in int64.
	t.Logf("%d listeners: %d bytes of Go heap and %d bytes of goroutine stack per listener; %.1f goroutines per listener",
		n, heap, stack, float64(runtime.NumGoroutine()-goroutinesBefore)/float64(n))
	if heap > heapBudgetPerListener {
		t.Errorf("each listener uses %d bytes of Go heap, over the budget of %d bytes", heap, heapBudgetPerListener)
	}
}

// TestListenerAllocations streams to many listeners and checks that
// delivering a chunk to a listener allocates nothing.
func TestListenerAllocations(t *testing.T) { checkAllocations(t, false) }

// TestICYListenerAllocations is TestListenerAllocations with listeners
// that ask for ICY metadata.
func TestICYListenerAllocations(t *testing.T) { checkAllocations(t, true) }

func checkAllocations(t *testing.T, icy bool) {
	n := listenerCount(t)
	ls := startLoadServer(t, n)
	defer ls.stop()
	startClients(t, ls, n, icy)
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
	if perDelivery > allocBudgetPerDelivery {
		t.Errorf("delivering a chunk to a listener costs %.4f allocations, over the budget of %.2f", perDelivery, allocBudgetPerDelivery)
	}
}
