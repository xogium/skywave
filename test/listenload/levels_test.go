// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestSteppedPlan(t *testing.T) {
	p := plan{listeners: 60, first: 20, step: 25, ramp: 10 * time.Second, hold: 50 * time.Second}
	if got := p.levels(); got != 3 {
		t.Errorf("%d levels, want 3: 20, 45 and 60 listeners", got)
	}
	for at, want := range map[time.Duration]int{0: 20, 59 * time.Second: 20, time.Minute: 45, 2 * time.Minute: 60, time.Hour: 60} {
		if got := p.wanted(at); got != want {
			t.Errorf("%d listeners after %s, want %d", got, at, want)
		}
	}
	for number, want := range map[int]time.Duration{0: 0, 10: 5 * time.Second, 20: time.Minute, 45: 2 * time.Minute, 59: 2*time.Minute + 5600*time.Millisecond} {
		if got := p.arrives(number); got != want {
			t.Errorf("listener %d arrives after %s, want %s", number, got, want)
		}
	}
	for _, tt := range []struct {
		from, to time.Duration
		want     bool
	}{
		{-time.Second, 0, true},
		{5 * time.Second, 15 * time.Second, true},
		{10 * time.Second, 20 * time.Second, false},
		{49 * time.Second, 59 * time.Second, false},
		{55 * time.Second, 65 * time.Second, true},
		{70 * time.Second, 80 * time.Second, false},
	} {
		if got := p.arriving(tt.from, tt.to); got != tt.want {
			t.Errorf("arriving between %s and %s: %t, want %t", tt.from, tt.to, got, tt.want)
		}
	}
}

func TestLoadFollowsTheLevels(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := plan{
			listeners: 40, first: 10, step: 15, ramp: 10 * time.Second, hold: 50 * time.Second, duration: 3 * time.Minute,
			median: 24 * time.Hour, pauseMin: time.Second, pauseMax: time.Second, seed: 1,
		}
		var counts []int64
		runLoad(t, p, func(n int64) { counts = append(counts, n) })
		for second, want := range map[int]int64{30: 10, 58: 10, 90: 25, 118: 25, 150: 40} {
			if got := counts[second]; got != want {
				t.Errorf("%d listeners were connected after %d seconds, want %d", got, second, want)
			}
		}
	})
}

func TestJudge(t *testing.T) {
	good := level{Listeners: 10000, Connected: 9900, Failed: 10, Stalls: 10, Rate: 0.999, GeneratorLate: spread{P50: 4, Max: 300}}
	for _, tt := range []struct {
		name               string
		change             func(l *level)
		gone               bool
		problem, generator string
	}{
		{name: "a good level", change: func(*level) {}},
		{name: "too short to have a rate", change: func(l *level) { l.Rate = 0 }},
		{name: "failures", change: func(l *level) { l.Failed = 11 }, problem: "11 sessions failed"},
		{name: "stalls", change: func(l *level) { l.Stalls = 11 }, problem: "the audio stalled 11 times"},
		{name: "missing audio", change: func(l *level) { l.Rate = 0.9 }, problem: "the listeners received 90.0% of the audio"},
		{name: "missing listeners", change: func(l *level) { l.Connected = 9000 }, problem: "only 9000 of 10000 listeners"},
		{name: "a server that stopped", change: func(*level) {}, gone: true, problem: "the server process could no longer be read"},
		{name: "no ports left", change: func(l *level) { l.GeneratorErrors = 1 }, generator: "it ran out of files or ports 1 times"},
		{
			name: "no files left, not even to read the server's usage", gone: true, generator: "it ran out of files or ports 300 times",
			change: func(l *level) { l.GeneratorErrors, l.Connected = 300, 9000 },
		},
		{name: "a slow generator", change: func(l *level) { l.GeneratorLate.P50 = 80 }, generator: "its timers were late by p50 80 ms"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			l := good
			tt.change(&l)
			l.judge(limits{tolerate: 0.001, minRate: 0.98}, tt.gone)
			problems, generator := strings.Join(l.Problems, ", "), strings.Join(l.GeneratorProblems, ", ")
			if !strings.Contains(problems, tt.problem) || (tt.problem == "") != (problems == "") {
				t.Errorf("the problems are %q, want %q", problems, tt.problem)
			}
			if generator != tt.generator {
				t.Errorf("the load generator's problems are %q, want %q", generator, tt.generator)
			}
			if want := tt.problem == "" && tt.generator == ""; l.passed() != want {
				t.Errorf("passed is %t, want %t", l.passed(), want)
			}
		})
	}
}

// TestMeter checks that the meter sees a stall and missing audio while
// the listener is still connected.
func TestMeter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tg := pipeTarget(func(conn net.Conn, _ *http.Request) {
			_, _ = io.WriteString(conn, okHead)
			_, _ = conn.Write(make([]byte, 65536))
			if stream(conn, 30*time.Second, testPiece/2) {
				time.Sleep(5 * time.Second)
				stream(conn, time.Hour, testPiece)
			}
		})
		ctx, cancel := context.WithTimeoutCause(t.Context(), 2*time.Minute, errLeft)
		defer cancel()
		var playing sync.WaitGroup
		playing.Go(func() { tg.play(ctx, false) })
		time.Sleep(29 * time.Second)
		r := tg.meter.read()
		if rate := float64(r.settledAudio) / time.Duration(r.settledTime).Seconds() / testRate; rate < 0.49 || rate > 0.51 || r.stalls != 0 {
			t.Errorf("after 29s the rate is %f with %d stalls, want 0.5 with none", rate, r.stalls)
		}
		if first := tg.meter.takeFirstBytes(); len(first) != 1 || len(tg.meter.takeFirstBytes()) != 0 {
			t.Errorf("the times to the first byte are %v, want one, given once", first)
		}
		time.Sleep(10 * time.Second)
		if r := tg.meter.read(); r.stalls != 1 || r.failed != 0 {
			t.Errorf("after 39s there are %d stalls and %d failures, want 1 and none", r.stalls, r.failed)
		}
		playing.Wait()
		time.Sleep(time.Second) // The server notices that the listener left.
	})
}

func TestLevelOptions(t *testing.T) {
	base := []string{"-url", "http://stream.example.com/live", "-out", "results", "-step", "100"}
	o, err := parseOptions(append(slices.Clone(base), "-listeners", "450", "-from", "192.0.2.1, 2001:db8::1"), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if o.plan.first != 100 || o.plan.levels() != 5 || o.plan.duration != 5*90*time.Second {
		t.Errorf("the plan is %+v, want 5 levels of 90s from 100 listeners", o.plan)
	}
	if want := []netip.Addr{netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("2001:db8::1")}; !slices.Equal(o.from, want) {
		t.Errorf("the addresses are %v, want %v", o.from, want)
	}
	for _, args := range [][]string{
		{"-step", "-1"},
		{"-step", "0", "-first", "10"},
		{"-first", "501"},
		{"-step", "501"},
		{"-hold", "15s"},
		{"-duration", "1h"},
		{"-wave", "1h"},
		{"-drops", "1m"},
		{"-tolerate", "2"},
		{"-from", "localhost"},
	} {
		if _, err := parseOptions(append(slices.Clone(base), args...), io.Discard); err == nil {
			t.Errorf("%q is accepted", args)
		}
	}
}

// TestRunLevels raises the load on a server that lets only 12 listeners
// in, until that shows.
func TestRunLevels(t *testing.T) {
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	from := "127.0.0.1"
	if runtime.GOOS == "linux" {
		from += ",127.0.0.2" // Elsewhere only the first exists.
	}
	var inside atomic.Int64
	var mu sync.Mutex
	hosts := map[string]bool{}
	srv := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		mu.Lock()
		hosts[host] = true
		mu.Unlock()
		defer inside.Add(-1)
		if inside.Add(1) > 12 {
			http.Error(w, "full", http.StatusServiceUnavailable)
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

	o, err := parseOptions([]string{
		"-url", "http://" + ln.Addr().String() + "/live", "-out", filepath.Join(t.TempDir(), "results"), "-from", from,
		"-listeners", "50", "-step", "10", "-ramp", "200ms", "-hold", "1s", "-sample", "200ms", "-after", "0s",
	}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	var out, progress bytes.Buffer
	if err := run(t.Context(), o, &out, &progress); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Level 1, 10 listeners: went well.",
		"Level 2, 20 listeners: ",
		"The last level that went well had 10 listeners; the load stopped at 20.",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the printed summary lacks %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "Level 3") || strings.Contains(out.String(), "interrupted") {
		t.Errorf("the load went on after a level that failed:\n%s", out.String())
	}
	if !strings.Contains(progress.String(), "Level 1 of 5, 10 listeners: went well.") {
		t.Errorf("the progress does not name the first level:\n%s", progress.String())
	}
	if want := strings.Count(from, ",") + 1; len(hosts) != want {
		t.Errorf("the listeners came from %v, want %d addresses", hosts, want)
	}
}
