// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/xogium/skywave/internal/observe"
)

// watchdogCheck is one thing the watchdog checks before it tells the
// service manager that Skywave is healthy.
type watchdogCheck struct {
	// name says what is checked, in the log.
	name string
	// run returns once what it checks is shown to work, with nil, or
	// with an error when it found it stuck. A check of a lock waits for
	// the lock, however long that takes.
	run func() error
}

// watchdog tells the service manager, every so often, that Skywave is
// healthy, as systemd's WatchdogSec expects, but only after its checks
// have shown it: a round of checks runs every quarter of the interval,
// one check after another, and a ping is sent while the last round to
// pass ended less than half the interval ago.
//
// A check that does not return, such as one waiting for a lock that
// something holds for good, holds its round, and no other round starts
// until it returns: the pings stop, and the service manager restarts
// Skywave once a whole interval passes without one. A stall that ends
// within three quarters of the interval of the last passing round never
// stops the pings for long enough.
//
// The goroutine that sends pings never waits for anything else: the
// checks run on another, and log lines are handed to a third, so that
// a log that cannot be written, such as a stalled journal, neither
// stops the pings nor is mistaken for a stall of Skywave.
type watchdog struct {
	interval time.Duration
	checks   []watchdogCheck
	ping     func() error
	log      *slog.Logger
}

// roundResult is how a round of checks ended: err is nil when every
// check passed, and otherwise the error of check, the one that failed.
type roundResult struct {
	check string
	err   error
}

// run sends pings until stop is closed. A round of checks stuck at that
// moment stays stuck on its goroutine, which ends when its check
// returns.
func (w *watchdog) run(stop <-chan struct{}) {
	logs := make(chan func(), 8)
	go func() {
		for {
			select {
			case line := <-logs:
				line()
			case <-stop:
				return
			}
		}
	}()
	// log hands line to the log goroutine, or drops it when that
	// goroutine has fallen behind.
	log := func(line func()) {
		select {
		case logs <- line:
		default:
		}
	}

	tick := w.interval / 4
	fresh := w.interval / 2
	ticker := time.NewTicker(tick)
	defer ticker.Stop()

	results := make(chan roundResult, 1)
	var current atomic.Pointer[string]
	var (
		inFlight     bool
		roundStarted time.Time
		lastPassed   time.Time
		stuckSince   time.Time
		pingFailing  bool
	)
	startRound := func() {
		inFlight, roundStarted = true, time.Now()
		go func() {
			for _, c := range w.checks {
				current.Store(&c.name)
				if err := c.run(); err != nil {
					results <- roundResult{check: c.name, err: err}
					return
				}
			}
			results <- roundResult{}
		}()
	}
	sendPing := func() {
		err := w.ping()
		switch {
		case err != nil && !pingFailing:
			pingFailing = true
			log(func() {
				w.log.Warn("Skywave could not tell the service manager that it is healthy, so the manager may restart it.",
					observe.ID("SW-WATCHDOG-PING-FAILED"), "error", err)
			})
		case err == nil:
			pingFailing = false
		}
	}
	stuck := func(check string, err error, since time.Time) {
		if !stuckSince.IsZero() {
			return
		}
		stuckSince = since
		d := time.Since(since).Round(time.Second)
		log(func() {
			if err != nil {
				w.log.Error("Part of Skywave is stuck, so Skywave no longer tells the service manager that it is healthy; the manager restarts Skywave if it stays stuck.",
					observe.ID("SW-WATCHDOG-STUCK"), "check", check, "stuck_for", d.String(), "error", err)
				return
			}
			w.log.Error("Part of Skywave is stuck, so Skywave no longer tells the service manager that it is healthy; the manager restarts Skywave if it stays stuck.",
				observe.ID("SW-WATCHDOG-STUCK"), "check", check, "stuck_for", d.String())
		})
	}

	startRound()
	for {
		select {
		case <-stop:
			return
		case r := <-results:
			inFlight = false
			if r.err != nil {
				stuck(r.check, r.err, roundStarted)
				continue
			}
			lastPassed = time.Now()
			if !stuckSince.IsZero() {
				d := time.Since(stuckSince).Round(time.Second)
				stuckSince = time.Time{}
				log(func() {
					w.log.Warn("The part of Skywave that was stuck works again, so Skywave tells the service manager that it is healthy again.",
						observe.ID("SW-WATCHDOG-RECOVERED"), "stuck_for", d.String())
				})
			}
			sendPing()
		case now := <-ticker.C:
			if !lastPassed.IsZero() && now.Sub(lastPassed) < fresh {
				sendPing()
			}
			if !inFlight {
				startRound()
			} else if now.Sub(roundStarted) >= fresh {
				name := "the first check"
				if c := current.Load(); c != nil {
					name = *c
				}
				stuck(name, nil, roundStarted)
			}
		}
	}
}

// watchdogChecks returns what the watchdog checks before it tells the
// service manager that the server is healthy: that every lock taken
// while accepting connections, serving listeners and sources, checking
// passwords and serving the web admin can be taken, and that no accept
// loop is stuck handing a connection on. None of these waits for I/O,
// so each passes within moments unless something is stuck for good.
//
// What only a reload or a shutdown needs is left out: a reload stuck
// reading a file on an unreachable file system leaves Skywave serving,
// and a restart could not read the file either. So are the state file,
// whose lock may wait for skywave reset-two-step, the log, whose writes
// wait for the journal, and SRT listeners and relays, whose locks wait
// for their sockets to close.
func (s *Server) watchdogChecks(r *running) []watchdogCheck {
	lock := func(probe func()) func() error {
		return func() error {
			probe()
			return nil
		}
	}
	return []watchdogCheck{
		{name: "accept loops", run: func() error { return r.acceptStuck(time.Now(), s.watchdogInterval/2) }},
		{name: "connection limits", run: lock(func() { s.limits.Load().probe() })},
		{name: "mounts", run: lock(s.mounts.Probe)},
		{name: "password checks", run: lock(s.verifier.Probe)},
		{name: "listeners", run: lock(s.stream.Probe)},
		{name: "web admin", run: lock(s.pages.Probe)},
	}
}
