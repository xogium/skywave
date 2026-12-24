// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"context"
	"math"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"
)

// plan says how many listeners there are and how they come and go.
type plan struct {
	// listeners is the most there are at once. With a wave, their number
	// follows a cosine from there down to least and back, once per wave.
	listeners, least int
	wave             time.Duration
	duration, ramp   time.Duration
	// Sessions last a random time with a log-normal distribution.
	median time.Duration
	spread float64
	// Between two sessions a listener pauses for a random time.
	pauseMin, pauseMax time.Duration
	icyShare           float64
	// drops are the moments at which every listener leaves at once and
	// connects again without a pause.
	drops []time.Duration
	seed  uint64
}

// wanted returns how many listeners there should be at a time since the
// start.
func (p *plan) wanted(at time.Duration) int {
	if p.wave <= 0 {
		return p.listeners
	}
	depth := float64(p.listeners-p.least) / 2
	turn := 2 * math.Pi * at.Seconds() / p.wave.Seconds()
	return int(math.Round(float64(p.least) + depth*(1+math.Cos(turn))))
}

// load runs the listeners of a plan.
type load struct {
	plan    plan
	target  target
	results chan<- result
	started atomic.Int64
	begin   time.Time

	mu sync.Mutex
	// crowd is the context of every session begun since the last mass
	// disconnect, which cancels it.
	crowd     context.Context
	dropCrowd context.CancelCauseFunc
}

// run returns once the plan's duration has passed, or ctx ended, and
// every listener has left. They all leave at once.
func (l *load) run(ctx context.Context) {
	ctx, cancel := context.WithTimeoutCause(ctx, l.plan.duration, errOver)
	defer cancel()
	l.begin = time.Now()
	l.renewCrowd(ctx)
	var slots sync.WaitGroup
	for i := range l.plan.listeners {
		slots.Go(func() { l.slot(ctx, i) })
	}
	for _, at := range l.plan.drops {
		if !sleep(ctx, at-time.Since(l.begin)) {
			break
		}
		l.renewCrowd(ctx)
	}
	slots.Wait()
}

// renewCrowd makes every connected listener leave, if there are any, and
// lets the sessions that follow run until the next call.
func (l *load) renewCrowd(ctx context.Context) {
	l.mu.Lock()
	defer l.mu.Unlock()
	drop := l.dropCrowd
	l.crowd, l.dropCrowd = context.WithCancelCause(ctx)
	if drop != nil {
		drop(errDropped)
	}
}

// slot is one listener that connects, listens, leaves, pauses and comes
// back. Its choices depend on the seed and its number alone, so that two
// servers tested with the same plan meet the same listeners.
func (l *load) slot(ctx context.Context, number int) {
	p := &l.plan
	random := rand.New(rand.NewPCG(p.seed, uint64(number))) //nolint:gosec // Test load, not a secret; number is never negative.
	if !sleep(ctx, p.ramp*time.Duration(number)/time.Duration(p.listeners)) {
		return
	}
	rush := false
	for ctx.Err() == nil {
		if number >= p.wanted(time.Since(l.begin)) {
			sleep(ctx, time.Second)
			rush = false
			continue
		}
		length := time.Duration(float64(p.median) * math.Exp(p.spread*random.NormFloat64()))
		icy := random.Float64() < p.icyShare
		pause := p.pauseMin + time.Duration(random.Float64()*float64(p.pauseMax-p.pauseMin))

		l.mu.Lock()
		crowd := l.crowd
		l.mu.Unlock()
		session, cancel := context.WithTimeoutCause(crowd, max(length, time.Second), errLeft)
		l.started.Add(1)
		start := time.Since(l.begin)
		r := l.target.play(session, icy) //nolint:contextcheck // The crowd's context comes from ctx.
		cancel()
		r.slot, r.start, r.rush = number, start, rush
		l.results <- r
		if rush = r.outcome == dropped; !rush {
			sleep(ctx, pause)
		}
	}
}

// sleep waits for d and reports whether ctx is still valid.
func sleep(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return ctx.Err() == nil
	case <-ctx.Done():
		return false
	}
}
