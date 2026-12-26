// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/h3"
	"github.com/xogium/skywave/internal/ingest/srt"
	"github.com/xogium/skywave/internal/netx"
	"github.com/xogium/skywave/internal/observe"
)

// running is the state of Run: the bound sockets and the HTTP servers.
// Only Run's goroutine changes it, except that a retired generation
// removes itself from generations under genMu.
type running struct {
	ctx context.Context
	// sockets are the bound addresses, in the order of server.listen.
	sockets []*socket
	// listed is a copy of sockets for other goroutines, made whenever
	// sockets changes.
	listed atomic.Pointer[[]*socket]
	// generations holds the HTTP servers that may still have
	// connections, the newest last; the newest takes new connections,
	// and the others finish those they have and are then dropped.
	// genMu guards it, since a retired generation drops itself.
	genMu       sync.Mutex
	generations []*generation
	// current is the newest generation's queue, for the accept loops.
	current atomic.Pointer[connQueue]
	// serving tracks the accept loops and the HTTP servers' Serve calls.
	serving sync.WaitGroup
	// acceptor is what the accept loops share.
	acceptor acceptor
	// srt are the SRT addresses' listeners, including those retired by
	// a reload that still serve sources, and srtTables the [[server.srt]]
	// tables of the configuration in effect.
	srt       []*srt.Listener
	srtTables []config.SRT
	// quic are the UDP sockets of the addresses with http3, including
	// those retired by a reload that still serve connections, and
	// quicConns tracks the goroutines serving their connections.
	quic      []*quicSocket
	quicConns sync.WaitGroup
}

// setAcceptOptions gives the accept loops cfg's PROXY settings.
func (r *running) setAcceptOptions(cfg *config.Config) {
	from := cfg.Server.ProxyPrefixes()
	r.acceptor.proxyFrom.Store(&from)
	r.acceptor.headerTimeout.Store(int64(cfg.Server.ReadHeaderTimeout.Std()))
	r.acceptor.maxHeaderBytes.Store(int64(cfg.Server.MaxHeaderBytes))
	exempt := append(cfg.Server.TrustedPrefixes(), from...)
	r.acceptor.limits.exempt.Store(&exempt)
	r.acceptor.limits.perAddress.SetLimit(cfg.Server.MaxConnectionsPerAddress)
	r.acceptor.limits.filesPerAddress.SetLimit(cfg.Server.MaxConnectionsPerAddress)
}

// maxHTTP2Streams is how many requests one HTTP/2 connection may have
// under way: the least that RFC 9113 section 6.5.2 recommends, since
// each can hold memory for as long as its client does not read.
const maxHTTP2Streams = 100

// startGeneration starts an HTTP server with the server's current
// configuration, which takes every connection accepted from then on.
func (r *running) startGeneration(s *Server, addr net.Addr) {
	handler := s.track(s.announceHTTP3(s.forwarded(s.recoverPanics(s.closeUnreadBodies(nameServer(s.router(r.ctx)))))))
	g := &generation{queue: newConnQueue(addr), srv: &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: s.cfg.Server.ReadHeaderTimeout.Std(),
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    s.cfg.Server.MaxHeaderBytes,
		// A stream's write deadline cannot fire while the connection's
		// frame writer is blocked on a client that stopped reading its
		// socket, so WriteByteTimeout closes such a connection.
		HTTP2: &http.HTTP2Config{
			MaxConcurrentStreams: maxHTTP2Streams,
			WriteByteTimeout:     s.cfg.Server.ListenerWriteTimeout.Std(),
		},
		ErrorLog:    slog.NewLogLogger(s.log.With(observe.ID("SW-HTTP-SERVER")).Handler(), slog.LevelWarn),
		BaseContext: func(net.Listener) context.Context { return r.ctx },
		ConnContext: netx.WithConn,
	}}
	g.srv.ConnState = func(_ net.Conn, state http.ConnState) { r.connState(g, state) }
	g.h3 = h3.NewServer(r.ctx, h3.ServerOptions{
		Handler:           handler,
		MaxHeaderBytes:    s.cfg.Server.MaxHeaderBytes,
		ReadHeaderTimeout: s.cfg.Server.ReadHeaderTimeout.Std(),
		IdleTimeout:       idleTimeout,
		WriteTimeout:      writeTimeout,
	})
	r.serving.Go(func() {
		// Serve ends with ErrServerClosed at shutdown, or net.ErrClosed
		// when a newer generation replaced this one; neither is a
		// failure, and the queue can fail no other way. Serve counts
		// each connection it accepts before it returns, so once it has
		// the generation gets no new ones.
		_ = g.srv.Serve(g.queue)
		g.stopped.Store(true)
		r.dropIfDone(g)
	})
	old := r.current.Swap(g.queue)
	r.genMu.Lock()
	r.generations = append(r.generations, g)
	r.genMu.Unlock()
	if old != nil {
		_ = old.Close() // Closing a queue cannot fail.
	}
}

// connState counts g's TCP connections: it is the ConnState hook of
// g's server. A connection taken over by a handler is not the server's
// any more. Once a retired generation has none left, it is dropped.
func (r *running) connState(g *generation, state http.ConnState) {
	switch state {
	case http.StateNew:
		g.conns.Add(1)
	case http.StateHijacked, http.StateClosed:
		g.conns.Add(-1)
		r.dropIfDone(g)
	}
}

// dropIfDone drops g from the generations when it takes no new
// connections, because a newer one replaced it, and has none left, so that reloads do not keep old
// servers without end. Its connections otherwise keep being served
// with the settings they were accepted with, until they close.
func (r *running) dropIfDone(g *generation) {
	if !g.stopped.Load() || g.conns.Load() > 0 {
		return
	}
	r.genMu.Lock()
	defer r.genMu.Unlock()
	// quicGeneration counts a connection under genMu; one counted since
	// the check above keeps g.
	if g.conns.Load() > 0 {
		return
	}
	r.generations = slices.DeleteFunc(r.generations, func(o *generation) bool { return o == g })
}

// serve starts the accept loop of sk.
func (r *running) serve(s *Server, sk *socket) {
	s.log.Info("Listening for connections.", "address", sk.ln.Addr().String())
	r.sockets = append(r.sockets, sk)
	r.publishSockets()
	r.serving.Go(func() { sk.accept(&r.acceptor) })
}

// publishSockets makes the sockets as they are now what listed returns.
func (r *running) publishSockets() {
	listed := slices.Clone(r.sockets)
	r.listed.Store(&listed)
}

// acceptStuck returns an error naming the first listening address whose
// accept loop has spent limit or longer handing one connection on, at
// now. Handing a connection on takes moments; it can only take that
// long when something it waits for is stuck.
func (r *running) acceptStuck(now time.Time, limit time.Duration) error {
	listed := r.listed.Load()
	if listed == nil {
		return nil
	}
	for _, sk := range *listed {
		if d := sk.stuckFor(now); d >= limit {
			return fmt.Errorf("the accept loop of %s has been handing one connection on for %s", sk.address, d.Round(time.Second))
		}
	}
	return nil
}

// shutdown shuts every generation down, as http.Server.Shutdown does,
// and reports whether their connections finished before ctx ended; the
// rest are closed.
func (r *running) shutdown(ctx context.Context) bool {
	clean := true
	var mu sync.Mutex
	var wg sync.WaitGroup
	r.genMu.Lock()
	generations := slices.Clone(r.generations)
	r.genMu.Unlock()
	for _, g := range generations {
		wg.Go(func() {
			if err := g.srv.Shutdown(ctx); err != nil {
				_ = g.srv.Close() // Close reports only listener close errors, already handled by Shutdown.
				mu.Lock()
				clean = false
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return clean
}
