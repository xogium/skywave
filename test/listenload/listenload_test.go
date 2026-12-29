// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

// The stream of the tests: 16000 bytes per second, as 128 kbit/s are, in
// ten pieces.
const (
	testRate  = 16000
	testPiece = testRate / 10
	testTick  = 100 * time.Millisecond
)

// pipeTarget returns a target whose connections stay in memory, so that
// the tests run on synctest's clock. serve answers each one, once its
// request has been read, and the connection is closed when it returns.
func pipeTarget(serve func(conn net.Conn, req *http.Request)) target {
	return target{
		dial: func(context.Context) (net.Conn, error) {
			client, server := net.Pipe()
			go func() {
				defer func() { _ = server.Close() }()
				req, err := http.ReadRequest(bufio.NewReader(server))
				if err != nil {
					return
				}
				serve(server, req)
			}()
			return client, nil
		},
		host:      "stream.example.com",
		path:      "/live",
		byteRate:  testRate,
		stall:     2 * time.Second,
		streaming: func(int64) {},
		received:  func(int64) {},
		meter:     &meter{},
	}
}

const okHead = "HTTP/1.0 200 OK\r\nContent-Type: audio/mpeg\r\n\r\n"

// stream sends pieces of audio for d, or until the listener leaves.
func stream(conn net.Conn, d time.Duration, piece int) bool {
	for begin := time.Now(); time.Since(begin) < d; time.Sleep(testTick) {
		if _, err := conn.Write(make([]byte, piece)); err != nil {
			return false
		}
	}
	return true
}

func TestPlay(t *testing.T) {
	tests := []struct {
		name  string
		serve func(conn net.Conn, req *http.Request)
		// leave is when the listener leaves.
		leave   time.Duration
		outcome outcome
		detail  string
		check   func(t *testing.T, r result)
	}{
		{
			name: "a whole stream after a burst",
			serve: func(conn net.Conn, _ *http.Request) {
				time.Sleep(300 * time.Millisecond)
				_, _ = io.WriteString(conn, okHead)
				_, _ = conn.Write(make([]byte, 65536))
				stream(conn, time.Hour, testPiece)
			},
			leave: 5 * time.Minute, outcome: finished,
			check: func(t *testing.T, r result) {
				if r.firstByte != 300*time.Millisecond {
					t.Errorf("the first byte came after %s, want 300ms", r.firstByte)
				}
				if math.Abs(r.rate-1) > 0.001 || r.stalls != 0 {
					t.Errorf("rate %f with %d stalls, want 1 with none", r.rate, r.stalls)
				}
			},
		},
		{
			name: "a stream that lacks a tenth of its audio, hidden by the burst",
			serve: func(conn net.Conn, _ *http.Request) {
				_, _ = io.WriteString(conn, okHead)
				_, _ = conn.Write(make([]byte, 1<<20))
				stream(conn, time.Hour, testPiece*9/10)
			},
			leave: 5 * time.Minute, outcome: finished,
			check: func(t *testing.T, r result) {
				if math.Abs(r.rate-0.9) > 0.001 {
					t.Errorf("rate %f, want 0.9", r.rate)
				}
			},
		},
		{
			name: "a stall",
			serve: func(conn net.Conn, _ *http.Request) {
				_, _ = io.WriteString(conn, okHead)
				if stream(conn, 20*time.Second, testPiece) {
					time.Sleep(3 * time.Second)
					stream(conn, time.Hour, testPiece)
				}
			},
			leave: 40 * time.Second, outcome: finished,
			check: func(t *testing.T, r result) {
				if r.stalls != 1 || r.longestGap < 3*time.Second || r.longestGap > 3200*time.Millisecond {
					t.Errorf("%d stalls, the longest %s, want one of about 3s", r.stalls, r.longestGap)
				}
				if r.rate != 0 {
					t.Errorf("a session of 40s has the rate %f, want none", r.rate)
				}
			},
		},
		{
			name: "a listener that leaves during a stall",
			serve: func(conn net.Conn, _ *http.Request) {
				_, _ = io.WriteString(conn, okHead)
				stream(conn, time.Second, testPiece)
				time.Sleep(time.Hour)
			},
			leave: 10 * time.Second, outcome: finished,
			check: func(t *testing.T, r result) {
				if r.stalls != 1 {
					t.Errorf("%d stalls, want 1", r.stalls)
				}
			},
		},
		{
			name: "a server that goes silent",
			serve: func(conn net.Conn, _ *http.Request) {
				_, _ = io.WriteString(conn, okHead)
				stream(conn, time.Second, testPiece)
				time.Sleep(time.Hour)
			},
			leave: 30 * time.Minute, outcome: silent, detail: "nothing arrived for 30s",
		},
		{
			name: "a stream that ends early",
			serve: func(conn net.Conn, _ *http.Request) {
				_, _ = io.WriteString(conn, okHead)
				stream(conn, time.Minute, testPiece)
			},
			leave: 5 * time.Minute, outcome: closedEarly, detail: "the server ended the stream",
		},
		{
			name: "a refusal",
			serve: func(conn net.Conn, _ *http.Request) {
				_, _ = io.WriteString(conn, "HTTP/1.1 503 Service Unavailable\r\nContent-Length: 0\r\n\r\n")
			},
			leave: time.Minute, outcome: badAnswer, detail: "status 503",
		},
		{
			name:  "no answer",
			serve: func(net.Conn, *http.Request) { time.Sleep(time.Hour) },
			leave: time.Minute, outcome: badAnswer, detail: "the response head could not be read",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeoutCause(t.Context(), tt.leave, errLeft)
				defer cancel()
				tg := pipeTarget(tt.serve)
				r := tg.play(ctx, false)
				if r.outcome != tt.outcome || !strings.Contains(r.detail, tt.detail) || (tt.detail == "" && r.detail != "") {
					t.Fatalf("the session ended as %s (%s), want %s (%s)", r.outcome, r.detail, tt.outcome, tt.detail)
				}
				if tt.check != nil {
					tt.check(t, r)
				}
				// The servers that sleep must end before the test does.
				cancel()
				time.Sleep(2 * time.Hour)
			})
		})
	}
}

// TestPlayICY checks that metadata is asked for and does not count as
// audio.
func TestPlayICY(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tg := pipeTarget(func(conn net.Conn, req *http.Request) {
			if req.Header.Get("Icy-MetaData") != "1" {
				return
			}
			_, _ = io.WriteString(conn, "HTTP/1.0 200 OK\r\nicy-metaint: 1600\r\n\r\n")
			// Each piece of audio is followed by a block of 160 bytes.
			piece := append(make([]byte, 1600), 10)
			piece = append(piece, bytes.Repeat([]byte{0xff}, 160)...)
			for {
				if _, err := conn.Write(piece); err != nil {
					return
				}
				time.Sleep(testTick)
			}
		})
		ctx, cancel := context.WithTimeoutCause(t.Context(), 2*time.Minute, errLeft)
		defer cancel()
		if r := tg.play(ctx, true); r.outcome != finished || math.Abs(r.rate-1) > 0.001 {
			t.Errorf("the session ended as %s (%s) with the rate %f, want finished with 1", r.outcome, r.detail, r.rate)
		}
		time.Sleep(time.Second) // The server notices that the listener left.
	})
}

func TestPlayDialErrors(t *testing.T) {
	for _, tt := range []struct {
		err  error
		want outcome
	}{
		{syscall.ECONNREFUSED, connectFailed},
		{&net.OpError{Op: "dial", Err: os.NewSyscallError("socket", syscall.EMFILE)}, generatorError},
		{&net.OpError{Op: "dial", Err: os.NewSyscallError("connect", syscall.EADDRNOTAVAIL)}, generatorError},
	} {
		tg := pipeTarget(nil)
		tg.dial = func(context.Context) (net.Conn, error) { return nil, tt.err }
		if r := tg.play(t.Context(), false); r.outcome != tt.want {
			t.Errorf("%v ended the session as %s, want %s", tt.err, r.outcome, tt.want)
		}
	}
}

func TestWanted(t *testing.T) {
	p := plan{listeners: 6000, least: 5000, wave: 6 * time.Hour}
	for at, want := range map[time.Duration]int{0: 6000, 90 * time.Minute: 5500, 3 * time.Hour: 5000, 6 * time.Hour: 6000} {
		if got := p.wanted(at); got != want {
			t.Errorf("%d listeners after %s, want %d", got, at, want)
		}
	}
	p.wave = 0
	if got := p.wanted(3 * time.Hour); got != 6000 {
		t.Errorf("%d listeners without a wave, want 6000", got)
	}
}

// runLoad runs a plan against a server that always streams, and returns
// its results.
func runLoad(t *testing.T, p plan, watch func(connected int64)) []result {
	t.Helper()
	tg := pipeTarget(func(conn net.Conn, _ *http.Request) {
		_, _ = io.WriteString(conn, okHead)
		stream(conn, 24*time.Hour, testPiece)
	})
	var connected atomic.Int64
	tg.streaming = func(d int64) { connected.Add(d) }
	results := make(chan result, 16)
	l := load{plan: p, target: tg, results: results}
	var all []result
	var collecting sync.WaitGroup
	collecting.Go(func() {
		for r := range results {
			all = append(all, r)
		}
	})
	ctx, stopWatching := context.WithCancel(t.Context())
	defer stopWatching()
	var watching sync.WaitGroup
	if watch != nil {
		watching.Go(func() {
			for sleep(ctx, time.Second) {
				watch(connected.Load())
			}
		})
	}
	l.run(t.Context())
	stopWatching()
	watching.Wait()
	if n := connected.Load(); n != 0 {
		t.Errorf("%d listeners are still connected after the run", n)
	}
	close(results)
	collecting.Wait()
	time.Sleep(time.Second) // The server notices that the listeners left.
	return all
}

func TestLoadMassDisconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		all := runLoad(t, plan{
			listeners: 50, duration: 10 * time.Minute, ramp: 10 * time.Second,
			median: 24 * time.Hour, pauseMin: time.Second, pauseMax: time.Second,
			drops: []time.Duration{4 * time.Minute, 5 * time.Minute}, seed: 1,
		}, nil)
		counts := map[outcome]int{}
		for _, r := range all {
			counts[r.outcome]++
			if rush := r.start >= 4*time.Minute; r.rush != rush {
				t.Errorf("a session begun after %s has rush set to %t", r.start, r.rush)
			}
			if r.rush && r.start != 4*time.Minute && r.start != 5*time.Minute {
				t.Errorf("a listener came back after %s, not at once", r.start)
			}
		}
		if counts[dropped] != 100 || counts[cut] != 50 || len(all) != 150 {
			t.Errorf("the sessions ended as %v, want 100 dropped and 50 cut", counts)
		}
	})
}

func TestLoadFollowsTheWave(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var counts []int64
		runLoad(t, plan{
			listeners: 40, least: 10, wave: 20 * time.Minute, duration: 20 * time.Minute,
			median: 20 * time.Second, pauseMin: time.Second, pauseMax: time.Second, seed: 1,
		}, func(n int64) { counts = append(counts, n) })
		if n := slices.Max(counts); n < 36 || n > 40 {
			t.Errorf("at most %d listeners were connected, want 36 to 40", n)
		}
		if n := counts[len(counts)/2]; n < 5 || n > 13 {
			t.Errorf("%d listeners were connected half way, want about 10", n)
		}
	})
}

// TestLoadRepeats checks that the same seed gives the same listeners.
func TestLoadRepeats(t *testing.T) {
	sessions := func(seed uint64) []string {
		var out []string
		synctest.Test(t, func(t *testing.T) {
			for _, r := range runLoad(t, plan{
				listeners: 10, duration: 10 * time.Minute, median: time.Minute, spread: 1,
				pauseMin: time.Second, pauseMax: 30 * time.Second, icyShare: 0.5, seed: seed,
			}, nil) {
				out = append(out, fmt.Sprint(r.slot, r.start, r.icy, r.listened))
			}
		})
		slices.Sort(out)
		return out
	}
	first := sessions(1)
	if again := sessions(1); !slices.Equal(first, again) {
		t.Errorf("two runs with one seed differ:\n%v\n%v", first, again)
	}
	if slices.Equal(first, sessions(2)) {
		t.Error("two runs with different seeds have the same sessions")
	}
}

func TestSpreadOf(t *testing.T) {
	var values []float64
	for i := range 200 {
		values = append(values, float64(200-i))
	}
	if got, want := spreadOf(values), (spread{Count: 200, P50: 100, P95: 190, P99: 198, Max: 200}); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if got, want := spreadOf([]float64{7}), (spread{Count: 1, P50: 7, P95: 7, P99: 7, Max: 7}); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if got := spreadOf(nil); got != (spread{}) {
		t.Errorf("no values give %+v", got)
	}
}

func TestParseStat(t *testing.T) {
	// A program name may hold spaces and parentheses.
	stat := "42 (a (b) c) S 1 42 42 0 -1 4194560 100 0 0 0 250 150 0 0 20 0 9 0 1000 200000000 3000 18446744073709551615 1 1\n"
	got, err := parseStat(stat, 4096)
	if want := (usage{cpu: 4 * time.Second, memory: 3000 * 4096, threads: 9, files: -1}); err != nil || got != want {
		t.Errorf("got %+v and the error %v, want %+v", got, err, want)
	}
	for _, bad := range []string{"", "42 (a", "42 (a) S 1 2", strings.Replace(stat, " 250 ", " x ", 1)} {
		if _, err := parseStat(bad, 4096); err == nil {
			t.Errorf("%q was read without an error", bad)
		}
	}
}

func TestParsePS(t *testing.T) {
	for out, want := range map[string]time.Duration{
		"  2048   0:01.50\n":  1500 * time.Millisecond,
		"2048 61:02.25\n":     61*time.Minute + 2250*time.Millisecond,
		"2048 01:02:03\n":     time.Hour + 2*time.Minute + 3*time.Second,
		"2048 2-00:00:04\n":   48*time.Hour + 4*time.Second,
		"2048 1-03:00:00.5\n": 27*time.Hour + 500*time.Millisecond,
	} {
		got, err := parsePS(out)
		if err != nil || got.cpu != want || got.memory != 2<<20 {
			t.Errorf("%q gives %+v and the error %v, want %s of CPU time and 2 MiB", out, got, err, want)
		}
	}
	for _, bad := range []string{"", "2048", "x 0:01", "2048 x:01", "2048 x-00:01"} {
		if _, err := parsePS(bad); err == nil {
			t.Errorf("%q was read without an error", bad)
		}
	}
}

func TestParseFootprint(t *testing.T) {
	out := "=====\nserver [42]: 64-bit    Footprint: 1737064 B (16384 bytes per page)\n=====\n"
	if n, ok := parseFootprint(out); !ok || n != 1737064 {
		t.Errorf("got %d and %t, want 1737064", n, ok)
	}
	for _, bad := range []string{"", "no such process", "Footprint: 14 MB"} {
		if n, ok := parseFootprint(bad); ok {
			t.Errorf("%q gives %d", bad, n)
		}
	}
}

func TestParseOptionsProblems(t *testing.T) {
	good := []string{"-url", "http://stream.example.com:8000/live", "-out", "results"}
	if _, err := parseOptions(good, io.Discard); err != nil {
		t.Fatalf("a valid command line is refused: %v", err)
	}
	for _, args := range [][]string{
		{"-url", "https://stream.example.com/live"},
		{"-url", "http://user:secret@stream.example.com/live"},
		{"-out", ""},
		{"-listeners", "0"},
		{"-least", "10"},
		{"-wave", "1h", "-least", "501"},
		{"-ramp", "10m"},
		{"-pause-min", "1m"},
		{"-icy", "NaN"},
		{"-bitrate", "0"},
		{"-drops", "5m,4m"},
		{"-drops", "10m"},
		{"-drops", "soon"},
		{"left over"},
	} {
		if _, err := parseOptions(append(slices.Clone(good), args...), io.Discard); err == nil {
			t.Errorf("%q is accepted", args)
		}
	}
}

// TestRun runs the whole tool for a moment against a server on the
// loopback interface.
func TestRun(t *testing.T) {
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/live" {
			http.NotFound(w, r)
			return
		}
		for {
			if _, err := w.Write(make([]byte, testPiece)); err != nil {
				return
			}
			if err := http.NewResponseController(w).Flush(); err != nil {
				return
			}
			time.Sleep(testTick)
		}
	})}
	var serving sync.WaitGroup
	serving.Go(func() {
		if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("the test's server failed: %v", err)
		}
	})
	defer serving.Wait()
	defer func() { _ = srv.Close() }() // Its listeners have left.

	dir := filepath.Join(t.TempDir(), "results")
	args := []string{
		"-url", "http://" + ln.Addr().String() + "/live", "-out", dir, "-listeners", "20", "-duration", "2s", "-ramp", "200ms",
		"-sample", "250ms", "-after", "500ms", "-drops", "1s",
	}
	watched := runtime.GOOS != "windows" // There no usage can be read.
	if watched {
		args = append(args, "-pid", fmt.Sprint(os.Getpid()))
	}
	o, err := parseOptions(args, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := run(t.Context(), o, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	var sum summary
	text, err := os.ReadFile(filepath.Join(dir, "summary.json")) //nolint:gosec // The test's own directory.
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(text, &sum); err != nil {
		t.Fatal(err)
	}
	if sum.Failed != 0 || sum.Outcomes[dropped] != 20 || sum.Outcomes[cut] != 20 || sum.PeakConnected != 20 || sum.Rush.Count != 20 {
		t.Errorf("the summary says %s", text)
	}
	if watched && (sum.Server == nil || sum.Server.MemoryPeak <= 0 || sum.Server.Missing != 0) {
		t.Errorf("the server's usage is %+v", sum.Server)
	}
	if !strings.Contains(out.String(), "Sessions: 40, of which 0 failed.") {
		t.Errorf("the printed summary is:\n%s", out.String())
	}
	table := func(name string) [][]string {
		f, err := os.Open(filepath.Join(dir, name)) //nolint:gosec // The test's own directory.
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }() // Only read.
		rows, err := csv.NewReader(f).ReadAll()
		if err != nil {
			t.Fatalf("%s cannot be read: %v", name, err)
		}
		return rows
	}
	if n := len(table("sessions.csv")); n != 41 {
		t.Errorf("sessions.csv has %d rows, want the column names and 40 sessions", n)
	}
	// How many samples there are depends on the machine: a busy one skips
	// ticks. Each part of the run must have some.
	var phases []string
	for _, row := range table("samples.csv")[1:] {
		phases = append(phases, row[slices.Index(sampleColumns, "phase")])
	}
	during := func(phase string) bool { return phase == ramp || phase == steady }
	if n := len(phases); n < 3 || phases[0] != before || phases[n-1] != after || !slices.ContainsFunc(phases, during) {
		t.Errorf("samples.csv has samples of the phases %q, want some before, during and after the load", phases)
	}

	if err := run(t.Context(), o, io.Discard, io.Discard); err == nil {
		t.Error("a second run wrote over the results of the first")
	}
	o.url.Path, o.out = "/other", filepath.Join(t.TempDir(), "other")
	if err := run(t.Context(), o, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "status 404") {
		t.Errorf("a stream that does not exist gives the error %v", err)
	}
}

func TestICYCounter(t *testing.T) {
	// Two bytes of audio, an empty block, two bytes, a block of 16, one byte.
	data := append([]byte{1, 1, 0, 1, 1, 1}, make([]byte, 16)...)
	data = append(data, 1)
	for size := 1; size <= len(data); size++ {
		c, audio := newICYCounter(2), 0
		for piece := range slices.Chunk(data, size) {
			audio += c.count(piece)
		}
		if audio != 5 {
			t.Errorf("in pieces of %d bytes, %d bytes count as audio, want 5", size, audio)
		}
	}
}

// FuzzICYCounter checks that where the stream is cut into pieces does not
// change the count.
func FuzzICYCounter(f *testing.F) {
	f.Add([]byte{1, 1, 0, 1, 1, 1, 2, 3}, 2, 3)
	f.Add([]byte{255}, 1, 1)
	f.Add([]byte{}, 0, 0)
	f.Fuzz(func(t *testing.T, data []byte, interval, cutAt int) {
		whole := newICYCounter(interval).count(data)
		if whole < 0 || whole > len(data) {
			t.Fatalf("%d of %d bytes count as audio", whole, len(data))
		}
		cutAt = max(0, min(cutAt, len(data)))
		c := newICYCounter(interval)
		if parts := c.count(data[:cutAt]) + c.count(data[cutAt:]); parts != whole {
			t.Fatalf("in two pieces %d bytes count as audio, whole %d", parts, whole)
		}
	})
}
