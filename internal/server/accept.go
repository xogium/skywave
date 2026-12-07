// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"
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

// socket is one bound address from server.listen.
type socket struct {
	// address is the address as written in server.listen.
	address string
	ln      net.Listener
	// done is closed when the socket's accept loop has ended.
	done chan struct{}
}

// Delays between retries after an accept error the operating system
// reports as temporary, such as running out of file descriptors.
const (
	minAcceptDelay = 5 * time.Millisecond
	maxAcceptDelay = time.Second
)

// accept runs the socket's accept loop until the socket is closed,
// handing each connection to the queue current returns. A temporary
// error is retried after a growing delay; any other error is sent to
// failed, unless failed is full, and ends the loop.
func (sk *socket) accept(current func() *connQueue, failed chan<- error) {
	defer close(sk.done)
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
			case failed <- fmt.Errorf("the listener on %s stopped accepting connections: %w", sk.ln.Addr(), err):
			default: // Another failure is already being reported.
			}
			return
		}
		delay = 0
		for {
			q := current()
			if q.offer(c) {
				break
			}
			if current() == q {
				// No generation took the queue's place: the server is
				// shutting down.
				_ = c.Close() // Never served; nothing to report.
				break
			}
			// The generation was replaced meanwhile; offer the
			// connection to the new one.
		}
	}
}
