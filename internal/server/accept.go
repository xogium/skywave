// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/h3"
	"github.com/xogium/skywave/internal/netx"
	"github.com/xogium/skywave/internal/observe"
)

// Skywave accepts connections on its sockets itself and hands each to
// the HTTP server of the current generation through a connQueue, rather
// than letting net/http own the sockets. A socket can then be closed on
// its own, and a new generation can take the connections accepted from
// then on while the previous one keeps serving those it has.

// generation is an HTTP server and the queue it takes connections from.
type generation struct {
	srv   *http.Server
	queue *connQueue
	// h3 serves the QUIC connections given to the generation, with
	// srv's handler and settings.
	h3 *h3.Server
	// conns counts the connections the server holds, and stopped is set
	// once its Serve has returned, so that it takes no new ones.
	conns   atomic.Int64
	stopped atomic.Bool
}

// connQueue is a net.Listener whose connections come from Skywave's
// accept loops instead of a socket.
type connQueue struct {
	conns     chan net.Conn
	closed    chan struct{}
	closeOnce sync.Once
	addr      net.Addr
}

// newConnQueue returns an empty queue reporting addr as its address.
func newConnQueue(addr net.Addr) *connQueue {
	return &connQueue{conns: make(chan net.Conn), closed: make(chan struct{}), addr: addr}
}

// Accept returns the next connection handed to the queue, or
// net.ErrClosed once the queue is closed.
func (q *connQueue) Accept() (net.Conn, error) {
	select {
	case c := <-q.conns:
		return c, nil
	case <-q.closed:
		return nil, net.ErrClosed
	}
}

// Close stops the queue; connections already accepted from it are not
// affected.
func (q *connQueue) Close() error {
	q.closeOnce.Do(func() { close(q.closed) })
	return nil
}

// Addr returns the address given to newConnQueue.
func (q *connQueue) Addr() net.Addr { return q.addr }

// offer hands c to the queue's server, and reports false when the queue
// is closed before the server takes it.
func (q *connQueue) offer(c net.Conn) bool {
	select {
	case q.conns <- c:
		return true
	case <-q.closed:
		return false
	}
}

// socket is one bound address from server.listen or a
// [[server.listener]] table.
type socket struct {
	// address is the address as written in the configuration.
	address string
	ln      net.Listener
	// mode is how the socket's new connections are served; a reload
	// replaces it whole, so that a connection never gets part of the
	// old settings and part of the new.
	mode atomic.Pointer[socketMode]
	// done is closed when the socket's accept loop has ended and every
	// connection it accepted has been handed on or closed.
	done chan struct{}

	// mu guards pending, the connections whose PROXY header or TLS
	// handshake is still being read, and closing, set once the accept
	// loop has ended.
	mu      sync.Mutex
	pending map[net.Conn]struct{}
	closing bool
	reading sync.WaitGroup

	// busySince is when the accept loop took the connection it is
	// handing on, in Unix nanoseconds, or 0 while it waits for one.
	busySince atomic.Int64
}

// stuckFor returns how long the accept loop has been handing one
// connection on at now, or 0 when it is waiting for one.
func (sk *socket) stuckFor(now time.Time) time.Duration {
	since := sk.busySince.Load()
	if since == 0 {
		return 0
	}
	return now.Sub(time.Unix(0, since))
}

// acceptor is what every accept loop shares.
type acceptor struct {
	// current returns the queue of the newest generation.
	current func() *connQueue
	log     *slog.Logger
	// ctx ends when the server stops; it ends TLS handshakes still
	// under way.
	ctx context.Context
	// counters counts the failed TLS handshakes.
	counters *observe.Counters
	// proxyFrom holds the prefixes of server.proxy_protocol_from.
	proxyFrom atomic.Pointer[[]netip.Prefix]
	// headerTimeout is server.read_header_timeout, which also bounds
	// the PROXY header and the TLS handshake, each, in nanoseconds.
	headerTimeout atomic.Int64
	// tls is the configuration of TLS connections, and tlsHTTP2 that
	// of TLS connections that also offer HTTP/2; their certificates
	// come from the server's netx.Certs.
	tls, tlsHTTP2 *tls.Config
	// limits caps the open connections.
	limits *connLimits
	// maxHeaderBytes is server.max_header_bytes, which also bounds a
	// Shoutcast source's login and header lines.
	maxHeaderBytes atomic.Int64
	// shoutcast serves a connection to an address whose shoutcast_mount
	// is mountPath, in place of the HTTP server.
	shoutcast func(c net.Conn, mountPath, address string)
}

// socketMode is how a socket's connections are served.
type socketMode struct {
	// proxy is set when the connections must start with a PROXY header,
	// tls when they are TLS connections, and http2 when those offer
	// HTTP/2.
	proxy, tls, http2 bool
	// shoutcast, when set, is the shoutcast_mount of an address that
	// takes Shoutcast sources instead of HTTP.
	shoutcast string
}

// setMode makes the socket serve its new connections as ep says, and
// returns the mode it replaces, the zero mode for a new socket.
func (sk *socket) setMode(ep config.Endpoint) socketMode {
	old := sk.mode.Swap(&socketMode{proxy: ep.ProxyProtocol, tls: ep.TLS, http2: ep.HTTP2, shoutcast: ep.ShoutcastMount})
	if old == nil {
		return socketMode{}
	}
	return *old
}

// tlsConfig returns the TLS configuration of a connection served in
// mode m, or nil for a plain connection.
func (m socketMode) tlsConfig(a *acceptor) *tls.Config {
	switch {
	case !m.tls:
		return nil
	case m.http2:
		return a.tlsHTTP2
	default:
		return a.tls
	}
}

// Delays between retries after an accept error, such as running out of
// file descriptors, and how often a run of errors is logged.
const (
	minAcceptDelay = 5 * time.Millisecond
	maxAcceptDelay = time.Second
	acceptLogEvery = time.Minute
)

// accept runs the socket's accept loop until the socket is closed,
// handing each connection to the newest generation's queue, after its
// PROXY header when the socket expects one. Any other error, temporary
// or not, is retried after a growing delay, so that a condition of the
// moment, such as running out of file descriptors or kernel memory,
// never stops the server. A run of errors is logged when it starts, at
// most once a minute while it lasts, and when it ends.
func (sk *socket) accept(a *acceptor) {
	defer close(sk.done)
	defer sk.closePending()
	var (
		delay    time.Duration
		failures int
		logged   time.Time
	)
	for {
		sk.busySince.Store(0)
		c, err := sk.ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			failures++
			a.limits.counters.AcceptErrors.Add(1)
			delay = min(max(delay*2, minAcceptDelay), maxAcceptDelay)
			if now := time.Now(); now.Sub(logged) >= acceptLogEvery {
				logged = now
				a.log.Error("Skywave could not accept a connection on a listening address, and keeps retrying.",
					observe.ID("SW-ACCEPT-FAILED"), "address", sk.address, "failures", failures, "error", err)
			}
			a.pause(delay)
			continue
		}
		if failures > 0 {
			a.log.Info("Skywave accepts connections on the listening address again.",
				observe.ID("SW-ACCEPT-RECOVERED"), "address", sk.address, "failures", failures)
			failures, logged = 0, time.Time{}
		}
		delay = 0
		sk.busySince.Store(time.Now().UnixNano())
		cc := a.limits.admit(c, sk.address)
		if cc == nil {
			continue
		}
		mode := *sk.mode.Load()
		conf := mode.tlsConfig(a)
		proxy := mode.proxy
		if !proxy && !a.limits.countAddress(cc, c.RemoteAddr(), sk.address) {
			_ = cc.Close() // Refused; the reason is logged.
			continue
		}
		if !proxy && conf == nil {
			a.dispatch(cc, mode.shoutcast, sk.address)
			continue
		}
		sk.prepare(a, cc, proxy, conf, mode.shoutcast)
	}
}

// pause waits d, or until the server stops, whose sockets are then
// closed.
func (a *acceptor) pause(d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-a.ctx.Done():
	}
}

// dispatch serves c as a Shoutcast source when shoutcastMount is set,
// and otherwise hands it to the HTTP server.
func (a *acceptor) dispatch(c net.Conn, shoutcastMount, address string) {
	if shoutcastMount != "" {
		a.shoutcast(c, shoutcastMount, address)
		return
	}
	a.hand(c)
}

// hand offers c to the newest generation's queue, and closes it when
// the server is shutting down.
func (a *acceptor) hand(c net.Conn) {
	for {
		q := a.current()
		if q.offer(c) {
			return
		}
		if a.current() == q {
			// No generation took the queue's place: the server is
			// shutting down.
			_ = c.Close() // Never served; nothing to report.
			return
		}
		// The generation was replaced meanwhile; offer the connection
		// to the new one.
	}
}

// prepare reads c's PROXY header when proxy is set, after checking that
// c comes from an allowed proxy, and completes its TLS handshake with
// conf when conf is not nil, each within server.read_header_timeout, on
// a goroutine of its own so that a slow client does not hold up the
// accept loop; then it hands the connection on, to the Shoutcast
// handler when shoutcastMount is set. Doing the handshake
// here, rather than in the HTTP server, lets Skywave log and count a
// failed one itself.
func (sk *socket) prepare(a *acceptor, c *netx.CountedConn, proxy bool, conf *tls.Config, shoutcastMount string) {
	if proxy && !a.fromProxy(c) {
		a.log.Warn("A connection to a listener that expects PROXY headers came from an address not in server.proxy_protocol_from, so it was closed.",
			observe.ID("SW-PROXY-REFUSED"), "address", sk.address, "remote", c.RemoteAddr().String())
		_ = c.Close() // Refused; nothing was read.
		return
	}
	sk.mu.Lock()
	if sk.closing {
		sk.mu.Unlock()
		_ = c.Close() // The socket is closing.
		return
	}
	if sk.pending == nil {
		sk.pending = make(map[net.Conn]struct{})
	}
	sk.pending[c] = struct{}{}
	sk.reading.Add(1)
	sk.mu.Unlock()
	go func() {
		defer sk.reading.Done()
		ready, ok := sk.prepared(a, c, proxy, conf)
		sk.mu.Lock()
		delete(sk.pending, c)
		sk.mu.Unlock()
		if !ok {
			_ = c.Close() // Refused; the reason is logged.
			return
		}
		a.dispatch(ready, shoutcastMount, sk.address)
	}()
}

// prepared reads c's PROXY header and completes its TLS handshake, as
// prepare asks, and returns the connection to serve, or false after
// logging why c cannot be served. A panic is logged and refuses only c.
func (sk *socket) prepared(a *acceptor, c *netx.CountedConn, proxy bool, conf *tls.Config) (_ net.Conn, ok bool) {
	defer func() {
		if v := recover(); v != nil {
			ok = false
			a.log.Error("Reading a connection's PROXY header or completing its TLS handshake panicked; the connection was closed.",
				observe.ID("SW-HTTP-PANIC"), "address", sk.address, "remote", c.RemoteAddr().String(),
				"panic", fmt.Sprint(v), "stack", string(debug.Stack()))
		}
	}()
	timeout := time.Duration(a.headerTimeout.Load())
	var ready net.Conn = c
	if proxy {
		pc, _, err := netx.ReadProxyHeader(c, time.Now().Add(timeout))
		if err != nil {
			if !sk.isClosing() {
				a.log.Warn("A connection's PROXY header was missing or invalid, so the connection was closed.",
					observe.ID("SW-PROXY-HEADER-INVALID"), "address", sk.address, "remote", c.RemoteAddr().String(), "error", err)
			}
			return nil, false
		}
		// The connection counts against the limit of the client's
		// address, which only the header gives.
		if !a.limits.countAddress(c, pc.RemoteAddr(), sk.address) {
			return nil, false
		}
		ready = pc
	}
	if conf == nil {
		return ready, true
	}
	tc := tls.Server(ready, conf)
	if err := handshake(a.ctx, tc, timeout); err != nil {
		if !sk.isClosing() && a.ctx.Err() == nil {
			a.counters.TLSHandshakeFailures.Add(1)
			a.log.Debug("A TLS handshake failed or did not finish within server.read_header_timeout, so the connection was closed.",
				observe.ID("SW-TLS-HANDSHAKE-FAILED"), "address", sk.address, "remote", ready.RemoteAddr().String(), "error", err)
		}
		return nil, false
	}
	return tc, true
}

// handshake completes tc's TLS handshake within timeout, or until ctx
// ends. It sets no deadline on the connection, so the HTTP server's own
// apply from then on.
func handshake(ctx context.Context, tc *tls.Conn, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return tc.HandshakeContext(ctx)
}

// fromProxy reports whether c comes from an address in
// server.proxy_protocol_from.
func (a *acceptor) fromProxy(c net.Conn) bool {
	from := addrOf(c.RemoteAddr())
	for _, p := range *a.proxyFrom.Load() {
		if p.Contains(from) {
			return true
		}
	}
	return false
}

// isClosing reports whether the socket's accept loop has ended, so that
// a connection that failed was closed by closePending.
func (sk *socket) isClosing() bool {
	sk.mu.Lock()
	defer sk.mu.Unlock()
	return sk.closing
}

// closePending closes the connections whose PROXY header or TLS
// handshake is still being read and waits for their goroutines, once the
// accept loop has ended.
func (sk *socket) closePending() {
	sk.mu.Lock()
	sk.closing = true
	for c := range sk.pending {
		_ = c.Close() // Ends the read; the socket is closing.
	}
	sk.mu.Unlock()
	sk.reading.Wait()
}

// addrOf returns the IP address of addr, unmapped, or the zero Addr.
func addrOf(addr net.Addr) netip.Addr {
	if ta, ok := addr.(*net.TCPAddr); ok {
		return ta.AddrPort().Addr().Unmap()
	}
	ap, err := netip.ParseAddrPort(addr.String())
	if err != nil {
		return netip.Addr{}
	}
	return ap.Addr().Unmap()
}
