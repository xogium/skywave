// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"encoding/csv"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

// spread describes how a measurement is distributed, by nearest rank.
type spread struct {
	Count int     `json:"count"`
	P50   float64 `json:"p50"`
	P95   float64 `json:"p95"`
	P99   float64 `json:"p99"`
	Max   float64 `json:"max"`
}

func spreadOf(values []float64) spread {
	if len(values) == 0 {
		return spread{}
	}
	sorted := slices.Sorted(slices.Values(values))
	rank := func(p float64) float64 {
		return sorted[max(0, int(math.Ceil(p*float64(len(sorted))))-1)]
	}
	return spread{Count: len(sorted), P50: rank(0.50), P95: rank(0.95), P99: rank(0.99), Max: sorted[len(sorted)-1]}
}

func mean(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sum := 0.0
	for _, v := range values {
		sum += v
	}
	return sum / float64(len(values))
}

// sessionStats sums up sessions as they end.
type sessionStats struct {
	minRate  float64
	outcomes map[outcome]int
	failed   int
	// stalled counts the sessions with a stall, rated those long enough
	// to have a rate, and slow those of them under minRate.
	stalled, rated, slow int
	listened             time.Duration
	audio                int64
	longestGap           time.Duration
	// Milliseconds. rush holds the first bytes of the sessions that
	// followed a mass disconnect, which firstByte leaves out.
	connect, firstByte, rush []float64
}

func newSessionStats(minRate float64) *sessionStats {
	return &sessionStats{minRate: minRate, outcomes: map[outcome]int{}}
}

func (s *sessionStats) add(r result) {
	s.outcomes[r.outcome]++
	if r.outcome.failed() {
		s.failed++
	}
	if r.stalls > 0 {
		s.stalled++
	}
	if r.rate > 0 {
		s.rated++
		if r.rate < s.minRate {
			s.slow++
		}
	}
	s.listened += r.listened
	s.audio += r.audio
	s.longestGap = max(s.longestGap, r.longestGap)
	if !r.answered {
		return
	}
	if r.rush {
		s.rush = append(s.rush, milliseconds(r.firstByte))
		return
	}
	s.connect = append(s.connect, milliseconds(r.connect))
	s.firstByte = append(s.firstByte, milliseconds(r.firstByte))
}

func milliseconds(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// The phases of a run.
const (
	before = "before" // No listener has connected yet.
	ramp   = "ramp"   // The listeners arrive one after the other.
	steady = "steady"
	after  = "after" // Every listener has left.
)

// sample is the state of the test at one moment. The CPU figures are the
// mean since the sample before, in percent of one core.
type sample struct {
	at        time.Duration
	phase     string
	connected int64
	wanted    int
	started   int64
	audio     int64
	// server is nil without a process to watch, or once it is gone.
	server       *usage
	serverCPU    float64
	generatorCPU float64
	// late is the longest time by which the generator's own timers were
	// late: when it is high, the generator is overloaded, and the times
	// it measures say little about the server.
	late time.Duration
}

// serverSummary is the watched process over the whole run. Memory is in
// MiB, and a count the system does not tell is -1.
type serverSummary struct {
	CPUMean      float64 `json:"cpu_percent_mean"`
	CPUP95       float64 `json:"cpu_percent_p95"`
	MemoryBefore float64 `json:"memory_mib_before"`
	MemoryPeak   float64 `json:"memory_mib_peak"`
	MemoryEnd    float64 `json:"memory_mib_end"`
	ThreadsPeak  int     `json:"threads_peak"`
	ThreadsEnd   int     `json:"threads_end"`
	FilesPeak    int     `json:"files_peak"`
	FilesEnd     int     `json:"files_end"`
	// Missing counts the samples in which the process could not be read.
	Missing int `json:"samples_missing"`
}

// summary is the outcome of a run, written as summary.json.
type summary struct {
	Label         string            `json:"label"`
	URL           string            `json:"url"`
	Started       time.Time         `json:"started"`
	Settings      map[string]string `json:"settings"`
	Interrupted   bool              `json:"interrupted"`
	LoadSeconds   float64           `json:"load_seconds"`
	Sessions      int               `json:"sessions"`
	Outcomes      map[outcome]int   `json:"outcomes"`
	Failed        int               `json:"failed"`
	Stalled       int               `json:"stalled"`
	Rated         int               `json:"rated"`
	Slow          int               `json:"slow"`
	PeakConnected int64             `json:"peak_connected"`
	ListenerHours float64           `json:"listener_hours"`
	LongestGap    float64           `json:"longest_gap_seconds"`
	Connect       spread            `json:"connect_ms"`
	FirstByte     spread            `json:"first_byte_ms"`
	Rush          spread            `json:"first_byte_after_mass_disconnect_ms"`
	Server        *serverSummary    `json:"server,omitempty"`
	GeneratorCPU  float64           `json:"generator_cpu_percent_mean"`
	GeneratorLate spread            `json:"generator_late_ms"`
	Levels        []level           `json:"levels,omitempty"`
}

func (s *summary) addSessions(st *sessionStats) {
	for _, n := range st.outcomes {
		s.Sessions += n
	}
	s.Outcomes, s.Failed = st.outcomes, st.failed
	s.Stalled, s.Rated, s.Slow = st.stalled, st.rated, st.slow
	s.ListenerHours, s.LongestGap = st.listened.Hours(), st.longestGap.Seconds()
	s.Connect, s.FirstByte, s.Rush = spreadOf(st.connect), spreadOf(st.firstByte), spreadOf(st.rush)
}

const mebibyte = 1 << 20

// addSamples sums up the samples. watched says whether there was a
// server process to watch.
func (s *summary) addSamples(samples []sample, watched bool) {
	var serverCPU, generatorCPU, late []float64
	server := serverSummary{MemoryBefore: -1, MemoryEnd: -1, ThreadsPeak: -1, ThreadsEnd: -1, FilesPeak: -1, FilesEnd: -1}
	for _, sm := range samples {
		if sm.phase == steady {
			generatorCPU = append(generatorCPU, sm.generatorCPU)
			late = append(late, milliseconds(sm.late))
		}
		if sm.server == nil {
			server.Missing++
			continue
		}
		if sm.phase == steady {
			serverCPU = append(serverCPU, sm.serverCPU)
		}
		memory := float64(sm.server.memory) / mebibyte
		if sm.phase == before {
			server.MemoryBefore = memory
		}
		server.MemoryPeak = max(server.MemoryPeak, memory)
		server.ThreadsPeak = max(server.ThreadsPeak, sm.server.threads)
		server.FilesPeak = max(server.FilesPeak, sm.server.files)
		server.MemoryEnd, server.ThreadsEnd, server.FilesEnd = memory, sm.server.threads, sm.server.files
	}
	s.GeneratorCPU, s.GeneratorLate = mean(generatorCPU), spreadOf(late)
	if watched {
		server.CPUMean, server.CPUP95 = mean(serverCPU), spreadOf(serverCPU).P95
		s.Server = &server
	}
}

// lateLimit is how late the generator's timers may be, in milliseconds,
// in all but the worst 5 percent of the samples.
const lateLimit = 50

// write prints the summary as plain sentences, one per line.
func (s *summary) write(w io.Writer) error {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line("Results for %s, %s.", s.Label, s.URL)
	if s.Interrupted {
		line("The run was interrupted before its end.")
	}
	line("Load: %s, at most %d listeners connected at once, %.1f listener-hours.",
		time.Duration(s.LoadSeconds*float64(time.Second)).Round(time.Second), s.PeakConnected, s.ListenerHours)
	line("Sessions: %d, of which %d failed.", s.Sessions, s.Failed)
	for _, o := range []outcome{finished, dropped, cut, connectFailed, badAnswer, closedEarly, silent, generatorError} {
		if n := s.Outcomes[o]; n > 0 {
			line("  %s: %d", strings.ReplaceAll(string(o), "_", " "), n)
		}
	}
	line("Sessions with a stall: %d. Longest gap between two reads: %.2f s.", s.Stalled, s.LongestGap)
	line("Sessions long enough to have a rate: %d, of which %d received too little audio.", s.Rated, s.Slow)
	writeSpread(&b, "Time to connect", s.Connect)
	writeSpread(&b, "Time to first byte", s.FirstByte)
	if s.Rush.Count > 0 {
		writeSpread(&b, "Time to first byte after a mass disconnect", s.Rush)
	}
	if p := s.Server; p != nil {
		line("Server CPU: mean %.1f%%, p95 %.1f%% of one core.", p.CPUMean, p.CPUP95)
		line("Server memory: %.1f MiB before the load, %.1f MiB at its peak, %.1f MiB at the end.", p.MemoryBefore, p.MemoryPeak, p.MemoryEnd)
		if p.ThreadsPeak >= 0 {
			line("Server threads: %d at the peak, %d at the end.", p.ThreadsPeak, p.ThreadsEnd)
		}
		if p.FilesPeak >= 0 {
			line("Server open files: %d at the peak, %d at the end.", p.FilesPeak, p.FilesEnd)
		}
		if p.Missing > 0 {
			line("Warning: the server process could not be read in %d samples, so it may have stopped.", p.Missing)
		}
	}
	line("Load generator: CPU mean %.1f%% of one core, timers late by p50 %.1f ms, p95 %.1f ms, at most %.1f ms.",
		s.GeneratorCPU, s.GeneratorLate.P50, s.GeneratorLate.P95, s.GeneratorLate.Max)
	if s.GeneratorLate.P95 > lateLimit {
		line("Warning: the load generator was overloaded, so the times above say little about the server.")
	}
	if n := s.Outcomes[generatorError]; n > 0 {
		line("Warning: the load generator ran out of files or ports %d times, so the load was lower than asked for.", n)
	}
	if len(s.Levels) > 0 {
		writeLevels(&b, s.Levels)
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func writeSpread(b *strings.Builder, name string, s spread) {
	fmt.Fprintf(b, "%s: p50 %.1f ms, p95 %.1f ms, p99 %.1f ms, at most %.1f ms, over %d sessions.\n", name, s.P50, s.P95, s.P99, s.Max, s.Count)
}

var sessionColumns = []string{
	"start_seconds", "listener", "icy", "after_mass_disconnect", "outcome", "connect_ms", "first_byte_ms",
	"listened_seconds", "audio_bytes", "longest_gap_seconds", "stalls", "rate", "detail",
}

func writeSession(w *csv.Writer, r result) error {
	connect, firstByte, rate := "", "", ""
	if r.connect > 0 {
		connect = decimal(milliseconds(r.connect))
	}
	if r.answered {
		firstByte = decimal(milliseconds(r.firstByte))
	}
	if r.rate > 0 {
		rate = strconv.FormatFloat(r.rate, 'f', 4, 64)
	}
	return w.Write([]string{
		decimal(r.start.Seconds()), strconv.Itoa(r.slot), strconv.FormatBool(r.icy), strconv.FormatBool(r.rush), string(r.outcome),
		connect, firstByte, decimal(r.listened.Seconds()), strconv.FormatInt(r.audio, 10),
		decimal(r.longestGap.Seconds()), strconv.Itoa(r.stalls), rate, r.detail,
	})
}

var sampleColumns = []string{
	"seconds", "phase", "connected", "wanted", "sessions_started", "audio_bytes",
	"server_cpu_percent", "server_memory_bytes", "server_threads", "server_files",
	"generator_cpu_percent", "generator_late_ms",
}

func writeSample(w *csv.Writer, s sample) error {
	cpu, memory, threads, files := "", "", "", ""
	if s.server != nil {
		cpu, memory = decimal(s.serverCPU), strconv.FormatInt(s.server.memory, 10)
		threads, files = strconv.Itoa(s.server.threads), strconv.Itoa(s.server.files)
	}
	return w.Write([]string{
		decimal(s.at.Seconds()), s.phase, strconv.FormatInt(s.connected, 10), strconv.Itoa(s.wanted),
		strconv.FormatInt(s.started, 10), strconv.FormatInt(s.audio, 10),
		cpu, memory, threads, files, decimal(s.generatorCPU), decimal(milliseconds(s.late)),
	})
}

func decimal(v float64) string { return strconv.FormatFloat(v, 'f', 3, 64) }
