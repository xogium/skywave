// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package relay

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/url"
	"os"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xogium/skywave/internal/art"
	"github.com/xogium/skywave/internal/codec/formats"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/ingest/pump"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/netx"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/stream"
)

// Timing of relays.
const (
	// ConnectTimeout bounds connecting to an upstream, the TLS
	// handshake and the response head.
	ConnectTimeout = 10 * time.Second
	// FirstRetry is the wait before the first retry after a failure;
	// each further failure doubles it, up to MaxRetry.
	FirstRetry = time.Second
	// MaxRetry is the longest wait between two attempts.
	MaxRetry = time.Minute
	// FailedAfter is how long a relay goes without a stream before it
	// is reported as failed.
	FailedAfter = 30 * time.Second
	// ConnectBurst is how long after connecting the audio an upstream
	// sends counts as the burst servers send new listeners.
	ConnectBurst = 2 * time.Second
	// loggedFailures is how many failed attempts in a row are each
	// logged before they are logged once per failureLogInterval.
	loggedFailures     = 3
	failureLogInterval = time.Minute
	// maxPasswordBytes bounds a relay_password_file.
	maxPasswordBytes = 4096
	// defaultContentType is used when an upstream declares none, as
	// early Shoutcast servers did for MP3.
	defaultContentType = "audio/mpeg"
	// userAgent is sent to upstreams.
	userAgent = "Skywave"
)

// errNoAudio reports an upstream that answered with a stream and sent
// nothing the mount could play.
var errNoAudio = errors.New("the upstream answered with a stream, which ended before any audio arrived")

// errPanicked ends an attempt that hit a programming error, which is
// logged with its stack.
var errPanicked = errors.New("the relay hit a programming error")

// Mounts finds the mounts relays stream to.
type Mounts interface {
	Lookup(path string) *mount.Mount
}

// Relay is the relay of one mount, as the configuration sets it.
type Relay struct {
	// Mount is the mount's path.
	Mount string
	// URL is the upstream stream's URL, without a password.
	URL *url.URL
	// Password is sent with URL's user name.
	Password string
}

// Plan is the relays of a configuration, checked and ready for Apply.
type Plan struct {
	relays []Relay
}

// Prepare returns the relays of the validated mounts, reading every
// relay_password_file. It returns an error, naming the mount, when a
// file cannot be read.
func Prepare(mounts []config.Mount) (*Plan, error) {
	p := &Plan{}
	for _, m := range mounts {
		if m.RelayURL == "" {
			continue
		}
		u, err := url.Parse(m.RelayURL)
		if err != nil {
			return nil, fmt.Errorf("mount %s has a relay_url that cannot be parsed", m.Path)
		}
		r := Relay{Mount: m.Path, URL: u}
		if m.RelayPasswordFile != "" {
			if r.Password, err = readPassword(m.RelayPasswordFile); err != nil {
				return nil, fmt.Errorf("mount %s has a relay_password_file that cannot be used: %w", m.Path, err)
			}
		}
		p.relays = append(p.relays, r)
	}
	return p, nil
}

// readPassword returns the password in the file at path, without the
// line break that ends it.
func readPassword(path string) (string, error) {
	f, err := os.Open(path) //nolint:gosec // The path comes from the configuration.
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }() // Only read.
	data, err := io.ReadAll(io.LimitReader(f, maxPasswordBytes+1))
	if err != nil {
		return "", fmt.Errorf("could not read %s: %w", path, err)
	}
	if len(data) > maxPasswordBytes {
		return "", fmt.Errorf("%s is larger than %d bytes", path, maxPasswordBytes)
	}
	data = bytes.TrimSuffix(data, []byte("\n"))
	data = bytes.TrimSuffix(data, []byte("\r"))
	if len(data) == 0 {
		return "", fmt.Errorf("%s is empty", path)
	}
	if bytes.ContainsAny(data, "\r\n") {
		return "", fmt.Errorf("%s holds more than one line", path)
	}
	return string(data), nil
}

// Changed says what Apply did to the relays, as lists of mount paths.
type Changed struct {
	Started, Stopped, Restarted []string
}

// Options configures a Manager.
type Options struct {
	Mounts Mounts
	Pump   *pump.Pump
	Events observe.Emitter
	Log    *slog.Logger
	// Dial and TLS, when set, replace the default dialer and TLS
	// configuration, for tests.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
	TLS  *tls.Config
	// Art, when set, stores the cover art that an upstream's metadata
	// names on its own host.
	Art *art.Store
	// retry and failedAfter, when set, replace the backoff schedule
	// and FailedAfter, for tests.
	retry       func(failures int) time.Duration
	failedAfter time.Duration
}

// Manager runs the relays of the configuration, each on its own
// goroutine, reconnecting with backoff for as long as it is configured.
type Manager struct {
	opt     Options
	mu      sync.Mutex
	ctx     context.Context
	runners map[string]*runner
	wg      sync.WaitGroup
}

// NewManager returns a Manager that runs no relays until Start.
func NewManager(opt Options) *Manager {
	if opt.retry == nil {
		opt.retry = backoff
	}
	if opt.failedAfter == 0 {
		opt.failedAfter = FailedAfter
	}
	return &Manager{opt: opt, runners: make(map[string]*runner)}
}

// Start runs the relays of p until ctx ends. Wait returns once they
// have stopped.
func (mg *Manager) Start(ctx context.Context, p *Plan) {
	mg.mu.Lock()
	mg.ctx = ctx
	mg.mu.Unlock()
	mg.Apply(p)
}

// Apply runs the relays of p from now on: a relay no longer configured
// stops, a new one starts, and one whose URL or password changed
// restarts. Before Start it does nothing.
func (mg *Manager) Apply(p *Plan) Changed {
	var done Changed
	mg.mu.Lock()
	defer mg.mu.Unlock()
	if mg.ctx == nil {
		return done
	}
	want := make(map[string]Relay, len(p.relays))
	for _, r := range p.relays {
		want[r.Mount] = r
	}
	for path, rn := range mg.runners {
		if _, ok := want[path]; !ok {
			rn.stop(&pump.Stopped{Reason: "relay_removed", Message: "The relay was stopped because its relay_url was removed from the configuration."})
			delete(mg.runners, path)
			done.Stopped = append(done.Stopped, path)
		}
	}
	for _, r := range p.relays {
		old := mg.runners[r.Mount]
		if old != nil && old.relay.URL.String() == r.URL.String() && old.relay.Password == r.Password {
			continue
		}
		if old != nil {
			old.stop(&pump.Stopped{Reason: "relay_changed", Message: "The relay was restarted because its relay_url or relay_password_file changed."})
			done.Restarted = append(done.Restarted, r.Mount)
		} else {
			done.Started = append(done.Started, r.Mount)
		}
		mg.runners[r.Mount] = mg.start(mg.ctx, r, old)
	}
	return done
}

// Status is the state of one relay.
type Status struct {
	// Failures counts the attempts that failed since the relay started.
	Failures uint64
	// Failed is true from relay_failed until relay_recovered.
	Failed bool
}

// Status returns the state of every running relay, by mount path.
func (mg *Manager) Status() map[string]Status {
	mg.mu.Lock()
	defer mg.mu.Unlock()
	out := make(map[string]Status, len(mg.runners))
	for path, rn := range mg.runners {
		out[path] = Status{Failures: rn.failures.Load(), Failed: rn.failed.Load()}
	}
	return out
}

// Wait returns once every relay has stopped, after Start's context has
// ended.
func (mg *Manager) Wait() { mg.wg.Wait() }

// start starts the runner of r until ctx ends; it first waits for prev,
// if any, to stop.
func (mg *Manager) start(ctx context.Context, r Relay, prev *runner) *runner {
	ctx, cancel := context.WithCancelCause(ctx)
	rn := &runner{opt: &mg.opt, relay: r, cancel: cancel, done: make(chan struct{}),
		log: mg.opt.Log.With("mount", r.Mount, "relay_url", Redacted(r.URL))}
	mg.wg.Go(func() {
		defer close(rn.done)
		if prev != nil {
			<-prev.done
		}
		rn.run(ctx)
	})
	return rn
}

// backoff returns the wait after failures failed attempts in a row:
// FirstRetry doubled for each failure after the first, up to MaxRetry,
// varied by up to a fifth either way so that relays of one upstream do
// not retry in step.
func backoff(failures int) time.Duration {
	d := FirstRetry
	for i := 1; i < failures && d < MaxRetry; i++ {
		d *= 2
	}
	d = min(d, MaxRetry)
	return time.Duration(float64(d) * (0.8 + 0.4*rand.Float64())) //nolint:gosec // Jitter needs no secure randomness.
}

// runner runs one relay.
type runner struct {
	opt    *Options
	relay  Relay
	log    *slog.Logger
	cancel context.CancelCauseFunc
	done   chan struct{}
	// failures and failed are what Status reports.
	failures atomic.Uint64
	failed   atomic.Bool
}

// stop ends the runner, with cause as the reason its stream ended.
func (rn *runner) stop(cause error) { rn.cancel(cause) }

// run connects to the upstream until ctx ends, waiting between attempts
// as backoff says. A stream that lasted MaxRetry or more resets the
// schedule.
func (rn *runner) run(ctx context.Context) {
	failures := 0
	down := time.Now()
	var lastLogged time.Time
	for {
		streamed, err := rn.once(ctx, func() {
			if rn.failed.Load() {
				rn.failed.Store(false)
				rn.log.Info("The relay receives a stream from its upstream again.", "down", time.Since(down).Round(time.Second))
				rn.notify(observe.EventRelayRecovered, "The relay receives a stream from its upstream again.")
			}
		})
		if ctx.Err() != nil {
			return
		}
		if streamed > 0 {
			down = time.Now()
			if streamed >= MaxRetry {
				failures = 0
			}
		}
		failures++
		if err != nil {
			rn.failures.Add(1)
		}
		if err != nil && (failures <= loggedFailures || time.Since(lastLogged) >= failureLogInterval) {
			lastLogged = time.Now()
			var refused *netx.DestinationError
			if errors.As(err, &refused) {
				rn.log.Warn("Skywave refused to connect to an address of this machine or of a private network; server.allow_private_destinations set to true allows it.",
					observe.ID("SW-DESTINATION-REFUSED"), "error", refused, "attempts", failures)
			} else {
				rn.log.Warn("The relay could not receive a stream from its upstream; it will try again.",
					observe.ID("SW-RELAY-CONNECT-FAILED"), "error", err, "attempts", failures)
			}
		}
		if !rn.failed.Load() && time.Since(down) >= rn.opt.failedAfter {
			rn.failed.Store(true)
			rn.log.Error("The relay has received no stream from its upstream for a while; it keeps trying.",
				observe.ID("SW-RELAY-FAILED"), "down", time.Since(down).Round(time.Second))
			rn.notify(observe.EventRelayFailed, "The relay has received no stream from its upstream for a while; it keeps trying.")
		}
		t := time.NewTimer(rn.opt.retry(failures))
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

// notify tells the events about the relay.
func (rn *runner) notify(name, msg string) {
	if rn.opt.Events == nil {
		return
	}
	rn.opt.Events.Emit(observe.Event{Name: name, Mount: rn.relay.Mount, Message: msg,
		Fields: []observe.Field{{Name: "relay_url", Value: Redacted(rn.relay.URL)}}})
}

// once connects to the upstream once and, if it answers with a stream,
// copies it into the mount until it ends, calling playing once the
// mount has the first of its audio. It returns how long the stream ran,
// or 0 if it brought no audio, and why there was none. A stream that
// played and ended is logged by the pump, so its error is nil. A panic is
// logged and ends only this attempt.
func (rn *runner) once(ctx context.Context, playing func()) (_ time.Duration, err error) {
	defer func() {
		if v := recover(); v != nil {
			err = errPanicked
			rn.log.Error("The relay's stream panicked; its connection was closed, and the relay will try again.",
				observe.ID("SW-HTTP-PANIC"), "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
		}
	}()
	m := rn.opt.Mounts.Lookup(rn.relay.Mount)
	if m == nil {
		return 0, errors.New("the mount does not exist")
	}
	u := *rn.relay.URL
	u.User = nil
	resp, err := Open(ctx, Request{
		URL: &u, User: rn.relay.URL.User.Username(), Password: rn.relay.Password, UserAgent: userAgent,
		ICY: true, Timeout: ConnectTimeout, Dial: rn.opt.Dial, TLS: rn.opt.TLS,
	})
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Conn.Close() }() // The stream is over.
	contentType := resp.Head.Header.Get("Content-Type")
	if contentType == "" {
		contentType = defaultContentType
	}
	if !formats.Streamable(contentType) {
		return 0, fmt.Errorf("the upstream's Content-Type %.100q is not an audio, video or Ogg type that listeners may receive", contentType)
	}
	connCtx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	src, err := m.AttachRelay(contentType, stop)
	if err != nil {
		return 0, fmt.Errorf("the relay could not be attached to its mount: %w", err)
	}
	started := time.Now()
	run := rn.opt.Pump.Start(connCtx, pump.Conn{
		Source: src, ContentType: contentType, Remote: resp.Conn.RemoteAddr().String(),
		UserAgent: resp.Head.Header.Get("Server"), Log: rn.log.With("remote", resp.Conn.RemoteAddr().String()),
		Attrs: []any{"protocol", "relay"}, ConnectBurst: ConnectBurst,
		Info: meta.ParseStreamHeaders(resp.Head.Header.Get),
	})
	reported := make(chan struct{})
	go func() {
		defer close(reported)
		<-src.Settled()
		if src.Outcome() != stream.Unpublished {
			playing()
		}
	}()
	defer func() {
		run.Close() // Settles src.
		<-reported
	}()
	body := resp.Body
	// The metadata stops with the stream, so that the pump can still
	// tell why connCtx ended.
	mdCtx, stopMetadata := context.WithCancel(connCtx)
	defer stopMetadata()
	var md *metadata
	if resp.Metaint > 0 {
		md = rn.newMetadata(mdCtx, resp.URL, run.SetMetadata)
		body = newICYReader(body, resp.Metaint, md.block)
	}
	guard := pump.NewDeadlineGuard(connCtx, resp.Conn.SetReadDeadline)
	copyErr := run.Copy(body, guard.Set, nil)
	guard.Stop()
	if md != nil {
		// A block waiting for its art is dropped with the stream.
		stopMetadata()
		md.wait()
	}
	run.Finish(copyErr)
	if src.Outcome() == stream.Unpublished {
		return 0, errNoAudio
	}
	return max(time.Since(started), time.Nanosecond), nil
}
