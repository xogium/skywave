// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// meter counts what the listeners experience while they are connected,
// since a session that lasts an hour gives its result only at its end.
type meter struct {
	failed, stalls, generatorErrors atomic.Int64
	// settledAudio is the bytes of audio that sessions received later
	// than settle after their first byte, and settledTime the
	// nanoseconds it took them, added up.
	settledAudio, settledTime atomic.Int64

	mu        sync.Mutex
	firstByte []float64 // Milliseconds, since the last call of read.
}

func (m *meter) answered(d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.firstByte = append(m.firstByte, milliseconds(d))
}

func (m *meter) settled(audio int64, d time.Duration) {
	m.settledAudio.Add(audio)
	m.settledTime.Add(int64(d))
}

func (m *meter) ended(o outcome) {
	switch {
	case o.failed():
		m.failed.Add(1)
	case o == generatorError:
		m.generatorErrors.Add(1)
	}
}

// reading is the state of a meter at one moment.
type reading struct {
	failed, stalls, generatorErrors, settledAudio, settledTime int64
}

func (m *meter) read() reading {
	return reading{
		failed: m.failed.Load(), stalls: m.stalls.Load(), generatorErrors: m.generatorErrors.Load(),
		settledAudio: m.settledAudio.Load(), settledTime: m.settledTime.Load(),
	}
}

// takeFirstBytes returns the times to the first byte since the last call.
func (m *meter) takeFirstBytes() []float64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	taken := m.firstByte
	m.firstByte = nil
	return taken
}

// level is what one level of a stepped load measured. The figures of the
// two processes are means over the samples taken once its listeners had
// arrived.
type level struct {
	Listeners int   `json:"listeners"`
	Connected int64 `json:"connected"` // At the end of the level.
	Failed    int64 `json:"failed"`
	Stalls    int64 `json:"stalls"`
	// Rate is the audio received in relation to the stream's bit rate,
	// or 0 when no session was old enough to tell.
	Rate            float64 `json:"rate"`
	FirstByte       spread  `json:"first_byte_ms"`
	ServerCPU       float64 `json:"server_cpu_percent"`
	ServerMemory    float64 `json:"server_memory_mib"`
	GeneratorCPU    float64 `json:"generator_cpu_percent"`
	GeneratorLate   spread  `json:"generator_late_ms"`
	GeneratorErrors int64   `json:"generator_errors"`
	// Problems says what went wrong for the listeners, and
	// GeneratorProblems why the load generator may be to blame.
	Problems          []string `json:"problems"`
	GeneratorProblems []string `json:"generator_problems"`
}

// limits are what a level must keep to.
type limits struct {
	tolerate float64 // The share of the listeners that may fail or stall.
	minRate  float64
}

// leastConnected is the share of a level's listeners that must be
// connected at its end. Some always are in the pause between two
// sessions.
const leastConnected = 0.95

// judge fills in the problems of a level.
func (l *level) judge(lim limits, serverGone bool) {
	allowed := int64(lim.tolerate * float64(l.Listeners))
	problem := func(format string, args ...any) { l.Problems = append(l.Problems, fmt.Sprintf(format, args...)) }
	// Without files left, the generator can neither read the server's
	// usage nor connect every listener.
	starved := l.GeneratorErrors > 0
	if serverGone && !starved {
		problem("the server process could no longer be read, so it may have stopped")
	}
	if l.Failed > allowed {
		problem("%d sessions failed", l.Failed)
	}
	if l.Stalls > allowed {
		problem("the audio stalled %d times", l.Stalls)
	}
	if l.Rate > 0 && l.Rate < lim.minRate {
		problem("the listeners received %.1f%% of the audio", 100*l.Rate)
	}
	if float64(l.Connected) < leastConnected*float64(l.Listeners) && !starved {
		problem("only %d of %d listeners were connected at the end", l.Connected, l.Listeners)
	}
	if l.GeneratorErrors > 0 {
		l.GeneratorProblems = append(l.GeneratorProblems, fmt.Sprintf("it ran out of files or ports %d times", l.GeneratorErrors))
	}
	// Half of the samples: one late timer happens to any program.
	if l.GeneratorLate.P50 > lateLimit {
		l.GeneratorProblems = append(l.GeneratorProblems, fmt.Sprintf("its timers were late by p50 %.0f ms", l.GeneratorLate.P50))
	}
}

// passed reports whether the load may go on to the next level. It may
// not when the generator is overloaded either, since what it measures
// then says little about the server.
func (l *level) passed() bool { return len(l.Problems) == 0 && len(l.GeneratorProblems) == 0 }

func (l *level) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d listeners: ", l.Listeners)
	switch {
	case l.passed():
		b.WriteString("went well")
	case len(l.Problems) == 0:
		b.WriteString("the load generator gave out")
	default:
		b.WriteString(strings.Join(l.Problems, ", "))
	}
	if len(l.GeneratorProblems) > 0 {
		fmt.Fprintf(&b, "; of the load generator, %s", strings.Join(l.GeneratorProblems, " and "))
	}
	fmt.Fprintf(&b, ". Server at %.0f%% CPU and %.0f MiB, load generator at %.0f%% CPU. ", l.ServerCPU, l.ServerMemory, l.GeneratorCPU)
	fmt.Fprintf(&b, "Time to first byte p50 %.1f ms, p99 %.1f ms, at most %.1f ms.", l.FirstByte.P50, l.FirstByte.P99, l.FirstByte.Max)
	return b.String()
}

// levels measures the levels of a stepped load, one after the other.
type levels struct {
	plan     *plan
	limits   limits
	byteRate float64
	meter    *meter
	done     []level

	atStart, atHold reading
}

// held notes that the listeners of the current level have arrived, from
// when on the audio they receive is measured.
func (ls *levels) held() { ls.atHold = ls.meter.read() }

// end measures and judges the current level, given how many listeners
// are connected and every sample so far, and begins the next.
func (ls *levels) end(connected int64, samples []sample, watched bool) *level {
	number := len(ls.done)
	begin := time.Duration(number) * ls.plan.levelLength()
	now := ls.meter.read()
	l := level{
		Listeners: ls.plan.wanted(begin), Connected: connected,
		Failed: now.failed - ls.atStart.failed, Stalls: now.stalls - ls.atStart.stalls,
		GeneratorErrors: now.generatorErrors - ls.atStart.generatorErrors,
		FirstByte:       spreadOf(ls.meter.takeFirstBytes()),
		Problems:        []string{}, GeneratorProblems: []string{},
	}
	if d := time.Duration(now.settledTime - ls.atHold.settledTime); d > 0 {
		l.Rate = float64(now.settledAudio-ls.atHold.settledAudio) / d.Seconds() / ls.byteRate
	}
	var cpu, memory, generatorCPU, late []float64
	gone := false
	for _, s := range samples {
		if s.at < begin || s.phase != steady {
			continue
		}
		generatorCPU = append(generatorCPU, s.generatorCPU)
		late = append(late, milliseconds(s.late))
		if s.server == nil {
			gone = watched
			continue
		}
		cpu = append(cpu, s.serverCPU)
		memory = append(memory, float64(s.server.memory)/mebibyte)
	}
	l.ServerCPU, l.ServerMemory, l.GeneratorCPU, l.GeneratorLate = mean(cpu), mean(memory), mean(generatorCPU), spreadOf(late)
	l.judge(ls.limits, gone)
	ls.done = append(ls.done, l)
	ls.atStart = now
	return &ls.done[number]
}

// writeLevels prints the levels and what they show, a sentence or two
// per line.
func writeLevels(b *strings.Builder, done []level) {
	good := 0
	for i := range done {
		fmt.Fprintf(b, "Level %d, %s\n", i+1, done[i].String())
		if done[i].passed() {
			good = done[i].Listeners
		}
	}
	last := &done[len(done)-1]
	switch {
	case last.passed():
		fmt.Fprintf(b, "Every level that ended went well, up to %d listeners.\n", good)
		return
	case good > 0:
		fmt.Fprintf(b, "The last level that went well had %d listeners; the load stopped at %d.\n", good, last.Listeners)
	default:
		fmt.Fprintf(b, "No level went well; the load stopped at %d listeners.\n", last.Listeners)
	}
	if len(last.GeneratorProblems) > 0 {
		b.WriteString("Warning: the load generator gave out at that level, so it does not show the limit of the server.\n")
	}
}
