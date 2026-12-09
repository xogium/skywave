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
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/codec/formats"
	"github.com/xogium/skywave/internal/codec/ogg"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/meta"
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
	// active counts the goroutines sending streams.
	active sync.WaitGroup
	// hls holds the HLS sessions.
	hls sessions
	// noMetadata is the empty ICY metadata block, a single zero byte,
	// shared read-only by every listener.
	noMetadata []byte
}

// NewHandler returns a Handler that checks listener passwords with
// verifier, counts listeners and their bytes in counters, and logs to
// log.
func NewHandler(opts Options, verifier *auth.Verifier, counters *observe.Counters, log *slog.Logger) *Handler {
	h := &Handler{log: log, verifier: verifier, counters: counters, hooks: auth.NewHookClient(), noMetadata: []byte{0}, perAddress: netx.NewPerGroup(opts.MaxListenersPerAddress)}
	h.hls.byID = make(map[string]*session)
	h.hls.kicked = make(map[string]time.Time)
	h.hls.ended = make(map[string]endedSession)
	h.SetOptions(opts)
	return h
}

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
	// ctx ends the stream at shutdown, when an administrator disconnects
	// the listener, or when its time limit passes.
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
	if !running {
		end()
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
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
	var limit *time.Timer
	if g.limit > 0 {
		limit = time.AfterFunc(g.limit, func() { stop(errTimeLimitEnded) })
	}
	run := func(conn net.Conn, head []byte) {
		defer h.recoverPanic(m, remote)
		defer end()
		if limit != nil {
			defer limit.Stop()
		}
		if get {
			defer h.release(rec)
		}
		h.stream(ctx, m, conn, remote, agent, head, reader, icy, rec)
	}
	info := out.StreamInfo().Override(configuredInfo(m.Config()))
	if !takeOver {
		writeStreamHeader(w, contentType, info, metaint)
		run(newResponseConn(w, remoteAddr(remote)), nil)
		return
	}
	head := responseHead(r, contentType, info, metaint)
	h.active.Go(func() { run(conn, head) })
}

// configuredInfo returns the stream information that cfg sets in place
// of what the mount's source declares.
func configuredInfo(cfg config.Mount) meta.StreamInfo {
	info := meta.StreamInfo{
		Name: cfg.StreamName, Description: cfg.StreamDescription, Genre: cfg.StreamGenre, URL: cfg.StreamURL,
		Bitrate: cfg.StreamBitrate,
	}
	switch cfg.StreamPublic {
	case config.PublicYes:
		info.Public = "1"
	case config.PublicNo:
		info.Public = "0"
	}
	return info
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

// stream sends head and then the stream from reader, or only head when
// reader is nil, to conn, with ICY metadata when icy is not nil, and logs
// how the listener's connection ended.
func (h *Handler) stream(life context.Context, m *mount.Mount, conn net.Conn, remote, agent string, head []byte, reader *stream.Reader, icy *icyState, rec *mount.Listener) {
	l := &listener{
		conn:    netx.WriteConn(conn),
		timeout: &h.writeTimeout,
		since:   time.Now(),
		icy:     icy,
		rec:     rec,
		mount:   m,
		log:     h.log,
		sent:    &h.counters.ListenerSentBytes,
	}
	if rc, ok := conn.(*responseConn); ok {
		l.flush = rc.flush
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

	err := l.run(life, h.opts.Load().SendBuffer, head, reader)
	h.logEnd(life, l.mount, remote, agent, l, err)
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
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = w.Write([]byte(body)) // The client may already be gone; nothing to do.
}

// listener is one connected listener. It is used by one goroutine.
type listener struct {
	// sent counts the bytes written to every listener.
	sent *observe.Counter
	conn net.Conn
	// timeout holds the write timeout in nanoseconds, the Handler's,
	// read before each write.
	timeout *atomic.Int64
	since   time.Time
	bytes   int64
	// rec is the listener's record on its mount, or nil for a HEAD
	// request.
	rec *mount.Listener
	// mount is the mount whose stream the listener receives, which a
	// move changes.
	mount *mount.Mount
	// last is the last stream data the listener was sent, shared with
	// the ring and not copied; a move to another Ogg stream ends the
	// link it belongs to.
	last []byte
	log  *slog.Logger

	// vec holds the slices of the next write. It is reused, and
	// cleared after every write so that sent chunks can be freed.
	vec [][]byte
	// bufs is the net.Buffers that vec is written through; keeping it
	// in the listener avoids an allocation per write.
	bufs net.Buffers
	// flush, when set, sends what a write put in a response that is not
	// written to its connection directly.
	flush func() error

	// icy interleaves ICY metadata, or is nil when the listener did not
	// ask for it. spare is the slice list the stream and its metadata
	// blocks are put together in; it and vec swap after every read.
	icy   *icyState
	spare [][]byte
}

// icyState tracks where a listener is between two ICY metadata blocks.
type icyState struct {
	// title is the metadata of the data being spliced, as the reader
	// reported it, or nil while that data has none.
	title *meta.Block
	// interval is the number of stream bytes between two blocks, and
	// until the number left before the next.
	interval int
	until    int
	// none is the shared empty block.
	none []byte
	// shown is the metadata the last blocks carried, and sent how many
	// blocks in a row have carried it.
	shown *meta.Block
	sent  int
}

// icyRepeats is how many blocks in a row carry the same metadata before
// empty blocks follow. mpv 0.41 drops the first ICY block it receives
// on a connection, whatever it holds, and shows any later one, so one
// block is not enough; two are, and cost one extra block per change
// rather than one every interval.
const icyRepeats = 2

// splice appends the stream slices in data to dst, with a metadata block
// after every interval bytes of stream. A slice that crosses a block's
// position is sent as two subslices of the same shared data; nothing is
// copied.
func (s *icyState) splice(dst, data [][]byte) [][]byte {
	for _, d := range data {
		for len(d) >= s.until {
			dst = append(dst, d[:s.until], s.block())
			d = d[s.until:]
			s.until = s.interval
		}
		if len(d) > 0 {
			dst = append(dst, d)
			s.until -= len(d)
		}
	}
	return dst
}

// block returns the metadata block to send now: the block of the data
// just before it, so that a listener behind the newest data receives the
// metadata of the audio it is receiving. Metadata is sent in icyRepeats
// blocks in a row once the listener joins or the metadata changes, and
// the empty block is sent after that and while the data has none.
func (s *icyState) block() []byte {
	b := s.title
	if b == nil {
		s.shown = nil
		return s.none
	}
	if !b.Equal(s.shown) {
		s.shown, s.sent = b, 0
	}
	if s.sent >= icyRepeats {
		return s.none
	}
	s.sent++
	return b.Bytes()
}

// errHeadOnly ends a HEAD request after the response head.
var errHeadOnly = errors.New("the request was HEAD, so no stream follows the head")

// errStalled reports that a write did not finish within the timeout.
var errStalled = errors.New("the listener accepted no data within the write timeout")

// run sends head and then the stream from reader, or only head when
// reader is nil.
func (l *listener) run(life context.Context, sendBuffer int, head []byte, reader *stream.Reader) error {
	if sendBuffer > 0 {
		if tc := netx.SocketConn(l.conn); tc != nil {
			if err := tc.SetWriteBuffer(sendBuffer); err != nil {
				return fmt.Errorf("could not set the socket send buffer: %w", err)
			}
		}
	}
	l.vec = append(l.vec[:0], head)
	if reader == nil {
		if err := l.write(); err != nil {
			return err
		}
		return errHeadOnly
	}
	var moved <-chan struct{}
	if l.rec != nil {
		moved = l.rec.Moved()
	}
	// end is data that must precede the next stream data after a move,
	// such as the page ending an Ogg link.
	var end []byte
	switchMount := func() error {
		next, e, err := l.move()
		if next != nil {
			reader, end = next, e
		}
		return err
	}
	for {
		select {
		case <-moved:
			if err := switchMount(); err != nil {
				return err
			}
		default:
		}
		before := len(l.vec)
		if len(end) > 0 {
			l.vec = append(l.vec, end)
			end = nil
		}
		wait := reader.Wait()
		var readErr error
		l.vec, readErr = reader.Read(l.vec, maxWrite)
		gotData := len(l.vec) > before
		if gotData {
			l.last = l.vec[len(l.vec)-1]
		}
		if gotData && l.icy != nil {
			l.icy.title = reader.Metadata()
			l.spare = l.icy.splice(append(l.spare[:0], l.vec[:before]...), l.vec[before:])
			clear(l.vec)
			l.vec, l.spare = l.spare, l.vec[:0]
		}
		if len(l.vec) > 0 {
			if err := l.write(); err != nil {
				return err
			}
		}
		if readErr != nil {
			return readErr
		}
		if !gotData {
			select {
			case <-wait:
			case <-moved:
				if err := switchMount(); err != nil {
					return err
				}
			case <-life.Done():
				return life.Err()
			}
		}
	}
}

// write sends every slice in vec with one vectored write, then empties
// vec. The slices are shared ring data and are not copied.
func (l *listener) write() error {
	if err := l.conn.SetWriteDeadline(time.Now().Add(time.Duration(l.timeout.Load()))); err != nil {
		return fmt.Errorf("could not set a write deadline: %w", err)
	}
	l.bufs = l.vec
	n, err := l.bufs.WriteTo(l.conn)
	if err == nil && l.flush != nil {
		err = l.flush()
	}
	l.bytes += n
	var hint uint64
	if l.rec != nil {
		l.rec.AddSent(n)
		hint = l.rec.ID()
	}
	l.sent.Add(hint, uint64(n)) //nolint:gosec // WriteTo never returns a negative count.
	clear(l.vec)
	l.vec = l.vec[:0]
	l.bufs = nil
	if err != nil && isTimeout(err) {
		return errStalled
	}
	return err
}

// isTimeout reports whether err is a deadline expiry. It is a separate
// function because the error target escapes to the heap; inlined into
// write, it would cost an allocation on every successful write.
func isTimeout(err error) bool {
	var netErr net.Error
	return errors.Is(err, os.ErrDeadlineExceeded) || errors.As(err, &netErr) && netErr.Timeout()
}

// logEnd logs why a listener connection ended.
func (h *Handler) logEnd(life context.Context, m *mount.Mount, remote, agent string, l *listener, err error) {
	attrs := []any{"mount", m.Path(), "remote", remote, "user_agent", agent,
		"bytes", l.bytes, "duration", time.Since(l.since).Round(time.Millisecond)}
	switch {
	case errors.Is(err, errHeadOnly):
		h.log.Debug("Answered a HEAD request for a mount.", attrs...)
	case errors.Is(context.Cause(life), mount.ErrKicked):
		h.log.Info("A listener was disconnected by an administrator.", attrs...)
	case errors.Is(context.Cause(life), errTimeLimitEnded):
		h.log.Info("A listener was disconnected because the time the mount's webhook allowed it has passed.", attrs...)
	case life.Err() != nil:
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

// responseHead returns the response head for a stream of contentType
// that info describes, announcing ICY metadata every metaint bytes
// unless metaint is 0.
func responseHead(r *http.Request, contentType string, info meta.StreamInfo, metaint int) []byte {
	proto := "HTTP/1.0"
	if r.ProtoAtLeast(1, 1) {
		proto = "HTTP/1.1"
	}
	b := make([]byte, 0, 768)
	b = append(b, proto...)
	b = append(b, " 200 OK\r\n"...)
	for _, f := range streamHeaders(contentType, info, metaint) {
		b = append(b, f.name...)
		b = append(b, ": "...)
		b = append(b, f.value...)
		b = append(b, "\r\n"...)
	}
	now := time.Now().UTC()
	b = append(b, "Connection: close\r\nDate: "...)
	b = now.AppendFormat(b, http.TimeFormat)
	b = append(b, "\r\nExpires: "...)
	b = now.AppendFormat(b, http.TimeFormat)
	b = append(b, "\r\n\r\n"...)
	return b
}

// validHeaderValue reports whether v can be written into a header line
// as it is: no control characters, which could end the line early.
func validHeaderValue(v string) bool {
	for i := range len(v) {
		if c := v[i]; c < ' ' && c != '\t' || c == 0x7f {
			return false
		}
	}
	return true
}

// errMovedToNothing reports that a listener was moved to a mount whose
// stream ended before the listener could switch to it.
var errMovedToNothing = errors.New("the listener was moved to a mount whose stream ended before it could switch to it")

// move switches the listener to the mount its record was moved to, if
// any. It returns a reader of that mount's stream, starting at its next
// chunk a listener may start at, and the data to send before it: for an
// Ogg stream, the page that ends the link the listener was receiving, so
// that the new stream's header pages start a new link of the chain. A
// native FLAC listener already has the STREAMINFO, which a move requires
// to match, so the new reader omits it.
func (l *listener) move() (*stream.Reader, []byte, error) {
	dest := l.rec.TakeMove()
	if dest == nil {
		return nil, nil, nil
	}
	from := l.mount
	l.mount = dest
	rd, contentType, ok := dest.Output().Join(0)
	if !ok {
		return nil, nil, errMovedToNothing
	}
	var end []byte
	switch f, _ := formats.ByContentType(contentType); f.Name {
	case "flac":
		rd.OmitSetup()
	case "ogg":
		end = ogg.EndAfter(l.last)
	}
	l.log.Info("A listener was moved to another mount.", "mount", from.Path(), "destination", dest.Path(), "remote", l.rec.Remote(), "listener", l.rec.ID())
	return rd, end, nil
}
