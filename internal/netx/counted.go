// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package netx

import (
	"net"
	"sync"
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
	return c.Conn.Close()
}

// NetConn returns the connection under c, so that SocketConn and
// WriteConn look through it.
func (c *CountedConn) NetConn() net.Conn { return c.Conn }
