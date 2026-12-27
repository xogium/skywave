// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package netx

import (
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// CountedConn is a connection that something counts while it is open,
// such as a limit on connections. Closing it runs the release functions
// of the counts taken for it, once, before closing the connection.
type CountedConn struct {
	net.Conn
	// mu guards closed and releases; it is never held across I/O.
	mu       sync.Mutex
	closed   bool
	releases []func()
	// batch is set once ReadInBatches has been called.
	batch atomic.Pointer[batch]
}

// NewCountedConn returns c counted by release, which runs when the
// connection is closed.
func NewCountedConn(c net.Conn, release func()) *CountedConn {
	return &CountedConn{Conn: c, releases: []func(){release}}
}

// Count takes one more count for the connection: it calls acquire and,
// when that reports true, keeps release to run at Close. It reports
// false without calling acquire when the connection is already closed,
// and false when acquire does.
func (c *CountedConn) Count(acquire func() bool, release func()) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || !acquire() {
		return false
	}
	c.releases = append(c.releases, release)
	return true
}

// Close releases the connection's counts, the first time it is called,
// and closes the connection.
func (c *CountedConn) Close() error {
	c.mu.Lock()
	releases := c.releases
	c.releases, c.closed = nil, true
	c.mu.Unlock()
	for _, release := range releases {
		release()
	}
	if b := c.batch.Load(); b != nil {
		defer b.wake()
	}
	return c.Conn.Close()
}

// Read reads from the connection, in batches after ReadInBatches.
func (c *CountedConn) Read(p []byte) (int, error) {
	if b := c.batch.Load(); b != nil {
		return b.read(c.Conn, p)
	}
	return c.Conn.Read(p)
}

// SetReadDeadline sets the connection's read deadline.
func (c *CountedConn) SetReadDeadline(t time.Time) error {
	return c.wakeAfter(t, c.Conn.SetReadDeadline(t))
}

// SetDeadline sets the connection's read and write deadlines.
func (c *CountedConn) SetDeadline(t time.Time) error {
	return c.wakeAfter(t, c.Conn.SetDeadline(t))
}

// wakeAfter ends a batched read's wait when the read deadline just set, t,
// has passed already, and returns err.
func (c *CountedConn) wakeAfter(t time.Time, err error) error {
	if b := c.batch.Load(); b != nil && !t.IsZero() && !t.After(time.Now()) {
		b.wake()
	}
	return err
}

// NetConn returns the connection under c, so that SocketConn and
// WriteConn look through it.
func (c *CountedConn) NetConn() net.Conn { return c.Conn }
