// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package netxtest

import (
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// Conn is the reading half of a connection, which counts its reads and
// works on the fake clock of testing/synctest. As with a socket, a read
// returns all that has arrived, up to its size, or waits for something to.
// Writes are dropped.
type Conn struct {
	net.Conn
	mu       sync.Mutex
	data     []byte
	ended    bool
	deadline time.Time
	// changed is closed and replaced when any of the above changes.
	changed chan struct{}
	reads   int
}

// NewConn returns an empty Conn.
func NewConn() *Conn { return &Conn{changed: make(chan struct{})} }

func (c *Conn) change(f func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	f()
	close(c.changed)
	c.changed = make(chan struct{})
}

// Arrive makes data arrive.
func (c *Conn) Arrive(data []byte) { c.change(func() { c.data = append(c.data, data...) }) }

// Send makes data arrive in pieces of a segment's size, 100 microseconds
// apart, as from a sender that has it all ready, and never lets more than
// window bytes wait to be read, as a socket's receive buffer does. It
// returns once all of it has arrived.
func (c *Conn) Send(data []byte, window int) {
	const segment = 1460
	for len(data) > 0 {
		c.mu.Lock()
		changed, full := c.changed, len(c.data)+segment > window
		c.mu.Unlock()
		if full {
			<-changed
			continue
		}
		n := min(segment, len(data))
		c.Arrive(data[:n])
		data = data[n:]
		time.Sleep(100 * time.Microsecond)
	}
}

// Close ends the connection: reads return what arrived before, then EOF.
func (c *Conn) Close() error {
	c.change(func() { c.ended = true })
	return nil
}

// SetReadDeadline sets when reads fail.
func (c *Conn) SetReadDeadline(t time.Time) error {
	c.change(func() { c.deadline = t })
	return nil
}

// Write drops p.
func (c *Conn) Write(p []byte) (int, error) { return len(p), nil }

// Reads returns how many reads returned data.
func (c *Conn) Reads() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reads
}

// Read returns what has arrived.
func (c *Conn) Read(p []byte) (int, error) {
	for {
		c.mu.Lock()
		changed, deadline := c.changed, c.deadline
		switch {
		case !deadline.IsZero() && !deadline.After(time.Now()):
			c.mu.Unlock()
			return 0, os.ErrDeadlineExceeded
		case len(c.data) > 0:
			n := copy(p, c.data)
			c.data = c.data[n:]
			c.reads++
			close(c.changed) // There is room for Send.
			c.changed = make(chan struct{})
			c.mu.Unlock()
			return n, nil
		case c.ended:
			c.mu.Unlock()
			return 0, io.EOF
		}
		c.mu.Unlock()
		var expired <-chan time.Time
		if !deadline.IsZero() {
			expired = time.After(time.Until(deadline))
		}
		select {
		case <-changed:
		case <-expired:
		}
	}
}

// CountReads returns c with its reads that return data counted in reads.
func CountReads(c net.Conn, reads *atomic.Int64) net.Conn { return &counted{c, reads} }

type counted struct {
	net.Conn
	reads *atomic.Int64
}

func (c *counted) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.reads.Add(1)
	}
	return n, err
}
