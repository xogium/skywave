// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/h3"
	"github.com/xogium/skywave/internal/observe"
)

// A [[server.listener]] table with http3 also takes HTTP/3 over QUIC on
// a UDP socket at the same address. QUIC connections share that socket,
// so Skywave cannot hand them to net/http as it does TCP connections:
// each generation has an h3.Server beside its http.Server, with the
// same handler and settings, and every connection accepted goes to the
// newest generation's, as a TCP connection goes to its queue.

// altSvcMaxAge is how long clients may remember that an address offers
// HTTP/3.
const altSvcMaxAge = 24 * time.Hour

// quicSocket is the UDP socket of a listening address with http3.
type quicSocket struct {
	address  string
	endpoint *h3.Endpoint
	// network is the UDP network the socket was bound on, and bound
	// its address and port, for Alt-Svc.
	network string
	bound   netip.AddrPort
	// ln accepts new connections, and done is closed when its accept
	// loop has ended; ln is nil once the address no longer has http3
	// and the socket only serves the connections it has. Only Run's
	// goroutine reads or changes them.
	ln   *h3.Listener
	done chan struct{}

	// mu guards conns, the connections being served, retired, set
	// while ln is nil, and closed, set once the endpoint is closed. It
	// is never held across network I/O.
	mu      sync.Mutex
	conns   int
	retired bool
	closed  bool
}

// add counts a connection accepted on q, or reports false when q's
// endpoint is closed.
func (q *quicSocket) add() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return false
	}
	q.conns++
	return true
}

// remove uncounts a connection of q, and closes q's endpoint when that
// was the last connection of a retired socket.
func (q *quicSocket) remove(log func(error)) {
	q.mu.Lock()
	q.conns--
	last := q.retired && q.conns == 0 && !q.closed
	if last {
		q.closed = true
	}
	q.mu.Unlock()
	if last {
		log(q.endpoint.Close())
	}
}

// retire marks q as serving only the connections it has, and closes its
// endpoint at once when it has none.
func (q *quicSocket) retire(log func(error)) {
	q.mu.Lock()
	q.retired = true
	last := q.conns == 0 && !q.closed
	if last {
		q.closed = true
	}
	q.mu.Unlock()
	if last {
		log(q.endpoint.Close())
	}
}

// revive marks a retired q as accepting again, and reports false when
// its endpoint is already closed.
func (q *quicSocket) revive() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return false
	}
	q.retired = false
	return true
}

// isClosed reports whether q's endpoint is closed.
func (q *quicSocket) isClosed() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.closed
}

// close closes q's endpoint, ending its connections, unless it is
// closed already.
func (q *quicSocket) close(log func(error)) {
	q.mu.Lock()
	was := q.closed
	q.closed = true
	q.mu.Unlock()
	if !was {
		log(q.endpoint.Close())
	}
}

// h3Options returns the settings of the HTTP/3 endpoints under cfg.
func (s *Server) h3Options(cfg *config.Config) h3.Options {
	return h3.Options{
		GetCertificate:   s.certs.GetCertificate,
		HandshakeTimeout: cfg.Server.ReadHeaderTimeout.Std(),
		IdleTimeout:      idleTimeout,
	}
}

// listenQUIC binds a UDP socket for each endpoint with http3 whose
// address has none in have. If one fails, those already bound are
// closed and the error names the address.
func (s *Server) listenQUIC(ctx context.Context, endpoints []config.Endpoint, have []*quicSocket, cfg *config.Config) ([]*quicSocket, error) {
	var added []*quicSocket
	for _, ep := range endpoints {
		if !ep.HTTP3 || slices.ContainsFunc(have, func(q *quicSocket) bool { return q.address == ep.Address && !q.isClosed() }) {
			continue
		}
		e, err := h3.Listen(ctx, ep.Address, s.h3Options(cfg))
		if err != nil {
			for _, q := range added {
				_ = q.endpoint.Close() // Nothing was served on it; the bind error is what matters.
			}
			return nil, &ListenError{Address: ep.Address, Err: err}
		}
		q := &quicSocket{address: ep.Address, endpoint: e, network: h3.Network(ep.Address)}
		if ua, ok := e.Addr().(*net.UDPAddr); ok {
			q.bound = ua.AddrPort()
		}
		added = append(added, q)
	}
	return added, nil
}

// http3Addresses returns the addresses of endpoints with http3.
func http3Addresses(endpoints []config.Endpoint) []string {
	var addrs []string
	for _, ep := range endpoints {
		if ep.HTTP3 {
			addrs = append(addrs, ep.Address)
		}
	}
	return addrs
}

// serveQUIC makes q accept connections, on an accept loop of its own.
func (r *running) serveQUIC(s *Server, q *quicSocket) {
	limits := r.acceptor.limits
	ln, err := q.endpoint.Listen(h3.Admission{
		Admit: func(remote net.Addr) (func(), bool) { return limits.admitQUIC(remote, q.address) },
		Full:  func(remote net.Addr) { limits.refuseHandshake(remote, q.address) },
	})
	if err != nil {
		// Listen fails only while a listener accepts, which Run never
		// lets happen.
		s.log.Error("Skywave could not accept HTTP/3 connections on a listening address.",
			observe.ID("SW-HTTP3-LISTEN-FAILED"), "address", q.address, "error", err)
		return
	}
	q.ln, q.done = ln, make(chan struct{})
	if !slices.Contains(r.quic, q) {
		r.quic = append(r.quic, q)
	}
	s.log.Info("Listening for HTTP/3 connections over UDP.", "address", q.endpoint.Addr().String())
	if size, ok := q.endpoint.ReceiveBuffer(); ok && size < h3.WantedReceiveBuffer {
		s.log.Warn("The UDP receive buffer of an HTTP/3 address is smaller than QUIC asks for, so packets may be dropped under load; raise the system's limit, on Linux with the sysctl net.core.rmem_max.",
			observe.ID("SW-HTTP3-UDP-BUFFER-SMALL"), "address", q.address, "bytes", size, "wanted", h3.WantedReceiveBuffer)
	}
	done := q.done
	r.serving.Go(func() { r.acceptQUIC(s, q, ln, done) })
}

// acceptQUIC runs q's accept loop until ln is closed, handing each
// connection to the newest generation's HTTP/3 server.
func (r *running) acceptQUIC(s *Server, q *quicSocket, ln *h3.Listener, done chan struct{}) {
	defer close(done)
	for {
		c, err := ln.Accept(r.ctx)
		if err != nil {
			if !errors.Is(err, h3.ErrClosed) && r.ctx.Err() == nil {
				s.log.Error("Skywave stopped accepting HTTP/3 connections on a listening address after an error; a reload that lists the address again restarts it.",
					observe.ID("SW-HTTP3-ACCEPT-FAILED"), "address", q.address, "error", err)
			}
			return
		}
		if !q.add() {
			c.Refuse()
			continue
		}
		g := r.quicGeneration()
		r.quicConns.Go(func() {
			err := g.h3.ServeConn(c)
			g.conns.Add(-1)
			r.dropIfDone(g)
			q.remove(s.logCloseFor(q.address))
			if err != nil && r.ctx.Err() == nil {
				s.log.Debug("An HTTP/3 connection ended with an error.",
					observe.ID("SW-HTTP3-CONNECTION-ENDED"), "address", q.address, "remote", c.RemoteAddr().String(), "error", err)
			}
		})
	}
}

// quicGeneration returns the newest generation, having counted a QUIC
// connection for it under genMu, so that dropIfDone cannot drop it
// meanwhile.
func (r *running) quicGeneration() *generation {
	r.genMu.Lock()
	defer r.genMu.Unlock()
	g := r.generations[len(r.generations)-1]
	g.conns.Add(1)
	return g
}

// stopQUIC stops the accept loop of q, whose connections stay open.
func stopQUIC(s *Server, q *quicSocket) {
	if q.ln == nil {
		return
	}
	if err := q.ln.Close(); err != nil {
		s.log.Warn("Skywave could not stop accepting HTTP/3 connections on an address.",
			observe.ID("SW-HTTP3-STOP-FAILED"), "address", q.address, "error", err)
	}
	<-q.done
	q.ln = nil
}

// logCloseFor returns what logs a failure to close the UDP socket of
// address.
func (s *Server) logCloseFor(address string) func(error) {
	return func(err error) {
		if err != nil {
			s.log.Warn("The UDP socket of an HTTP/3 address could not be closed.",
				observe.ID("SW-HTTP3-CLOSE-FAILED"), "address", address, "error", err)
		}
	}
}

// reviveQUIC keeps each retired socket whose address is in addrs from
// closing, and returns those it kept, which applyQUIC makes accept
// again; a reload that is rejected retires them again.
func (r *running) reviveQUIC(addrs []string) []*quicSocket {
	var revived []*quicSocket
	for _, q := range r.quic {
		if q.ln == nil && slices.Contains(addrs, q.address) && q.revive() {
			revived = append(revived, q)
		}
	}
	return revived
}

// applyQUIC makes the HTTP/3 sockets match addrs, the addresses with
// http3, on Run's goroutine: added are newly bound sockets to serve; a
// retired socket whose address is listed again accepts again; and an
// accepting socket whose address is no longer listed stops accepting
// and is closed once its last connection ends. It also sets every
// socket's handshake timeout.
func (r *running) applyQUIC(s *Server, addrs []string, added []*quicSocket, handshake time.Duration) {
	for _, q := range r.quic {
		q.endpoint.SetHandshakeTimeout(handshake)
		listed := slices.Contains(addrs, q.address)
		switch {
		case listed && q.ln == nil && !q.isClosed():
			r.serveQUIC(s, q)
		case !listed && q.ln != nil:
			stopQUIC(s, q)
			q.retire(s.logCloseFor(q.address))
			s.log.Info("Stopped accepting HTTP/3 connections on an address that no longer has http3; its open connections stay.", "address", q.address)
		}
	}
	for _, q := range added {
		r.serveQUIC(s, q)
	}
	r.quic = slices.DeleteFunc(r.quic, func(q *quicSocket) bool { return q.ln == nil && q.isClosed() })
	r.publishQUIC(s)
}

// publishQUIC tells the handlers which addresses accept HTTP/3 now, for
// Alt-Svc.
func (r *running) publishQUIC(s *Server) {
	var alt []altSvcAddr
	for _, q := range r.quic {
		if q.ln != nil && q.bound.IsValid() {
			alt = append(alt, altSvcAddr{network: q.network, bound: q.bound, value: h3.AltSvc(int(q.bound.Port()), altSvcMaxAge)})
		}
	}
	s.altSvc.Store(&alt)
}

// goAwayQUIC tells every HTTP/3 client to send no new requests, and
// returns what waits until each generation's HTTP/3 server has finished
// or ctx ended.
func (r *running) goAwayQUIC(ctx context.Context) (wait func()) {
	r.genMu.Lock()
	generations := slices.Clone(r.generations)
	r.genMu.Unlock()
	var wg sync.WaitGroup
	for _, g := range generations {
		wg.Go(func() {
			_ = g.h3.Shutdown(ctx) // Ends with ctx's error when clients linger; closeQUIC closes them.
		})
	}
	return wg.Wait
}

// quicCloseWait bounds each of closeQUIC's two waits: for the HTTP/3
// servers to close their connections, and then for the goroutines
// serving them to end.
const quicCloseWait = 2 * time.Second

// closeQUIC ends every HTTP/3 connection and closes every UDP socket,
// once the accept loops have stopped. It first closes the connections
// cleanly, telling each client, then closes the sockets, which ends any
// connection left, and waits for the connections' goroutines. A request
// handler that is stuck keeps its goroutine running, as one on a TCP
// connection does; each wait is bounded, so that it is abandoned.
func (r *running) closeQUIC(s *Server) {
	r.genMu.Lock()
	generations := slices.Clone(r.generations)
	r.genMu.Unlock()
	var closing sync.WaitGroup
	for _, g := range generations {
		closing.Go(func() {
			if err := g.h3.Close(); err != nil {
				s.log.Warn("Skywave could not close its HTTP/3 connections cleanly while shutting down.",
					observe.ID("SW-HTTP3-SHUTDOWN-FAILED"), "error", err)
			}
		})
	}
	waitBounded(&closing, quicCloseWait)
	for _, q := range r.quic {
		q.close(s.logCloseFor(q.address))
	}
	waitBounded(&r.quicConns, quicCloseWait)
}

// waitBounded waits for wg, or for d at most.
func waitBounded(wg *sync.WaitGroup, d time.Duration) {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
	}
}

// altSvcAddr is a UDP address that accepts HTTP/3, and the Alt-Svc
// value announcing it.
type altSvcAddr struct {
	network string
	bound   netip.AddrPort
	value   string
}

// serves reports whether a TCP connection whose local address is local
// arrived at the address a.
func (a altSvcAddr) serves(local netip.AddrPort) bool {
	if local.Port() != a.bound.Port() {
		return false
	}
	ip := local.Addr().Unmap()
	switch a.network {
	case "udp4":
		if !ip.Is4() {
			return false
		}
	case "udp6":
		if ip.Is4() {
			return false
		}
	}
	return a.bound.Addr().IsUnspecified() || a.bound.Addr().Unmap() == ip
}

// announceHTTP3 adds an Alt-Svc header announcing HTTP/3 to the answer
// to every request that came over TLS and TCP to an address with http3.
func (s *Server) announceHTTP3(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS != nil && r.ProtoMajor < 3 {
			if v := s.altSvcFor(r); v != "" {
				w.Header()["Alt-Svc"] = []string{v}
			}
		}
		next.ServeHTTP(w, r)
	})
}

// altSvcFor returns the Alt-Svc value for r's connection, or "" when
// its address does not take HTTP/3.
func (s *Server) altSvcFor(r *http.Request) string {
	alt := s.altSvc.Load()
	if alt == nil || len(*alt) == 0 {
		return ""
	}
	addr, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok {
		return ""
	}
	ta, ok := addr.(*net.TCPAddr)
	if !ok {
		return ""
	}
	local := ta.AddrPort()
	for _, a := range *alt {
		if a.serves(local) {
			return a.value
		}
	}
	return ""
}
