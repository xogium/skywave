// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package srt

import (
	"errors"
	"io"
	"os"
	"testing"
	"time"
)

// slowConn is a connection whose Close blocks until release is closed,
// as an SRT close does while its shutdown packet is sent.
type slowConn struct {
	closing chan struct{}
	release chan struct{}
	closed  chan struct{}
}

func (c *slowConn) Read([]byte) (int, error) {
	<-c.closed
	return 0, io.EOF
}

func (c *slowConn) Close() error {
	select {
	case <-c.closing:
		return nil
	default:
	}
	close(c.closing)
	<-c.release
	close(c.closed)
	return nil
}

// TestReaderClosesOutsideTheLock checks that a deadline that passes
// closes the connection without holding the reader's lock, so that a
// slow close does not hold up a read that ends or a new deadline.
func TestReaderClosesOutsideTheLock(t *testing.T) {
	c := &slowConn{closing: make(chan struct{}), release: make(chan struct{}), closed: make(chan struct{})}
	r := newReader(c)
	if err := r.SetReadDeadline(time.Now().Add(time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	<-c.closing // The timer is closing the connection.
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = r.SetReadDeadline(time.Now().Add(time.Hour))
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Error("setting a deadline waited for the connection to close")
	}
	close(c.release)
	if _, err := r.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("a read after the deadline returned %v, want os.ErrDeadlineExceeded", err)
	}
	<-done
}
