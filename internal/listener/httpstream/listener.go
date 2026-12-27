// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package httpstream serves a mount's stream to classic HTTP listeners:
// a single response whose body is the stream, sent until the listener
// leaves or the stream ends. A listener that asks for ICY metadata gets
// a metadata block after every icy_metaint bytes of the stream.
package httpstream

import (
	"context"
	"errors"
	"fmt"
	"hash/maphash"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/codec/formats"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/netx"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/stream"
)

// maxWrite is the most stream data sent in one write.
const maxWrite = 64 << 10

// Options configures listener connections.
type Options struct {
	// WriteTimeout is how long one write may take before the listener
	// is disconnected.
	WriteTimeout time.Duration
	// SendBuffer is the socket send buffer size in bytes, or 0 to keep
	// the operating system's default.
	SendBuffer int
	// MaxListeners is the most listeners connected at once across every
	// mount this Handler serves.
	MaxListeners int
	// MaxListenersPerAddress is the most listeners one address group
	// may have at once, or 0 for no such limit.
	MaxListenersPerAddress int
}

// Handler serves listeners.
type Handler struct {
	// verifier checks the passwords of listeners that log in.
	verifier *auth.Verifier
	// hooks asks mounts' webhooks about listeners.
	hooks *auth.HookClient
	// counters receives the counts /metrics exposes.
	counters *observe.Counters
	// opts holds the current options, which SetOptions replaces;
	// writeTimeout holds opts.WriteTimeout, which connected listeners
	// read before each write.
	opts         atomic.Pointer[Options]
	writeTimeout atomic.Int64
	log          *slog.Logger

	// listeners counts connected listeners on every mount; it takes no
	// lock.
	listeners atomic.Int64
	// perAddress counts connected listeners by address group.
	perAddress *netx.PerGroup
	// hooksPerAddress counts webhook requests under way by address
	// group, up to maxHooksPerAddress.
	hooksPerAddress *netx.PerGroup
	// hooksPerNetwork counts them by IPv6 /48, up to maxHooksPerNetwork,
	// and refused remembers the webhooks' refusals of listeners without
	// credentials.
	hooksPerNetwork *netx.PerGroup
	refused         refusals
	// active counts the goroutines sending streams.
	active sync.WaitGroup
	// logTurns holds a value for each goroutine that logs how a listener
	// left: see logTurn.
	logTurns chan struct{}
	// hls holds the HLS sessions.
	hls sessions
	// guests remembers who has heard a mount's preroll_file.
	guests guests
	// openFile counts an HLS segment file about to be opened: see
	// LimitFiles.
	openFile func(client netip.Addr) (release func())
	// lastPages holds the Ogg page listeners whose source left end
	// their link with.
	lastPages lastPages
	// noMetadata is the empty ICY metadata block, a single zero byte,
	// shared read-only by every listener.
	noMetadata []byte
}

// NewHandler returns a Handler that checks listener passwords with
// verifier, counts listeners and their bytes in counters, and logs to
// log.
func NewHandler(opts Options, verifier *auth.Verifier, counters *observe.Counters, log *slog.Logger) *Handler {
	h := &Handler{log: log, verifier: verifier, counters: counters, hooks: auth.NewHookClient(), noMetadata: []byte{0}, perAddress: netx.NewPerGroup(opts.MaxListenersPerAddress),
		hooksPerAddress: netx.NewPerGroup(maxHooksPerAddress), hooksPerNetwork: netx.NewPerGroup(maxHooksPerNetwork), logTurns: make(chan struct{}, maxLogTurns)}
	h.guests.seed, h.guests.known = maphash.MakeSeed(), make(map[guestKey]*visits)
	h.openFile = func(netip.Addr) func() { return func() {} }
	h.hls.byID = make(map[string]*session)
	h.hls.refused = make(map[string]refusedSession)
	h.hls.ended = make(map[string]endedSession)
	h.SetOptions(opts)
	return h
}

// LimitFiles has open count each HLS segment file that the Handler opens
// for the client at an address. It returns what uncounts the file once
// it is closed, or nil to refuse it. It must be called before the
// Handler serves requests; without it, there is no limit.
func (h *Handler) LimitFiles(open func(client netip.Addr) (release func())) { h.openFile = open }

// SetOptions replaces the Handler's options. The write timeout applies
// to every listener's next write, the send buffer to listeners that
// connect from now on, and the listener limit to new listeners only:
// listeners already beyond a lower limit stay connected.
func (h *Handler) SetOptions(opts Options) {
	h.writeTimeout.Store(int64(opts.WriteTimeout))
	h.perAddress.SetLimit(opts.MaxListenersPerAddress)
	h.opts.Store(&opts)
}

// wantsMetadata reports whether the request asks for ICY metadata, as
// players do with the header Icy-MetaData: 1.
func wantsMetadata(r *http.Request) bool {
	return strings.TrimSpace(r.Header.Get("Icy-MetaData")) == "1"
}

// IsListenerMethod reports whether method requests a stream.
func IsListenerMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead
}

// Serve handles a GET or HEAD request for m. When the mount's access
// rules refuse the client it answers 401, 403, 429 or 503, and when no
// stream is running on the mount 404. A webhook that admitted the
// listener is told when it leaves, whichever way the request ends. Otherwise it takes over the connection and
// returns, leaving a goroutine of the Handler's own to send the stream
// until the listener leaves, falls behind, the stream ends, or life
// ends. Returning lets net/http release its per-connection state, its
// buffered reader and writer included, which would otherwise be held for
// the stream's whole life. life is the server's lifetime context:
// net/http cancels the request's own context when the connection is
// taken over. Wait waits for the goroutines started here.
func (h *Handler) Serve(life context.Context, w http.ResponseWriter, r *http.Request, m *mount.Mount) {
	get := r.Method == http.MethodGet
	// ctx ends the stream at shutdown and when an administrator
	// disconnects the listener.
	ctx, stop := context.WithCancelCause(life)
	rec := mount.NewListener(r.RemoteAddr, r.UserAgent(), stop)
	g := h.authorize(w, r, m, rec)
	if g == nil {
		stop(nil)
		return
	}
	// end runs once the listener is gone, on every path from here.
	end := func() {
		stop(nil)
		h.leave(life, m, g)
	}
	out := m.Output()
	var (
		reader      *stream.Reader
		contentType string
		running     bool
	)
	if get {
		reader, contentType, running = out.Join(m.Config().BurstSize)
	} else {
		contentType, running = out.ContentType()
	}
	at := placeOf(m, reader)
	if !running {
		end()
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("This mount has no source.\n")) // The client may already be gone; nothing to do.
		return
	}
	if !get {
		// A HEAD request has no record on the mount.
		rec = nil
	} else if !h.admit(w, r, m, rec) {
		end()
		return
	} else {
		h.counters.ListenerConnections.Add(1)
	}
	// A connection that HTTP/1 serves is taken over, so that net/http's
	// per-connection state is freed for the stream's whole life; an
	// HTTP/2 stream cannot be, and is written through the response by
	// this handler instead.
	takeOver := r.ProtoMajor < 2
	var conn net.Conn
	// The header a handler before this one set to announce HTTP/3 goes
	// into the response head written on a connection taken over.
	altSvc := w.Header().Get("Alt-Svc")
	if takeOver {
		c, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			if get {
				h.release(rec)
			}
			end()
			h.log.Error("A listener's connection could not be taken over, so it was closed.",
				observe.ID("SW-LISTENER-SETUP-FAILED"), "mount", m.Path(), "remote", r.RemoteAddr, "error", err)
			return
		}
		conn = c
	}
	remote, agent := r.RemoteAddr, r.UserAgent()
	metaint := 0
	if wantsMetadata(r) {
		metaint = m.Config().IcyMetaint
	}
	var icy *icyState
	if get && metaint > 0 {
		icy = &icyState{interval: metaint, until: metaint, none: h.noMetadata}
	}
	l := &listener{
		timeout:   &h.writeTimeout,
		since:     time.Now(),
		icy:       icy,
		rec:       rec,
		mount:     m,
		reader:    reader,
		log:       h.log,
		sent:      &h.counters.ListenerSentBytes,
		lastPages: &h.lastPages,
	}
	var visitor *guest
	var limit *time.Timer
	if get {
		f, _ := formats.ByContentType(contentType)
		l.format = f.Name
		l.roll, visitor = h.newPreroll(m, reader, remote, agent)
		if d, reason := timeLimit(m, g); d > 0 {
			limit = time.NewTimer(d)
			l.limit, l.limitErr = limit.C, reason
		}
	}
	run := func(conn net.Conn, head []byte) {
		defer h.recoverPanic(m, remote)
		defer end()
		defer visitor.leave()
		if limit != nil {
			defer limit.Stop()
		}
		e := h.stream(ctx, l, conn, head)
		h.logTurn(func() { h.logEnd(l, remote, agent, e) })
	}
	info := m.StreamInfo()
	if !takeOver {
		writeStreamHeader(w, contentType, info, metaint, at)
		run(newResponseConn(w, remoteAddr(remote)), nil)
		return
	}
	head := responseHead(r, contentType, info, metaint, at, altSvc)
	h.active.Go(func() { run(conn, head) })
}

// remoteAddr returns the address remote, as host:port, or nil when it
// is not one.
func remoteAddr(remote string) net.Addr {
	ap, err := netip.ParseAddrPort(remote)
	if err != nil {
		return nil
	}
	return net.TCPAddrFromAddrPort(ap)
}

// Wait blocks until every stream started by Serve has ended. Call it
// once no more requests can reach Serve.
func (h *Handler) Wait() { h.active.Wait() }

// recoverPanic logs a panic in a stream goroutine instead of letting it
// end the process. The stream's own deferred calls have already closed
// its connection and released its listener count.
func (h *Handler) recoverPanic(m *mount.Mount, remote string) {
	v := recover()
	if v == nil {
		return
	}
	h.log.Error("A listener's stream panicked; its connection was closed.",
		observe.ID("SW-HTTP-PANIC"), "mount", m.Path(), "remote", remote,
		"panic", fmt.Sprint(v), "stack", string(debug.Stack()))
}

// ending is how a listener's stream ended.
type ending struct {
	err error
	// cause is why the listener's context had ended by then, or nil when
	// it had not.
	cause    error
	duration time.Duration
}

// stream sends head and then what l plays to conn. Before it returns, it
// closes conn and uncounts the listener, so that neither waits for the
// log line about it.
func (h *Handler) stream(life context.Context, l *listener, conn net.Conn, head []byte) ending {
	if l.rec != nil {
		defer h.release(l.rec)
	}
	l.conn = netx.WriteConn(conn)
	if rc, ok := conn.(*responseConn); ok {
		l.flush, l.resp = rc.flush, rc
	}
	stop := context.AfterFunc(life, func() {
		// Closing unblocks a pending write; a later write deadline
		// cannot undo it.
		_ = conn.Close() // The listener is being dropped; a close error changes nothing.
	})
	defer func() {
		stop()
		_ = conn.Close() // The stream has ended; nothing is left to send.
	}()

	err := l.run(life, h.opts.Load().SendBuffer, head)
	return ending{err: err, cause: context.Cause(life), duration: time.Since(l.since)}
}

// maxLogTurns is how many goroutines may log at once how a listener left.
const maxLogTurns = 8

// logTurn runs log once fewer than maxLogTurns others run. Lines are
// written one at a time, so when thousands of listeners leave together,
// most of their goroutines wait. Waiting here rather than within the
// logger keeps their stacks at 4 KiB: putting a line together doubles
// them.
func (h *Handler) logTurn(log func()) {
	h.logTurns <- struct{}{}
	defer func() { <-h.logTurns }()
	log()
}

// Listeners returns how many listeners are connected across every mount.
func (h *Handler) Listeners() int64 { return h.listeners.Load() }

// admit counts a new listener on m and adds its record rec, or answers
// 503 and reports false if the server or the mount is at its listener
// limit.
func (h *Handler) admit(w http.ResponseWriter, r *http.Request, m *mount.Mount, rec *mount.Listener) bool {
	addr := netx.RemoteAddr(rec.Remote())
	if !h.perAddress.Acquire(addr) {
		h.refuse(w, r, m, "server.max_listeners_per_address", addressLimitReply)
		return false
	}
	if h.listeners.Add(1) > int64(h.opts.Load().MaxListeners) {
		h.listeners.Add(-1)
		h.perAddress.Release(addr)
		h.refuse(w, r, m, "server.max_listeners", "This server has reached its listener limit.\n")
		return false
	}
	if !m.AddListener(rec) {
		h.listeners.Add(-1)
		h.perAddress.Release(addr)
		h.refuse(w, r, m, "mount.max_listeners", "This mount has reached its listener limit.\n")
		return false
	}
	return true
}

// addressLimitReply answers a listener refused for
// server.max_listeners_per_address.
const addressLimitReply = "This server has reached its listener limit for your address.\n"

// release uncounts a listener counted by admit, on whichever mount it
// belongs to now.
func (h *Handler) release(rec *mount.Listener) {
	rec.Leave()
	h.listeners.Add(-1)
	h.perAddress.Release(netx.RemoteAddr(rec.Remote()))
}

// refuse answers a listener turned away by the limit named by key.
func (h *Handler) refuse(w http.ResponseWriter, r *http.Request, m *mount.Mount, key, body string) {
	h.counters.RefuseListener(observe.RefusedLimit)
	h.log.Warn("A listener was refused because a listener limit was reached.",
		observe.ID("SW-LISTENER-LIMIT"), "mount", m.Path(), "remote", r.RemoteAddr, "limit", key)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = w.Write([]byte(body)) // The client may already be gone; nothing to do.
}

// icyRepeats is how many blocks in a row carry the same metadata before
// empty blocks follow. mpv 0.41 drops the first ICY block it receives
// on a connection, whatever it holds, and shows any later one, so one
// block is not enough; two are, and cost one extra block per change
// rather than one every interval.
const icyRepeats = 2

// errHeadOnly ends a HEAD request after the response head.
var errHeadOnly = errors.New("the request was HEAD, so no stream follows the head")

// errStalled reports that a write did not finish within the timeout.
var errStalled = errors.New("the listener accepted no data within the write timeout")

// logEnd logs why l's connection ended.
func (h *Handler) logEnd(l *listener, remote, agent string, e ending) {
	err := e.err
	attrs := []any{"mount", l.mount.Path(), "remote", remote, "user_agent", agent,
		"bytes", l.bytes, "duration", e.duration.Round(time.Millisecond)}
	if l.postroll != "" {
		attrs = append(attrs, "postroll_file", l.postroll)
	}
	switch {
	case errors.Is(err, errHeadOnly):
		h.log.Debug("Answered a HEAD request for a mount.", attrs...)
	case errors.Is(e.cause, mount.ErrKicked):
		h.log.Info("A listener was disconnected by an administrator.", attrs...)
	case errors.Is(err, errTimeLimitEnded):
		h.log.Info("A listener was disconnected because the time the mount's webhook allowed it has passed.", attrs...)
	case errors.Is(err, errListenerDuration):
		h.log.Info("A listener was disconnected because the mount's max_listener_duration has passed.", attrs...)
	case e.cause != nil:
		h.log.Info("A listener was disconnected because Skywave is shutting down.", attrs...)
	case errors.Is(err, stream.ErrEnded):
		h.log.Info("A listener was disconnected because the stream it was playing ended.", attrs...)
	case errors.Is(err, stream.ErrLagged):
		h.log.Warn("A listener fell further behind the stream than the mount keeps, so it was disconnected.",
			append([]any{observe.ID("SW-LISTENER-LAGGED")}, attrs...)...)
	case errors.Is(err, errStalled):
		h.log.Warn("A listener accepted no data within listener_write_timeout, so it was disconnected.",
			append([]any{observe.ID("SW-LISTENER-STALLED"), "timeout", time.Duration(l.timeout.Load())}, attrs...)...)
	default:
		h.log.Info("A listener disconnected.", append(attrs, "reason", err)...)
	}
}

// errMovedToNothing reports that a listener was moved to a mount whose
// stream ended before the listener could switch to it.
var errMovedToNothing = errors.New("the listener was moved to a mount whose stream ended before it could switch to it")

// Probe returns once it has taken the locks that listeners take as they
// connect, leave and fetch HLS playlists, and released them: the HLS
// sessions' lock, that of the listeners who heard a pre-roll, and the
// per-address counts of listeners and webhook requests. Returning shows that nothing holds them.
func (h *Handler) Probe() {
	probeLock(&h.hls.mu)
	probeLock(&h.guests.mu)
	h.perAddress.Probe()
	h.hooksPerAddress.Probe()
	h.hooksPerNetwork.Probe()
	probeLock(&h.refused.mu)
}

// probeLock takes mu and releases it, returning once nothing else holds
// it.
func probeLock(mu *sync.Mutex) {
	mu.Lock()
	defer mu.Unlock()
}
