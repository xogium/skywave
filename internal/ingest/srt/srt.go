// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package srt

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/netip"
	"reflect"
	"sync"
	"time"

	gosrt "github.com/datarhei/gosrt"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/formats"
	"github.com/xogium/skywave/internal/ingest/pump"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/observe"
)

// sniffLimit is how much of a stream Skywave reads to recognize its
// format before it gives up: as much as a framed source may send before
// its first whole frame.
const sniffLimit = pump.NoFramesLimit

// bufferCheck is how often a source's receive buffer is looked at.
const bufferCheck = 500 * time.Millisecond

// Handler accepts SRT sources for mounts.
type Handler struct {
	verifier *auth.Verifier
	mounts   *mount.Registry
	pump     *pump.Pump
	log      *slog.Logger
	// bufferLimit is how many packets a source's receive buffer may
	// hold.
	bufferLimit uint64
	// queueLimit is how many bytes of a source's stream may wait for
	// real time to catch up.
	queueLimit int
}

// NewHandler returns a Handler that finds mounts in mounts, backs off
// addresses that give wrong passphrases through verifier, counts sources
// and their bytes in counters, and tells events when a source connects,
// ends, drifts or is throttled.
func NewHandler(verifier *auth.Verifier, mounts *mount.Registry, counters *observe.Counters, events observe.Emitter, log *slog.Logger) *Handler {
	return &Handler{verifier: verifier, mounts: mounts, pump: pump.New(counters, events), log: log, bufferLimit: uint64(gosrt.DefaultConfig().FC), queueLimit: queueLimit}
}

// Listener is one UDP address that takes SRT sources. Every connection
// it accepts shares its socket, so closing it ends them all; Retire
// instead stops it taking new sources and closes it once the last one
// has ended. When the socket fails, Serve binds the address again.
type Listener struct {
	h       *Handler
	address string
	latency time.Duration
	// bind binds the address again after its socket failed.
	bind func() (gosrt.Listener, error)
	log  *slog.Logger
	// done is closed when Serve returns, and closing when closed is set.
	done, closing chan struct{}

	// mu guards the fields below; it guards no network I/O.
	mu sync.Mutex
	// ln is the socket, another one each time the address is bound
	// again.
	ln      gosrt.Listener
	active  int
	retired bool
	closed  bool
}

// Listen binds address, written as in the configuration, for SRT sources
// with the given receive latency.
func (h *Handler) Listen(address string, latency time.Duration) (*Listener, error) {
	cfg := gosrt.DefaultConfig()
	cfg.ReceiverLatency = latency
	cfg.PeerLatency = latency
	ln, err := gosrt.Listen("srt", address, cfg)
	if err != nil {
		return nil, err
	}
	bind := func() (gosrt.Listener, error) {
		// With port 0, the system chose the port, which must stay.
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		_, port, err := net.SplitHostPort(ln.Addr().String())
		if err != nil {
			return nil, err
		}
		return gosrt.Listen("srt", net.JoinHostPort(host, port), cfg)
	}
	return &Listener{h: h, address: address, latency: latency, bind: bind, ln: ln, log: h.log.With("address", address),
		done: make(chan struct{}), closing: make(chan struct{})}, nil
}

// Address returns the address as the configuration writes it, and Addr
// the address it is bound to.
func (l *Listener) Address() string { return l.address }

// Addr returns the bound address.
func (l *Listener) Addr() net.Addr { return l.socket().Addr() }

// socket returns the socket in use.
func (l *Listener) socket() gosrt.Listener {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.ln
}

// Latency returns the receive latency it was bound with.
func (l *Listener) Latency() time.Duration { return l.latency }

// rebindPause is the least time between two times an address is bound,
// so that a socket that keeps failing does not keep Skywave busy.
const rebindPause = time.Second

// Serve answers connection requests until the listener is closed,
// binding the address again whenever its socket fails: on Windows, one
// UDP packet larger than SRT allows, which anyone can send, ends gosrt's
// socket. That ends the sources that share the socket. Each
// accepted source streams in a function passed to start, which runs it
// on a goroutine of its own and recovers a panic in it; the source ends
// when life ends.
func (l *Listener) Serve(life context.Context, start func(func())) {
	defer close(l.done)
	bound := time.Now()
	for {
		ln := l.socket()
		req, err := ln.Accept2()
		if err == nil {
			l.request(life, req, start)
			continue
		}
		if errors.Is(err, gosrt.ErrListenerClosed) {
			return
		}
		l.log.Error("The socket of an SRT address failed, which disconnects the sources that stream through it; Skywave binds the address again.",
			observe.ID("SW-SRT-LISTEN-FAILED"), "error", err)
		ln.Close()
		if !l.rebind(time.Until(bound.Add(rebindPause))) {
			return
		}
		bound = time.Now()
	}
}

// rebind binds the address again, after pause and then every
// rebindPause until it succeeds, and reports whether it did before the
// listener was closed.
func (l *Listener) rebind(pause time.Duration) bool {
	for failed := false; ; failed, pause = true, rebindPause {
		select {
		case <-l.closing:
			return false
		case <-time.After(pause):
		}
		ln, err := l.bind()
		if err != nil {
			if !failed {
				l.log.Error("An SRT address whose socket failed could not be bound again, so it takes no sources; Skywave tries again every second.",
					observe.ID("SW-SRT-REBIND-FAILED"), "error", err)
			}
			continue
		}
		l.mu.Lock()
		closed := l.closed
		if !closed {
			l.ln = ln
		}
		l.mu.Unlock()
		if closed {
			ln.Close()
			return false
		}
		if failed {
			l.log.Info("An SRT address that could not be bound takes sources again.")
		}
		return true
	}
}

// Retire makes the listener refuse new sources, and closes it once the
// sources it accepted have ended.
func (l *Listener) Retire() {
	l.mu.Lock()
	l.retired = true
	last, ln := l.active == 0 && l.markClosed(), l.ln
	l.mu.Unlock()
	if last {
		ln.Close()
	}
}

// Unretire makes a retired listener take new sources again, and reports
// whether it could: a listener that has closed cannot.
func (l *Listener) Unretire() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return false
	}
	l.retired = false
	return true
}

// Closed reports whether the listener has closed its socket, or is
// closing it.
func (l *Listener) Closed() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.closed
}

// Close closes the listener, ending the sources it accepted, and waits
// for Serve to return.
func (l *Listener) Close() {
	l.mu.Lock()
	l.markClosed()
	ln := l.ln
	l.mu.Unlock()
	// Closing again is harmless; the socket is closed outside l.mu,
	// since it sends a shutdown packet to every connection.
	ln.Close()
	<-l.done
}

// markClosed records that the socket is being closed, and reports
// whether it was open. l.mu is held.
func (l *Listener) markClosed() bool {
	if l.closed {
		return false
	}
	l.closed = true
	close(l.closing)
	return true
}

// request answers one connection request: it accepts it when it names a
// listed mount with an srt_passphrase_file and its stream is encrypted
// with that passphrase, and refuses it otherwise.
func (l *Listener) request(life context.Context, req gosrt.ConnRequest, start func(func())) {
	remote := req.RemoteAddr().String()
	client := addrOf(req.RemoteAddr())
	log := l.log.With("remote", remote)
	// The request counts as a source until it is refused or its stream
	// ends, so that a Retire meanwhile does not close the socket under
	// it.
	l.mu.Lock()
	retired := l.retired
	if !retired {
		l.active++
	}
	l.mu.Unlock()
	if retired {
		req.Reject(gosrt.REJ_CLOSE)
		return
	}
	started := false
	defer func() {
		if !started {
			l.ended()
		}
	}()
	if l.h.verifier.BackedOff(client) > 0 {
		req.Reject(gosrt.REJ_BADSECRET)
		return
	}
	raw := req.StreamId()
	id, err := ParseStreamID(raw)
	if err != nil {
		log.Warn("An SRT source's stream ID could not be used, so it was refused.",
			observe.ID("SW-SRT-STREAMID-INVALID"), "stream_id", LoggedStreamID(raw), "error", err)
		switch {
		case errors.Is(err, errBadMode):
			req.Reject(gosrt.REJX_BAD_MODE)
		case errors.Is(err, errNotStream):
			req.Reject(gosrt.REJX_NOTSUP_MEDIA)
		default:
			req.Reject(gosrt.REJX_BAD_REQUEST)
		}
		return
	}
	log = log.With("mount", id.Path)
	m := l.h.mounts.Lookup(id.Path)
	if m == nil || m.SRTPassphrase() == "" {
		log.Warn("An SRT source named a mount that is not a [[mount]] table with an srt_passphrase_file, so it was refused.",
			observe.ID("SW-SRT-MOUNT-REFUSED"), "stream_id", LoggedStreamID(raw))
		req.Reject(gosrt.REJX_NOTFOUND)
		return
	}
	if !req.IsEncrypted() {
		log.Warn("An SRT source did not encrypt its stream, so it was refused; it must use the passphrase in the mount's srt_passphrase_file.",
			observe.ID("SW-SRT-UNENCRYPTED"))
		req.Reject(gosrt.REJ_UNSECURE)
		return
	}
	if err := req.SetPassphrase(m.SRTPassphrase()); err != nil {
		log.Warn("An SRT source encrypted its stream with a passphrase other than the one in the mount's srt_passphrase_file, so it was refused.",
			observe.ID("SW-SOURCE-AUTH-FAILED"))
		l.h.verifier.Failed(client, auth.Target("srt "+m.Path(), ""), log)
		req.Reject(gosrt.REJ_BADSECRET)
		return
	}
	conn, err := accept(req)
	if err != nil {
		log.Warn("An SRT source's connection could not be set up after its passphrase was accepted.",
			observe.ID("SW-SRT-ACCEPT-FAILED"), "error", err)
		return
	}
	l.h.verifier.Succeeded(client, auth.Target("srt "+m.Path(), ""))
	if id.User != "" {
		log = log.With("user", id.User)
	}
	started = true
	start(func() {
		defer l.ended()
		l.h.stream(life, conn, m, LoggedStreamID(raw), log)
	})
}

// accept accepts req unless its caller announced a packet size that is
// too small, which it refuses.
func accept(req gosrt.ConnRequest) (gosrt.Conn, error) {
	if err := checkPacketSize(req); err != nil {
		req.Reject(gosrt.REJ_ROGUE)
		return nil, err
	}
	return req.Accept()
}

// checkPacketSize returns an error unless the packets that req's caller
// announced can hold SRT's headers and some data. gosrt subtracts the
// headers from that size without checking that they fit, and Accept
// allocates a buffer of the result, which wraps around to 4 GiB; for a
// size a little larger it refuses the caller, yet still returns the
// request. ConnRequest has no method for the size, so it is read from
// gosrt's own request, and a request it cannot be read from is refused.
func checkPacketSize(req gosrt.ConnRequest) error {
	var size reflect.Value
	if v := reflect.Indirect(reflect.ValueOf(req)); v.Kind() == reflect.Struct {
		if cfg := v.FieldByName("config"); cfg.Kind() == reflect.Struct {
			size = cfg.FieldByName("MSS")
		}
	}
	if size.Kind() != reflect.Uint32 {
		return errors.New("the packet size the source announced could not be read from the SRT library")
	}
	if n := size.Uint(); n < gosrt.MIN_MSS_SIZE {
		return fmt.Errorf("the source announced packets of %d bytes, and SRT needs at least %d", n, gosrt.MIN_MSS_SIZE)
	}
	return nil
}

// ended counts a source as gone, and closes a retired listener once it
// has none left.
func (l *Listener) ended() {
	l.mu.Lock()
	l.active--
	last, ln := l.retired && l.active == 0 && l.markClosed(), l.ln
	l.mu.Unlock()
	if last {
		ln.Close()
	}
}

// stream recognizes the format of the source on conn, attaches it to m
// and copies its stream into m until the source ends, falls silent for
// longer than the mount's source_timeout, fills its receive buffer or its
// queue, another source takes the mount over, or life ends. It closes conn.
func (h *Handler) stream(life context.Context, conn gosrt.Conn, m *mount.Mount, streamID string, log *slog.Logger) {
	// ctx ends at shutdown, when another source takes the mount over and
	// when the receive buffer or the queue is full.
	ctx, stop := context.WithCancelCause(life)
	defer stop(nil)
	r := newReader(newQueue(conn, h.queueLimit, func() {
		log.Warn("An SRT source was disconnected because it sends audio faster than real time, which SRT gives no way to slow down, and more audio than Skywave holds was waiting.",
			observe.ID("SW-SRT-UNPACED"), "limit", h.queueLimit)
		stop(errTooFarAhead)
	}))
	defer r.Close() //nolint:errcheck // Closing an SRT connection cannot fail.
	go h.watchBuffer(ctx, conn, stop, log)
	head, contentType, err := sniff(ctx, r, m.Config().SourceTimeout.Std())
	if errors.Is(context.Cause(ctx), errBufferFull) {
		return
	}
	if err != nil {
		log.Warn("An SRT source's stream was not recognized as Ogg, native FLAC, MP3 or AAC (ADTS), so it was refused.",
			observe.ID("SW-SRT-FORMAT-UNKNOWN"), "error", err)
		return
	}
	src, err := m.Attach(contentType, stop)
	switch {
	case errors.Is(err, mount.ErrBusy):
		log.Warn("A source was refused because the mount already has a source and its on_source_conflict is reject.", observe.ID("SW-SOURCE-BUSY"))
		return
	case errors.Is(err, mount.ErrRemoved):
		log.Warn("A source was refused because a reload changed its mount while another source streamed to it or while this source's password was checked: a mount whose [[mount]] table was removed takes no new source, and a source let in by a password its path no longer asks for must connect again.", observe.ID("SW-SOURCE-MOUNT-REMOVED"))
		return
	case errors.Is(err, mount.ErrRelayed):
		log.Warn("A source was refused because the mount has a relay_url, so its stream comes from the relay alone.", observe.ID("SW-SOURCE-RELAY-MOUNT"))
		return
	case err != nil:
		log.Error("A source could not be attached to its mount.", observe.ID("SW-SOURCE-ATTACH-FAILED"), "error", err)
		return
	}
	run := h.pump.Start(ctx, pump.Conn{
		Source: src, ContentType: contentType, Remote: conn.RemoteAddr().String(), Log: log,
		Attrs: []any{"protocol", "srt", "stream_id", streamID},
		Link:  func() mount.Link { return link(conn) },
	})
	defer run.Close()
	guard := pump.NewDeadlineGuard(ctx, r.SetReadDeadline)
	defer guard.Stop()
	run.Finish(run.Copy(io.MultiReader(bytes.NewReader(head), r), guard.Set, nil))
}

// errBufferFull ends a source whose receive buffer is full; watchBuffer
// has logged a warning by then.
var errBufferFull = &pump.Stopped{Reason: "srt_buffer_full", Message: "The source was disconnected because its SRT receive buffer was full."}

// errTooFarAhead ends a source whose queue is full; a warning has been
// logged by then.
var errTooFarAhead = &pump.Stopped{Reason: "unpaced", Message: "The source was disconnected because it sent audio over SRT faster than real time, more than Skywave holds."}

// watchBuffer ends the source on conn through stop once its receive
// buffer holds more than h.bufferLimit packets, until ctx ends. gosrt
// keeps every packet until the time its sender's timestamp gives, and
// sets no limit of its own, so a sender whose timestamps run slower than
// the packets it sends, or lie far ahead, would fill the memory.
func (h *Handler) watchBuffer(ctx context.Context, conn gosrt.Conn, stop context.CancelCauseFunc, log *slog.Logger) {
	tick := time.NewTicker(bufferCheck)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		var s gosrt.Statistics
		conn.Stats(&s)
		if n := s.Instantaneous.PktRecvBuf; n > h.bufferLimit {
			log.Warn("An SRT source was disconnected because its receive buffer was full: it sends packets faster than their timestamps say they are to be played.",
				observe.ID("SW-SRT-BUFFER-FULL"), "packets", n, "limit", h.bufferLimit)
			stop(errBufferFull)
			return
		}
	}
}

// sniff reads the start of the stream from r until formats.Sniff
// recognizes it, each read within timeout, and returns what it read and
// the content type. It gives up after sniffLimit bytes, at the first
// error, or when life ends.
//
// Sniff looks through all it is given, and an SRT connection delivers
// one packet per read, so it is called again only once the data has
// doubled since it was last tried, at the limit, and at an error: the
// work then grows with the data read instead of with its square, and a
// stream is recognized at most as many bytes again after it could have
// been.
func sniff(life context.Context, r *reader, timeout time.Duration) ([]byte, string, error) {
	guard := pump.NewDeadlineGuard(life, r.SetReadDeadline)
	defer guard.Stop()
	buf := make([]byte, 0, sniffLimit)
	tried := 0
	for len(buf) < cap(buf) {
		if err := guard.Set(time.Now().Add(timeout)); err != nil {
			return nil, "", err
		}
		n, err := r.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		if len(buf) >= 2*tried || len(buf) == cap(buf) || err != nil {
			tried = len(buf)
			if contentType, st := formats.Sniff(buf); st == codec.Valid {
				return buf, contentType, nil
			}
		}
		if err != nil {
			return nil, "", fmt.Errorf("the stream ended after %d bytes: %w", len(buf), err)
		}
	}
	return nil, "", fmt.Errorf("the first %d bytes hold no recognizable start", len(buf))
}

// link describes the SRT link of conn from its statistics.
func link(conn gosrt.Conn) mount.Link {
	var s gosrt.Statistics
	conn.Stats(&s)
	// The handshake carries the latency in 16 bits of milliseconds, so
	// the bound never applies to a value the peers agreed on.
	latency := min(s.Instantaneous.MsRecvTsbPdDelay, math.MaxUint16)
	return mount.Link{
		RTT:           time.Duration(s.Instantaneous.MsRTT * float64(time.Millisecond)),
		Latency:       time.Duration(int64(latency)) * time.Millisecond,
		Received:      s.Accumulated.PktRecv,
		Lost:          s.Accumulated.PktRecvLoss,
		Retransmitted: s.Accumulated.PktRecvRetrans,
		Dropped:       s.Accumulated.PktRecvDrop,
	}
}

// addrOf returns the IP address of addr, unmapped, or the zero Addr.
func addrOf(addr net.Addr) netip.Addr {
	ap, err := netip.ParseAddrPort(addr.String())
	if err != nil {
		return netip.Addr{}
	}
	return ap.Addr().Unmap()
}
