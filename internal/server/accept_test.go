// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/observe"
)

// fakeListener returns the connections and errors sent to it, then
// net.ErrClosed once closed.
type fakeListener struct {
	results chan any
	closed  chan struct{}
}

func (l *fakeListener) Accept() (net.Conn, error) {
	select {
	case r := <-l.results:
		if err, ok := r.(error); ok {
			return nil, err
		}
		c, ok := r.(net.Conn)
		if !ok {
			return nil, errors.New("the test sent neither a connection nor an error")
		}
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *fakeListener) Close() error   { close(l.closed); return nil }
func (l *fakeListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8000} }

// TestAcceptRetries checks that the accept loop logs and retries both
// temporary and other errors, rather than stopping, hands on the next
// connection, and logs when accepting works again.
func TestAcceptRetries(t *testing.T) {
	var logs syncBuffer
	log := observe.NewLogger(&logs, observe.Options{})
	ln := &fakeListener{results: make(chan any), closed: make(chan struct{})}
	q := newConnQueue(ln.Addr())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := &acceptor{current: func() *connQueue { return q }, log: log, ctx: ctx, limits: newConnLimits(0, log)}
	a.proxyFrom.Store(&[]netip.Prefix{})
	sk := &socket{address: "127.0.0.1:8000", ln: ln, done: make(chan struct{})}
	go sk.accept(a)

	ln.results <- syscall.EMFILE
	ln.results <- syscall.ENOBUFS
	ln.results <- errors.New("an error the operating system does not call temporary")
	server, client := net.Pipe()
	defer func() { _ = client.Close() }() // Test cleanup.
	ln.results <- server
	select {
	case c := <-q.conns:
		_ = c.Close() // Test cleanup.
	case <-time.After(5 * time.Second):
		t.Fatal("the connection after the errors was not handed on")
	}
	waitLog(t, &logs, "SW-ACCEPT-RECOVERED")
	out := logs.String()
	if n := strings.Count(out, "SW-ACCEPT-FAILED"); n != 1 {
		t.Errorf("a run of errors was logged %d times, want once:\n%s", n, out)
	}
	if !strings.Contains(out, "too many open files") || !strings.Contains(out, "failures=3") {
		t.Errorf("the log lacks the first error or the number of failures:\n%s", out)
	}
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-sk.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the accept loop did not end when its socket closed")
	}
}
