// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package httpstream

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"time"
)

// responseConn lets a listener's stream be written through net/http's
// ResponseWriter, for a request whose connection cannot be taken over,
// as an HTTP/2 stream's cannot: it is the net.Conn the listener writes
// to. Writes go to the response, and flush sends what they wrote.
//
// Close may run on another goroutine, when the server shuts down, while
// the handler is returning; mu orders it with the handler's own Close,
// after which the response is never touched again, and with deadlines,
// so that none set later undoes a close. It guards no network I/O.
type responseConn struct {
	w      http.ResponseWriter
	rc     *http.ResponseController
	remote net.Addr

	mu     sync.Mutex
	closed bool
}

// newResponseConn returns a responseConn writing to w, for a client at
// remote.
func newResponseConn(w http.ResponseWriter, remote net.Addr) *responseConn {
	return &responseConn{w: w, rc: http.NewResponseController(w), remote: remote}
}

// Write writes p to the response, which holds it until flush.
func (c *responseConn) Write(p []byte) (int, error) { return c.w.Write(p) }

// flush sends what was written.
func (c *responseConn) flush() error {
	if err := c.rc.Flush(); err != nil {
		return fmt.Errorf("could not flush the response: %w", err)
	}
	return nil
}

// Read reads nothing: a listener's request has no body worth reading.
func (c *responseConn) Read([]byte) (int, error) { return 0, io.EOF }

// Close makes a pending write and every later one fail at once, so that
// a listener that is being dropped stops writing; the response itself
// ends when the handler returns.
func (c *responseConn) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	if err := c.rc.SetWriteDeadline(time.Now()); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return fmt.Errorf("could not end the response: %w", err)
	}
	return nil
}

// LocalAddr returns nil: the response has no address of its own.
func (c *responseConn) LocalAddr() net.Addr { return nil }

// RemoteAddr returns the client's address.
func (c *responseConn) RemoteAddr() net.Addr { return c.remote }

// SetDeadline sets the write deadline; reads have none.
func (c *responseConn) SetDeadline(t time.Time) error { return c.SetWriteDeadline(t) }

// SetReadDeadline does nothing: nothing is read.
func (c *responseConn) SetReadDeadline(time.Time) error { return nil }

// SetWriteDeadline sets the deadline of the response's writes, unless
// the connection is closed.
func (c *responseConn) SetWriteDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return net.ErrClosed
	}
	if err := c.rc.SetWriteDeadline(t); err != nil {
		return fmt.Errorf("could not set the response's write deadline: %w", err)
	}
	return nil
}

// streamCSP is the Content-Security-Policy of a stream response. A
// browser that opens a stream as a page runs nothing from it and loads
// nothing for it, whatever the bytes are.
const streamCSP = "sandbox; default-src 'none'"

// writeStreamHeader sends the response head of a stream of contentType,
// with icy-metaint when metaint is positive, through w, for a request
// whose connection is not taken over.
func writeStreamHeader(w http.ResponseWriter, contentType string, metaint int) {
	if !validHeaderValue(contentType) {
		contentType = "application/octet-stream"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", streamCSP)
	w.Header().Set("Cache-Control", "no-cache, no-store")
	if metaint > 0 {
		w.Header().Set("icy-metaint", fmt.Sprint(metaint))
	}
	w.WriteHeader(http.StatusOK)
}
