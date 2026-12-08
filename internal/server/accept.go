// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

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
	// proxy is set while the socket's connections must start with a
	// PROXY header, tls while they are TLS connections, and http2 while
	// those offer HTTP/2; a reload may change any of them.
	proxy, tls, http2 atomic.Bool
	// done is closed when the socket's accept loop has ended and every
	// connection it accepted has been handed on or closed.
	done chan struct{}

	// mu guards pending, the connections whose PROXY header is still
	// being read, and closing, set once the accept loop has ended.
	mu      sync.Mutex
	pending map[net.Conn]struct{}
	closing bool
	reading sync.WaitGroup
}

// acceptor is what every accept loop shares.
type acceptor struct {
	// current returns the queue of the newest generation.
	current func() *connQueue
	// failed receives the first error of an accept loop.
	failed chan<- error
	log    *slog.Logger
	// proxyFrom holds the prefixes of server.proxy_protocol_from.
	proxyFrom atomic.Pointer[[]netip.Prefix]
	// headerTimeout is server.read_header_timeout, which also bounds
	// the PROXY header, in nanoseconds.
	headerTimeout atomic.Int64
	// tls is the configuration of TLS connections, and tlsHTTP2 that
	// of TLS connections that also offer HTTP/2; their certificates
	// come from the server's netx.Certs.
	tls, tlsHTTP2 *tls.Config
}

// tlsConfig returns the TLS configuration of the socket's next
// connection, or nil for a plain connection.
func (sk *socket) tlsConfig(a *acceptor) *tls.Config {
	switch {
	case !sk.tls.Load():
		return nil
	case sk.http2.Load():
		return a.tlsHTTP2
	default:
		return a.tls
	}
}

// Delays between retries after an accept error the operating system
// reports as temporary, such as running out of file descriptors.
const (
	minAcceptDelay = 5 * time.Millisecond
	maxAcceptDelay = time.Second
)

// accept runs the socket's accept loop until the socket is closed,
// handing each connection to the newest generation's queue, after its
// PROXY header when the socket expects one. A temporary error is retried
// after a growing delay; any other error is sent to a.failed, unless it
// is full, and ends the loop.
func (sk *socket) accept(a *acceptor) {
	defer close(sk.done)
	defer sk.closePending()
	delay := time.Duration(0)
	for {
		c, err := sk.ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			var te interface{ Temporary() bool }
			if errors.As(err, &te) && te.Temporary() {
				delay = min(max(delay*2, minAcceptDelay), maxAcceptDelay)
				time.Sleep(delay)
				continue
			}
			select {
			case a.failed <- fmt.Errorf("the listener on %s stopped accepting connections: %w", sk.ln.Addr(), err):
			default: // Another failure is already being reported.
			}
			return
		}
		delay = 0
		conf := sk.tlsConfig(a)
		if sk.proxy.Load() {
			sk.readProxy(a, c, conf)
			continue
		}
		a.hand(c, conf)
	}
}

// hand offers c to the newest generation's queue, as a TLS connection
// with conf when conf is not nil, and closes it when the server is
// shutting down. The HTTP server performs the TLS handshake.
func (a *acceptor) hand(c net.Conn, conf *tls.Config) {
	if conf != nil {
		c = tls.Server(c, conf)
	}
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

// readProxy checks that c comes from an allowed proxy and reads its
// PROXY header on a goroutine of its own, so that a slow proxy does not
// hold up the accept loop, then hands the connection on.
func (sk *socket) readProxy(a *acceptor, c net.Conn, conf *tls.Config) {
	from := addrOf(c.RemoteAddr())
	allowed := false
	for _, p := range *a.proxyFrom.Load() {
		if p.Contains(from) {
			allowed = true
			break
		}
	}
	if !allowed {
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
		pc, _, err := netx.ReadProxyHeader(c, time.Now().Add(time.Duration(a.headerTimeout.Load())))
		sk.mu.Lock()
		delete(sk.pending, c)
		closing := sk.closing
		sk.mu.Unlock()
		if err != nil {
			if !closing {
				a.log.Warn("A connection's PROXY header was missing or invalid, so the connection was closed.",
					observe.ID("SW-PROXY-HEADER-INVALID"), "address", sk.address, "remote", c.RemoteAddr().String(), "error", err)
			}
			_ = c.Close() // Refused; the reason is logged.
			return
		}
		a.hand(pc, conf)
	}()
}

// closePending closes the connections whose PROXY header is still being
// read and waits for their goroutines, once the accept loop has ended.
func (sk *socket) closePending() {
	sk.mu.Lock()
	sk.closing = true
	for c := range sk.pending {
		_ = c.Close() // Ends the header read; the socket is closing.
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
