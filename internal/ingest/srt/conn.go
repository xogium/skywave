// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package srt

import (
	"io"
	"os"
	"sync"
	"time"
)

// reader reads an SRT connection with read deadlines. The SRT library's
// connections ignore deadlines, so a deadline here is a timer that
// closes the connection when it passes; the blocked read then fails, and
// reader reports os.ErrDeadlineExceeded instead of the end of stream.
// mu guards the timer and the flag, never a read.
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
	defer r.mu.Unlock()
	if r.timedOut {
		return nil
	}
	if r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
	if t.IsZero() {
		return nil
	}
	d := time.Until(t)
	if d <= 0 {
		r.expire()
		return nil
	}
	r.timer = time.AfterFunc(d, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.expire()
	})
	return nil
}

// expire marks the deadline as passed and closes the connection. r.mu
// is held.
func (r *reader) expire() {
	if r.timedOut {
		return
	}
	r.timedOut = true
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
