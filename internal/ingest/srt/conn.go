// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package srt

import (
	"io"
	"os"
	"sync"
	"time"
)

// reader reads an SRT connection with read deadlines. It reads through a
// queue, which has no deadlines, so a deadline here is a timer that
// closes the connection when it passes; the blocked read then fails, and
// reader reports os.ErrDeadlineExceeded instead of the end of stream.
// mu guards the timer and the flag, never a read or a close, which
// sends a packet.
type reader struct {
	conn io.ReadCloser

	mu       sync.Mutex
	timer    *time.Timer
	timedOut bool
}

// newReader returns a reader of conn.
func newReader(conn io.ReadCloser) *reader { return &reader{conn: conn} }

// Read reads from the connection, failing with os.ErrDeadlineExceeded
// once the deadline has passed.
func (r *reader) Read(b []byte) (int, error) {
	n, err := r.conn.Read(b)
	if err != nil {
		r.mu.Lock()
		timedOut := r.timedOut
		r.mu.Unlock()
		if timedOut {
			return n, os.ErrDeadlineExceeded
		}
	}
	return n, err
}

// SetReadDeadline closes the connection at t, or at once when t has
// passed; the zero time clears the deadline. A deadline that has passed
// cannot be undone, since the connection is closed.
func (r *reader) SetReadDeadline(t time.Time) error {
	r.mu.Lock()
	if r.timedOut {
		r.mu.Unlock()
		return nil
	}
	if r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
	if t.IsZero() {
		r.mu.Unlock()
		return nil
	}
	d := time.Until(t)
	if d <= 0 {
		r.timedOut = true
		r.mu.Unlock()
		r.closeConn()
		return nil
	}
	r.timer = time.AfterFunc(d, r.expire)
	r.mu.Unlock()
	return nil
}

// expire marks the deadline as passed and closes the connection, unless
// it has passed already.
func (r *reader) expire() {
	r.mu.Lock()
	passed := r.timedOut
	r.timedOut = true
	r.mu.Unlock()
	if !passed {
		r.closeConn()
	}
}

// closeConn closes the connection, without r.mu held.
func (r *reader) closeConn() {
	_ = r.conn.Close() // Closing an SRT connection only sends a shutdown packet and stops its goroutines.
}

// Close stops the deadline timer and closes the connection.
func (r *reader) Close() error {
	r.mu.Lock()
	if r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
	r.mu.Unlock()
	return r.conn.Close()
}
