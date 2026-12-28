// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Listenload plays one stream with many listeners that come and go, and
// measures what they and the server experience. It knows nothing of the
// server but its address, so that it can compare any two servers that
// send a stream over HTTP. It is a tool for development and not part of
// a release; scripts/listenload.sh starts a server and a source for it.
//
// Each listener connects, listens for a random time, leaves, pauses and
// connects again. All of them can also leave and come back at once
// (-drops), as after a network failure, and all leave at once at the end,
// after which the server is watched for a while longer (-after), to see
// whether it lets go of what it used.
//
// With -step, the number of listeners rises level by level instead, until
// a level goes wrong for the listeners or for the load generator itself, or
// -listeners is reached: this finds how many a server can take. Tens of
// thousands of listeners need more than one local address (-from), since
// each has only so many ports: by default about 28000 on Linux and 16000 on
// macOS, less those that listeners who left keep busy for a minute.
//
// It writes three files to the directory of -out: sessions.csv with a
// line for every session, samples.csv with the state of the server and of
// the load generator over time, and summary.json. The exit status is 0
// when the run was completed, whatever the server did; 1 when it could
// not be done; and 2 for an invalid command line.
package main

import (
	"bufio"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	o, err := parseOptions(os.Args[1:], os.Stderr)
	switch {
	case errors.Is(err, flag.ErrHelp):
		return
	case err != nil:
		fmt.Fprintf(os.Stderr, "listenload: %v\n", err)
		os.Exit(2)
	}
	if err := run(ctx, o, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "listenload: %v\n", err)
		os.Exit(1)
	}
}

// options is a valid command line.
type options struct {
	plan     plan
	url      *url.URL
	from     []netip.Addr
	label    string
	out      string
	pid      int
	every    time.Duration
	after    time.Duration
	stall    time.Duration
	bitrate  float64
	minRate  float64
	tolerate float64
	settings map[string]string
}

func parseOptions(args []string, stderr io.Writer) (*options, error) {
	o := &options{settings: map[string]string{}}
	fs := flag.NewFlagSet("listenload", flag.ContinueOnError)
	fs.SetOutput(stderr)
	address := fs.String("url", "", "the stream to play, as an http address")
	fs.StringVar(&o.label, "label", "the server", "the name of the server in the results")
	fs.StringVar(&o.out, "out", "", "the directory for the results, which must not hold any yet")
	fs.IntVar(&o.pid, "pid", 0, "the process ID of the server, to watch what it uses, except on Windows; 0 watches nothing")
	fs.DurationVar(&o.every, "sample", 10*time.Second, "the time between two samples")
	fs.DurationVar(&o.after, "after", time.Minute, "how long to watch the server once every listener has left")
	fs.DurationVar(&o.stall, "stall", 2*time.Second, "how long without data counts as a stall")
	fs.Float64Var(&o.bitrate, "bitrate", 128, "the stream's bit rate in kbit/s")
	fs.Float64Var(&o.minRate, "min-rate", 0.98, "the least share of the bit rate a session must receive")
	fs.Float64Var(&o.tolerate, "tolerate", 0.001, "with -step, the share of a level's listeners that may fail or stall")
	fs.Func("from", "comma-separated local `addresses` to connect from in turn; without it the system chooses", func(v string) error {
		for text := range strings.SplitSeq(v, ",") {
			a, err := netip.ParseAddr(strings.TrimSpace(text))
			if err != nil {
				return err
			}
			o.from = append(o.from, a)
		}
		return nil
	})
	p := &o.plan
	fs.IntVar(&p.listeners, "listeners", 500, "the most listeners at once")
	fs.IntVar(&p.least, "least", 0, "the fewest listeners at once, with -wave")
	fs.DurationVar(&p.wave, "wave", 0, "how long the number of listeners takes to fall to -least and rise again; 0 keeps it at -listeners")
	fs.IntVar(&p.step, "step", 0, "how many listeners each level adds, up to -listeners; 0 for no levels")
	fs.IntVar(&p.first, "first", 0, "the listeners of the first level, with -step; 0 for as many as -step")
	fs.DurationVar(&p.hold, "hold", time.Minute, "how long a level lasts once its listeners have arrived, with -step")
	fs.DurationVar(&p.duration, "duration", 10*time.Minute, "how long the listeners stay in all; with -step, the levels decide")
	fs.DurationVar(&p.ramp, "ramp", 30*time.Second, "the time over which the first listeners arrive, or with -step those of each level")
	fs.DurationVar(&p.median, "median", 20*time.Minute, "the median time a listener stays")
	fs.Float64Var(&p.spread, "spread", 1, "how much that time varies: the sigma of a log-normal distribution")
	fs.DurationVar(&p.pauseMin, "pause-min", time.Second, "the shortest pause of a listener between two sessions")
	fs.DurationVar(&p.pauseMax, "pause-max", 30*time.Second, "the longest pause of a listener between two sessions")
	fs.Float64Var(&p.icyShare, "icy", 0.5, "the share of sessions that ask for ICY metadata")
	fs.Uint64Var(&p.seed, "seed", 1, "the seed of every random choice; the same one gives the same listeners")
	fs.Func("drops", "comma-separated `times` since the start at which every listener leaves and comes back at once", func(v string) error {
		for text := range strings.SplitSeq(v, ",") {
			d, err := time.ParseDuration(strings.TrimSpace(text))
			if err != nil {
				return err
			}
			p.drops = append(p.drops, d)
		}
		return nil
	})
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if fs.NArg() > 0 {
		return nil, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	u, err := url.Parse(*address)
	if err != nil {
		return nil, fmt.Errorf("-url is not a valid address: %w", err)
	}
	o.url = u
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	switch {
	case p.step < 0 || p.first < 0:
		return nil, errors.New("-step and -first must not be negative")
	case p.step == 0 && (given["first"] || given["hold"] || given["tolerate"]):
		return nil, errors.New("-first, -hold and -tolerate have no effect without -step")
	case p.step > 0:
		if given["duration"] || given["wave"] || given["drops"] {
			return nil, errors.New("-duration, -wave and -drops cannot be used with -step")
		}
		if p.first == 0 {
			p.first = p.step
		}
		if p.first > p.listeners {
			return nil, errors.New("-first, or else -step, must not be more than -listeners")
		}
		if p.ramp < 0 || p.hold <= 0 || o.every <= 0 || o.every > p.hold/2 {
			return nil, errors.New("-ramp must not be negative, and -hold must be at least twice -sample")
		}
		p.duration = time.Duration(p.levels()) * p.levelLength()
	}
	fs.VisitAll(func(f *flag.Flag) { o.settings[f.Name] = f.Value.String() })
	// A flag made with Func has no value to show.
	o.settings["drops"], o.settings["from"] = fmt.Sprint(p.drops), fmt.Sprint(o.from)
	return o, o.check()
}

func (o *options) check() error {
	p := &o.plan
	switch {
	case o.url.Scheme != "http" || o.url.Host == "":
		return errors.New("-url must be an address that starts with http://")
	case o.url.User != nil:
		return errors.New("-url must not hold a user name or a password, since the results repeat it")
	case o.out == "":
		return errors.New("-out is required")
	case o.pid < 0:
		return errors.New("-pid must not be negative")
	case p.listeners < 1:
		return errors.New("-listeners must be at least 1")
	case p.wave < 0:
		return errors.New("-wave must not be negative")
	case p.wave == 0 && p.least != 0:
		return errors.New("-least has no effect without -wave")
	case p.least < 0 || p.least > p.listeners:
		return errors.New("-least must be between 0 and -listeners")
	case p.duration <= 0 || o.every <= 0 || p.median <= 0 || o.stall <= 0:
		return errors.New("-duration, -sample, -median and -stall must be positive")
	case p.ramp < 0 || p.ramp >= p.duration:
		return errors.New("-ramp must be shorter than -duration and not negative")
	case o.after < 0 || p.spread < 0:
		return errors.New("-after and -spread must not be negative")
	case p.pauseMin < 0 || p.pauseMax < p.pauseMin:
		return errors.New("-pause-min must not be negative, nor longer than -pause-max")
	case !(p.icyShare >= 0 && p.icyShare <= 1):
		return errors.New("-icy must be between 0 and 1")
	case !(o.bitrate > 0):
		return errors.New("-bitrate must be positive")
	case !(o.minRate >= 0 && o.minRate <= 1):
		return errors.New("-min-rate must be between 0 and 1")
	case !(o.tolerate >= 0 && o.tolerate <= 1):
		return errors.New("-tolerate must be between 0 and 1")
	}
	last := time.Duration(0)
	for _, d := range p.drops {
		if d <= last || d >= p.duration {
			return errors.New("-drops must be in ascending order, after the start and before the end")
		}
		last = d
	}
	return nil
}

// probe plays the stream for a moment, so that a wrong address ends the
// run at once.
func probe(ctx context.Context, t target) error {
	ctx, cancel := context.WithTimeoutCause(ctx, answerTimeout, errLeft)
	defer cancel()
	t.received = func(int64) { cancel() }
	if r := t.play(ctx, false); !r.answered {
		if r.detail == "" {
			r.detail = "no audio arrived"
		}
		return fmt.Errorf("the stream does not play: %s", r.detail)
	}
	return nil
}

// dialer returns a function that connects to host from each of the local
// addresses in turn, or from the one the system chooses without any.
func dialer(host string, from []netip.Addr) func(context.Context) (net.Conn, error) {
	var next atomic.Uint64
	return func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		if len(from) > 0 {
			a := from[(next.Add(1)-1)%uint64(len(from))]
			d.LocalAddr = net.TCPAddrFromAddrPort(netip.AddrPortFrom(a, 0))
		}
		return d.DialContext(ctx, "tcp", host)
	}
}

// results are the files a run writes.
type results struct {
	sessions, samples *table
}

// table is a CSV file.
type table struct {
	file *os.File
	buf  *bufio.Writer
	csv  *csv.Writer
}

func createTable(path string, columns []string) (*table, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644) //nolint:gosec // The user names the directory, and results are no secret.
	if err != nil {
		return nil, fmt.Errorf("the results cannot be written: %w", err)
	}
	t := &table{file: f, buf: bufio.NewWriter(f)}
	t.csv = csv.NewWriter(t.buf)
	return t, t.csv.Write(columns)
}

func (t *table) flush() error {
	t.csv.Flush()
	return errors.Join(t.csv.Error(), t.buf.Flush())
}

func (t *table) close() error { return errors.Join(t.flush(), t.file.Close()) }

func run(ctx context.Context, o *options, stdout, stderr io.Writer) (err error) {
	var connected, audio atomic.Int64
	host := o.url.Host
	if o.url.Port() == "" {
		host = net.JoinHostPort(o.url.Hostname(), "80")
	}
	t := target{
		dial:      dialer(host, o.from),
		host:      o.url.Host,
		path:      o.url.RequestURI(),
		byteRate:  o.bitrate * 1000 / 8,
		stall:     o.stall,
		streaming: func(int64) {},
		received:  func(int64) {},
		meter:     &meter{},
	}

	w := &watcher{pid: o.pid, connected: &connected, audio: &audio}
	if o.pid != 0 {
		if _, err := readUsage(ctx, o.pid); err != nil {
			return err
		}
	}
	for range max(1, len(o.from)) { // Once from each address.
		if err := probe(ctx, t); err != nil {
			return err
		}
	}
	t.meter = &meter{}                                // Without the probes.
	if err := os.MkdirAll(o.out, 0o755); err != nil { //nolint:gosec // Results are no secret.
		return fmt.Errorf("the directory for the results cannot be made: %w", err)
	}
	var files results
	if files.sessions, err = createTable(filepath.Join(o.out, "sessions.csv"), sessionColumns); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, files.sessions.close()) }()
	if files.samples, err = createTable(filepath.Join(o.out, "samples.csv"), sampleColumns); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, files.samples.close()) }()

	t.streaming = func(d int64) { w.peak(connected.Add(d)) }
	t.received = func(n int64) { audio.Add(n) }

	ended := make(chan result, 1024)
	l := &load{plan: o.plan, target: t, results: ended}
	w.started = &l.started

	stats := newSessionStats(o.minRate)
	var writeErr error
	var collecting sync.WaitGroup
	collecting.Go(func() {
		for r := range ended {
			stats.add(r)
			if writeErr == nil {
				writeErr = writeSession(files.sessions.csv, r)
			}
		}
	})

	sum := summary{Label: o.label, URL: o.url.String(), Started: time.Now().UTC().Truncate(time.Second), Settings: o.settings}
	begin := time.Now()
	var samples []sample
	take := func(phase string) error {
		s := w.take(ctx, time.Since(begin), phase)
		if phase == ramp || phase == steady {
			s.wanted = o.plan.wanted(s.at)
		}
		samples = append(samples, s)
		_, _ = fmt.Fprintln(stderr, s.progress()) // The results do not depend on it.
		return errors.Join(writeSample(files.samples.csv, s), files.samples.flush())
	}
	watchCtx, stopWatching := context.WithCancel(ctx)
	defer stopWatching()
	go w.watchTimers(watchCtx)
	if err := take(before); err != nil {
		return err
	}

	loadCtx, stopLoad := context.WithCancelCause(ctx)
	defer stopLoad(nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		l.run(loadCtx)
	}()
	ls := levels{plan: &o.plan, limits: limits{o.tolerate, o.minRate}, byteRate: t.byteRate, meter: t.meter}
	// The turns of a level: its listeners have arrived, and it is over.
	var turn <-chan time.Time
	arrived := false
	if o.plan.step > 0 {
		turn = time.After(o.plan.ramp)
	}
	tick := time.NewTicker(o.every)
	defer tick.Stop()
	var sampleErr error
	for running := true; running; {
		select {
		case <-tick.C:
			phase := steady
			// A sample covers the time since the one before.
			if at := time.Since(begin); o.plan.arriving(at-o.every, at) {
				phase = ramp
			}
			sampleErr = errors.Join(sampleErr, take(phase))
		case <-turn:
			if arrived = !arrived; arrived {
				ls.held()
				// A little early, so that the level is measured before
				// the next one's listeners arrive or the run ends.
				end := time.Duration(len(ls.done)+1)*o.plan.levelLength() - levelMargin(o.plan.hold)
				turn = time.After(end - time.Since(begin))
				continue
			}
			lv := ls.end(connected.Load(), samples, o.pid != 0)
			_, _ = fmt.Fprintf(stderr, "Level %d of %d, %s\n", len(ls.done), o.plan.levels(), lv) // The results do not depend on it.
			if turn = nil; !lv.passed() {
				stopLoad(errOver)
			} else if len(ls.done) < o.plan.levels() {
				next := time.Duration(len(ls.done))*o.plan.levelLength() + o.plan.ramp
				turn = time.After(next - time.Since(begin))
			}
		case <-done:
			running = false
		}
	}
	sum.LoadSeconds = time.Since(begin).Seconds()
	close(ended)
	collecting.Wait()
	sum.Interrupted = ctx.Err() != nil

	for end := time.Now().Add(o.after); ctx.Err() == nil && time.Now().Before(end); {
		select {
		case <-tick.C:
			sampleErr = errors.Join(sampleErr, take(after))
		case <-ctx.Done():
			sum.Interrupted = true
		}
	}

	sum.PeakConnected = w.most.Load()
	sum.Levels = ls.done
	sum.addSessions(stats)
	sum.addSamples(samples, o.pid != 0)
	text, err := json.MarshalIndent(sum, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(o.out, "summary.json"), append(text, '\n'), 0o644); err != nil { //nolint:gosec // Results are no secret.
		return err
	}
	return errors.Join(sampleErr, writeErr, sum.write(stdout))
}

// levelMargin is how long before its end a level is measured.
func levelMargin(hold time.Duration) time.Duration { return min(hold/20, 500*time.Millisecond) }

// watcher takes samples of the server and of the load generator.
type watcher struct {
	pid              int
	connected, audio *atomic.Int64
	started          *atomic.Int64
	most             atomic.Int64 // The most listeners connected at once.
	late             atomic.Int64 // Nanoseconds, since the last sample.

	last           time.Time
	server, itself *usage
}

func (w *watcher) peak(n int64) {
	for {
		most := w.most.Load()
		if n <= most || w.most.CompareAndSwap(most, n) {
			return
		}
	}
}

// watchTimers measures how late a timer of 10 ms fires, until ctx ends.
func (w *watcher) watchTimers(ctx context.Context) {
	const step = 10 * time.Millisecond
	for {
		begin := time.Now()
		if !sleep(ctx, step) {
			return
		}
		late := int64(time.Since(begin) - step)
		for {
			most := w.late.Load()
			if late <= most || w.late.CompareAndSwap(most, late) {
				break
			}
		}
	}
}

func (w *watcher) take(ctx context.Context, at time.Duration, phase string) sample {
	now := time.Now()
	wall := now.Sub(w.last)
	w.last = now
	s := sample{
		at: at, phase: phase, connected: w.connected.Load(), started: w.started.Load(),
		audio: w.audio.Load(), late: time.Duration(w.late.Swap(0)),
	}
	read := func(pid int, previous **usage) float64 {
		u, err := readUsage(ctx, pid)
		if err != nil {
			*previous = nil
			return 0
		}
		cpu := 0.0
		if *previous != nil {
			cpu = 100 * float64(u.cpu-(*previous).cpu) / float64(wall)
		}
		*previous = &u
		return cpu
	}
	s.generatorCPU = read(os.Getpid(), &w.itself)
	if w.pid != 0 {
		s.serverCPU = read(w.pid, &w.server)
		s.server = w.server
	}
	return s
}

func (s *sample) progress() string {
	text := fmt.Sprintf("%s, %s: %d listeners connected, %d sessions begun", s.at.Round(time.Second), s.phase, s.connected, s.started)
	if s.server != nil {
		text += fmt.Sprintf(", server at %.1f%% CPU and %.1f MiB", s.serverCPU, float64(s.server.memory)/mebibyte)
	}
	return text
}
