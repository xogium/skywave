// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/observe/observetest"
)

// pings records when a watchdog pinged.
type pings struct {
	mu sync.Mutex
	at []time.Time
}

func (p *pings) ping() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.at = append(p.at, time.Now())
	return nil
}

// since returns the pings sent at or after from.
func (p *pings) since(from time.Time) []time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []time.Time
	for _, at := range p.at {
		if !at.Before(from) {
			out = append(out, at)
		}
	}
	return out
}

// longestGap returns the longest time between from, the pings in
// between, and to: how long the service manager went without a ping.
func (p *pings) longestGap(from, to time.Time) time.Duration {
	last, gap := from, time.Duration(0)
	for _, at := range p.since(from) {
		if at.After(to) {
			break
		}
		gap = max(gap, at.Sub(last))
		last = at
	}
	return max(gap, to.Sub(last))
}

// gate is a check that passes at once while open and waits while
// closed, counting the times it ran.
type gate struct {
	mu      sync.Mutex
	open    chan struct{}
	runs    atomic.Int32
	waiting atomic.Int32
}

func newGate() *gate {
	g := &gate{open: make(chan struct{})}
	close(g.open)
	return g
}

func (g *gate) close() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.open = make(chan struct{})
}

func (g *gate) reopen() {
	g.mu.Lock()
	defer g.mu.Unlock()
	close(g.open)
}

func (g *gate) run() error {
	g.runs.Add(1)
	g.mu.Lock()
	open := g.open
	g.mu.Unlock()
	g.waiting.Add(1)
	defer g.waiting.Add(-1)
	<-open
	return nil
}

// startWatchdog runs a watchdog with interval and checks, logging to
// logs, until the test ends.
func startWatchdog(t *testing.T, interval time.Duration, log *slog.Logger, checks ...watchdogCheck) *pings {
	t.Helper()
	p := &pings{}
	stop := make(chan struct{})
	done := make(chan struct{})
	w := &watchdog{interval: interval, checks: checks, ping: p.ping, log: log}
	go func() {
		w.run(stop)
		close(done)
	}()
	t.Cleanup(func() {
		close(stop)
		<-done
	})
	return p
}

// waitFor waits up to 5 seconds for cond.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !cond(); {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not happen within 5 seconds", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// testInterval is the interval of the watchdogs tested. This file's tests
// run on a fake clock, so a busy machine does not delay the pings they
// time.
const testInterval = 400 * time.Millisecond

// TestWatchdogPingsWhileHealthy checks that a watchdog whose checks pass
// never lets the service manager go longer than half the interval
// without a ping.
func TestWatchdogPingsWhileHealthy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		logs := &observetest.Logs{}
		g := newGate()
		start := time.Now()
		p := startWatchdog(t, testInterval, observe.NewLogger(logs, observe.Options{}), watchdogCheck{name: "gate", run: g.run})
		time.Sleep(3 * testInterval)
		end := time.Now()
		if gap := p.longestGap(start, end); gap > testInterval/2 {
			t.Errorf("the longest time without a ping was %v, more than half the interval of %v", gap, testInterval)
		}
		if strings.Contains(logs.String(), "SW-WATCHDOG") {
			t.Errorf("a healthy watchdog logged:\n%s", logs.String())
		}
	})
}

// TestWatchdogStopsWhileACheckIsStuck checks that the pings stop while
// a check waits, long enough for the service manager to act, that the
// stuck check is named in the log, that no other round starts meanwhile,
// and that the pings resume as soon as the check returns.
func TestWatchdogStopsWhileACheckIsStuck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		logs := &observetest.Logs{}
		first, stuckOne := newGate(), newGate()
		p := startWatchdog(t, testInterval, observe.NewLogger(logs, observe.Options{}),
			watchdogCheck{name: "first", run: first.run}, watchdogCheck{name: "the stuck one", run: stuckOne.run})
		waitFor(t, "the first ping", func() bool { return len(p.since(time.Time{})) > 0 })

		stuckOne.close()
		waitFor(t, "the stuck check being reached", func() bool { return stuckOne.waiting.Load() == 1 })
		stuckAt := time.Now()
		runs := first.runs.Load()
		time.Sleep(2 * testInterval)
		// The service manager restarts after a whole interval without a
		// ping; the last ping comes at most half an interval and a tick
		// after the stall began.
		if late := p.since(stuckAt.Add(testInterval/2 + testInterval/4 + 50*time.Millisecond)); len(late) > 0 {
			t.Errorf("the watchdog pinged %v after a check was stuck at %v", late[0].Sub(stuckAt), stuckAt)
		}
		if gap := p.longestGap(stuckAt, time.Now()); gap < testInterval {
			t.Errorf("the longest time without a ping while a check was stuck was %v, less than the interval of %v", gap, testInterval)
		}
		if n := first.runs.Load(); n != runs {
			t.Errorf("%d more rounds of checks started while one was stuck", n-runs)
		}
		if got := logs.String(); !strings.Contains(got, "id=SW-WATCHDOG-STUCK") || !strings.Contains(got, `check="the stuck one"`) {
			t.Errorf("the log does not name the stuck check:\n%s", got)
		}

		released := time.Now()
		stuckOne.reopen()
		waitFor(t, "a ping after the check returned", func() bool { return len(p.since(released)) > 0 })
		if d := p.since(released)[0].Sub(released); d > 100*time.Millisecond {
			t.Errorf("the first ping came %v after the check returned", d)
		}
		waitFor(t, "SW-WATCHDOG-RECOVERED", func() bool { return strings.Contains(logs.String(), "id=SW-WATCHDOG-RECOVERED") })
	})
}

// TestWatchdogToleratesShortStalls checks that a check that waits for
// less than three quarters of the interval, as a lock held longer than
// usual under load would, never leaves the service manager a whole
// interval without a ping.
func TestWatchdogToleratesShortStalls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		logs := &observetest.Logs{}
		g := newGate()
		start := time.Now()
		p := startWatchdog(t, testInterval, observe.NewLogger(logs, observe.Options{}), watchdogCheck{name: "slow", run: g.run})
		for range 3 {
			waitFor(t, "the slow check being reached", func() bool { return g.waiting.Load() == 0 })
			g.close()
			waitFor(t, "the slow check being reached", func() bool { return g.waiting.Load() == 1 })
			time.Sleep(testInterval * 6 / 10)
			g.reopen()
			time.Sleep(testInterval / 10)
		}
		if gap := p.longestGap(start, time.Now()); gap >= testInterval*9/10 {
			t.Errorf("stalls of 60%% of the interval left %v without a ping, close to or past the interval of %v", gap, testInterval)
		}
	})
}

// TestWatchdogFailedCheck checks that a check that reports a stall stops
// the pings, with its error in the log, until it passes again.
func TestWatchdogFailedCheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		logs := &observetest.Logs{}
		var failing atomic.Bool
		failing.Store(true)
		check := func() error {
			if failing.Load() {
				return errors.New("the accept loop of 192.0.2.1:8000 has been handing one connection on for 1m0s")
			}
			return nil
		}
		start := time.Now()
		p := startWatchdog(t, testInterval, observe.NewLogger(logs, observe.Options{}), watchdogCheck{name: "accept loops", run: check})
		time.Sleep(2 * testInterval)
		if n := len(p.since(start)); n > 0 {
			t.Errorf("the watchdog pinged %d times while its only check failed", n)
		}
		if got := logs.String(); !strings.Contains(got, "id=SW-WATCHDOG-STUCK") || !strings.Contains(got, "192.0.2.1:8000") {
			t.Errorf("the log lacks the failed check's error:\n%s", got)
		}
		failing.Store(false)
		waitFor(t, "a ping after the check passed", func() bool { return len(p.since(start)) > 0 })
	})
}

// blockingHandler is a log handler whose writes never finish, as when
// the journal stops reading.
type blockingHandler struct{ block chan struct{} }

func (h blockingHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h blockingHandler) Handle(context.Context, slog.Record) error {
	<-h.block
	return nil
}
func (h blockingHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h blockingHandler) WithGroup(string) slog.Handler      { return h }

// TestWatchdogPingsWhenTheLogBlocks checks that a log that cannot be
// written neither stops the pings of a healthy server nor keeps them
// stopped once a stuck check returns.
func TestWatchdogPingsWhenTheLogBlocks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		block := make(chan struct{})
		defer close(block)
		g := newGate()
		p := startWatchdog(t, testInterval, slog.New(blockingHandler{block: block}), watchdogCheck{name: "gate", run: g.run})
		waitFor(t, "the first ping", func() bool { return len(p.since(time.Time{})) > 0 })
		// A stall makes the watchdog log, which blocks its log goroutine.
		g.close()
		time.Sleep(testInterval)
		g.reopen()
		start := time.Now()
		time.Sleep(2 * testInterval)
		if gap := p.longestGap(start, time.Now()); gap > testInterval/2 {
			t.Errorf("with the log blocked, the longest time without a ping was %v", gap)
		}
	})
}

// TestWatchdogStops checks that no ping follows the stop.
func TestWatchdogStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &pings{}
		stop := make(chan struct{})
		done := make(chan struct{})
		w := &watchdog{interval: testInterval, checks: []watchdogCheck{{name: "gate", run: newGate().run}}, ping: p.ping, log: slog.New(slog.DiscardHandler)}
		go func() {
			w.run(stop)
			close(done)
		}()
		waitFor(t, "the first ping", func() bool { return len(p.since(time.Time{})) > 0 })
		close(stop)
		<-done
		time.Sleep(time.Millisecond)
		stopped := time.Now()
		time.Sleep(testInterval)
		if n := len(p.since(stopped)); n > 0 {
			t.Errorf("the watchdog pinged %d times after it stopped", n)
		}
	})
}
