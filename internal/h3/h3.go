// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package h3 serves HTTP/3 over QUIC. It is the only package that
// imports a QUIC implementation, github.com/quic-go/quic-go, so that
// moving to the Go team's own once it is declared ready for production
// changes this package and nothing else. Everything it hands out is
// standard: requests reach an http.Handler, and addresses are net.Addr.
//
// An Endpoint is one UDP socket. While it has a Listener it accepts QUIC
// connections, which the caller passes to a Server of its choice; a
// Server holds the HTTP settings, so that, as with net/http, connections
// accepted after a configuration change can get new settings while open
// ones keep theirs. Stopping a Listener leaves the connections it
// accepted open; closing the Endpoint ends them.
package h3

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
)

// Limits of each connection. A stream is one request; the most a client
// may have under way at once matches what Skywave allows over HTTP/2.
// The unidirectional streams HTTP/3 needs are the control stream and
// the two QPACK streams; the rest is headroom.
const (
	maxRequestStreams = 100
	maxUniStreams     = 8
	// Request bodies are sources' audio and small forms; a window of
	// 256 KiB per stream and 1 MiB per connection keeps a stream of
	// several megabits per second flowing while bounding what one
	// client can make the server hold.
	maxStreamWindow     = 256 << 10
	maxConnectionWindow = 1 << 20
)

// Limits of the handshakes under way on one Endpoint. Each holds about
// 57 KiB from its client's first packet on, whose source address anyone
// can forge.
const (
	// verifyHandshakes is how many may be under way before a new client
	// must first prove that it receives what is sent to its address, by
	// QUIC's Retry (RFC 9000 section 8.1.2), which costs it a round
	// trip and the server no memory.
	verifyHandshakes = 64
	// maxHandshakes is how many may be under way in all.
	maxHandshakes = 1024
)

// ErrClosed is returned by Accept once its Listener or Endpoint is
// closed.
var ErrClosed = net.ErrClosed

// Options are an Endpoint's settings.
type Options struct {
	// GetCertificate returns the certificate for a client's hello, as
	// tls.Config's field of that name does.
	GetCertificate func(*tls.ClientHelloInfo) (*tls.Certificate, error)
	// HandshakeTimeout bounds the QUIC and TLS handshake of each new
	// connection; SetHandshakeTimeout changes it.
	HandshakeTimeout time.Duration
	// IdleTimeout closes a connection that has received nothing, not
	// even an acknowledgement, for this long.
	IdleTimeout time.Duration
}

// Endpoint is a UDP socket that QUIC connections arrive on.
type Endpoint struct {
	conn      *net.UDPConn
	transport *quic.Transport
	tls       *tls.Config
	idle      time.Duration
	// handshake is the handshake timeout in nanoseconds, read for each
	// new connection.
	handshake atomic.Int64
	// handshakes counts the handshakes under way, up to handshakeLimit,
	// which is maxHandshakes outside tests.
	handshakes     atomic.Int64
	handshakeLimit int64

	// mu guards ln, the listener accepting now, or nil. It is never held
	// across network I/O.
	mu sync.Mutex
	ln *Listener
}

// Listen binds address, in host:port form, on UDP. An IPv4 or IPv6
// literal binds only its own family, as the TCP listeners do.
func Listen(ctx context.Context, address string, opt Options) (*Endpoint, error) {
	quietBufferWarning()
	var lc net.ListenConfig
	pc, err := lc.ListenPacket(ctx, Network(address), address)
	if err != nil {
		return nil, fmt.Errorf("could not bind UDP %s: %w", address, err)
	}
	conn, ok := pc.(*net.UDPConn)
	if !ok {
		_ = pc.Close() // Unusable; the type is what is reported.
		return nil, fmt.Errorf("could not bind UDP %s: the socket is a %T, not a UDP socket", address, pc)
	}
	tlsConf := http3.ConfigureTLSConfig(&tls.Config{
		GetCertificate: opt.GetCertificate,
		MinVersion:     tls.VersionTLS13,
	})
	e := &Endpoint{conn: conn, tls: tlsConf, idle: opt.IdleTimeout, handshakeLimit: maxHandshakes}
	e.transport = &quic.Transport{
		Conn:                conn,
		VerifySourceAddress: func(net.Addr) bool { return e.handshakes.Load() >= verifyHandshakes },
		ConnContext:         e.arrive,
	}
	e.handshake.Store(int64(opt.HandshakeTimeout))
	return e, nil
}

// quietOnce sets quietBufferWarning's variable once.
var quietOnce sync.Once

// quietBufferWarning keeps quic-go from writing its own line to the
// standard logger when the system caps the UDP buffers below what it
// asks for, which would bypass Skywave's log format; ReceiveBuffer lets
// the caller say it in a log line of its own. A value set beforehand in
// the environment is kept.
func quietBufferWarning() {
	quietOnce.Do(func() {
		const name = "QUIC_GO_DISABLE_RECEIVE_BUFFER_WARNING"
		if _, set := os.LookupEnv(name); !set {
			_ = os.Setenv(name, "true") // Fails only for an invalid name.
		}
	})
}

// Network returns the UDP network to bind address on: "udp4" or "udp6"
// for an IPv4 or IPv6 literal, so that "0.0.0.0:p" and "[::]:p" can be
// bound together, and "udp" otherwise.
func Network(address string) string {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return "udp"
	}
	ip := net.ParseIP(host)
	switch {
	case ip == nil:
		return "udp"
	case ip.To4() != nil:
		return "udp4"
	default:
		return "udp6"
	}
}

// Addr returns the bound address.
func (e *Endpoint) Addr() net.Addr { return e.conn.LocalAddr() }

// ReceiveBuffer returns the size of the socket's receive buffer, in
// bytes, and false where the system cannot tell.
func (e *Endpoint) ReceiveBuffer() (int, bool) { return receiveBuffer(e.conn) }

// WantedReceiveBuffer is the receive buffer size, in bytes, that the
// QUIC implementation asks the system for; a smaller one can drop
// packets under load.
const WantedReceiveBuffer = 7 << 20

// SetHandshakeTimeout sets the handshake timeout of connections that
// arrive from now on.
func (e *Endpoint) SetHandshakeTimeout(d time.Duration) { e.handshake.Store(int64(d)) }

// config returns the QUIC settings of a new connection.
func (e *Endpoint) config() *quic.Config {
	return &quic.Config{
		HandshakeIdleTimeout: time.Duration(e.handshake.Load()),
		MaxIdleTimeout:       e.idle,
		// While a response waits, as a listener's does until its source
		// returns, neither side sends anything. A client that is still
		// there answers these, which keeps its connection; ServerOptions
		// has the timeout for one without a request.
		KeepAlivePeriod:                e.idle / 2,
		MaxIncomingStreams:             maxRequestStreams,
		MaxIncomingUniStreams:          maxUniStreams,
		MaxStreamReceiveWindow:         maxStreamWindow,
		MaxConnectionReceiveWindow:     maxConnectionWindow,
		InitialStreamReceiveWindow:     maxStreamWindow / 4,
		InitialConnectionReceiveWindow: maxConnectionWindow / 4,
	}
}

// Admission decides which connections a Listener takes. Its functions
// are called from several goroutines, and must not block.
type Admission struct {
	// Admit counts a connection from remote, whose client is known to be
	// at that address, and returns what uncounts it, which is called
	// once the connection has ended, or reports false to refuse it. Nil
	// admits every connection.
	Admit func(remote net.Addr) (release func(), ok bool)
	// Full is called when a connection from remote is refused because
	// too many handshakes are under way. It may be nil.
	Full func(remote net.Addr)
}

// arrival is a connection from its client's first packet on.
type arrival struct {
	endpoint *Endpoint

	// mu guards what follows. It is never held across network I/O.
	mu sync.Mutex
	// shaken says that the handshake has ended, and over that the
	// connection has.
	shaken, over bool
	// admitted says that Admit took the connection, and release, which
	// may be nil, uncounts it.
	admitted bool
	release  func()
}

// arrivalKey is the key of a connection's arrival in its context.
type arrivalKey struct{}

// errRefused makes the QUIC implementation refuse a connection.
var errRefused = errors.New("the connection is refused")

// arrive counts the handshake of a new connection, or refuses it. A
// client that has proved its address is admitted now, so that it cannot
// hold more handshakes than it may hold connections; one that has not is
// admitted by Accept, since the handshake proves it, or anybody could
// use up what is allowed to another's address.
func (e *Endpoint) arrive(ctx context.Context, info *quic.ClientInfo) (context.Context, error) {
	e.mu.Lock()
	ln := e.ln
	e.mu.Unlock()
	if ln == nil {
		return nil, errRefused
	}
	if e.handshakes.Add(1) > e.handshakeLimit {
		e.handshakes.Add(-1)
		if ln.admission.Full != nil {
			ln.admission.Full(info.RemoteAddr)
		}
		return nil, errRefused
	}
	a := &arrival{endpoint: e}
	if info.AddrVerified && !a.admit(ln.admission, info.RemoteAddr) {
		a.shake()
		return nil, errRefused
	}
	ctx = context.WithValue(ctx, arrivalKey{}, a)
	context.AfterFunc(ctx, a.end)
	return ctx, nil
}

// admit has adm admit the connection, unless it did already.
func (a *arrival) admit(adm Admission, remote net.Addr) bool {
	a.mu.Lock()
	done := a.admitted
	a.mu.Unlock()
	if done || adm.Admit == nil {
		return true
	}
	release, ok := adm.Admit(remote)
	if !ok {
		return false
	}
	a.mu.Lock()
	over := a.over
	a.admitted, a.release = true, release
	a.mu.Unlock()
	if over {
		release() // It ended meanwhile, when there was nothing to uncount.
	}
	return true
}

// shake uncounts the connection's handshake, once.
func (a *arrival) shake() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.shaken {
		a.shaken = true
		a.endpoint.handshakes.Add(-1)
	}
}

// end uncounts the connection, which has ended.
func (a *arrival) end() {
	a.shake()
	a.mu.Lock()
	a.over = true
	release := a.release
	a.mu.Unlock()
	if release != nil {
		release()
	}
}

// Listen starts accepting the connections that adm admits. It fails
// while another Listener of the endpoint is accepting.
func (e *Endpoint) Listen(adm Admission) (*Listener, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.ln != nil {
		return nil, errors.New("the UDP socket already accepts QUIC connections")
	}
	base := e.config()
	base.GetConfigForClient = func(*quic.ClientInfo) (*quic.Config, error) { return e.config(), nil }
	// 0-RTT is left off: requests in it could be replayed.
	ln, err := e.transport.Listen(e.tls, base)
	if err != nil {
		return nil, fmt.Errorf("could not accept QUIC connections on %s: %w", e.Addr(), err)
	}
	e.ln = &Listener{ln: ln, endpoint: e, admission: adm}
	return e.ln, nil
}

// Close ends every connection of the endpoint at once and closes its
// socket.
func (e *Endpoint) Close() error {
	err := e.transport.Close()
	if cerr := e.conn.Close(); err == nil && !errors.Is(cerr, net.ErrClosed) {
		err = cerr
	}
	return err
}

// Listener accepts an Endpoint's new connections.
type Listener struct {
	ln        *quic.Listener
	endpoint  *Endpoint
	admission Admission
}

// Accept returns the next admitted connection whose handshake has
// completed, or ErrClosed once the listener or its endpoint is closed. It returns
// ctx's error when ctx ends first.
func (l *Listener) Accept(ctx context.Context) (*Conn, error) {
	for {
		qc, err := l.ln.Accept(ctx)
		if err != nil {
			if errors.Is(err, quic.ErrServerClosed) || errors.Is(err, quic.ErrTransportClosed) {
				return nil, ErrClosed
			}
			return nil, err
		}
		c := &Conn{c: qc}
		// Every connection got its arrival from arrive.
		a, _ := qc.Context().Value(arrivalKey{}).(*arrival)
		a.shake()
		if a.admit(l.admission, c.RemoteAddr()) {
			return c, nil
		}
		c.Refuse()
	}
}

// Close stops accepting connections; those accepted stay open, and the
// endpoint may Listen again.
func (l *Listener) Close() error {
	l.endpoint.mu.Lock()
	if l.endpoint.ln == l {
		l.endpoint.ln = nil
	}
	l.endpoint.mu.Unlock()
	return l.ln.Close()
}

// Conn is one QUIC connection.
type Conn struct {
	c *quic.Conn
}

// RemoteAddr returns the client's address.
func (c *Conn) RemoteAddr() net.Addr { return c.c.RemoteAddr() }

// Done returns a channel that is closed when the connection has ended.
func (c *Conn) Done() <-chan struct{} { return c.c.Context().Done() }

// Refuse closes a connection that is not to be served.
func (c *Conn) Refuse() {
	// H3_EXCESSIVE_LOAD from RFC 9114 section 8.1, rather than
	// H3_REQUEST_REJECTED, which invites the client to retry at once.
	_ = c.c.CloseWithError(quic.ApplicationErrorCode(http3.ErrCodeExcessiveLoad), "too many connections") // Nothing more can be done for it.
}

// ServerOptions are a Server's settings.
type ServerOptions struct {
	// Handler serves the requests.
	Handler http.Handler
	// MaxHeaderBytes limits the size of a request's header section.
	MaxHeaderBytes int
	// ReadHeaderTimeout bounds the time to read each request's headers.
	ReadHeaderTimeout time.Duration
	// IdleTimeout closes a connection that has had no request under way
	// for this long.
	IdleTimeout time.Duration
	// WriteTimeout bounds the time to write a response whose handler
	// sets no write deadline of its own, as http.Server's does; 0 sets
	// no bound.
	WriteTimeout time.Duration
	// Log receives the HTTP/3 implementation's own debug messages.
	Log *slog.Logger
}

// Server serves HTTP/3 on the connections passed to ServeConn.
type Server struct {
	srv *http3.Server
}

// NewServer returns a Server with opt's settings. The context of every
// request ends when base ends, as with http.Server's BaseContext.
func NewServer(base context.Context, opt ServerOptions) *Server {
	next := opt.Handler
	srv := &http3.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if opt.WriteTimeout > 0 {
				// It fails only for a stream that has already ended.
				_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(opt.WriteTimeout))
			}
			next.ServeHTTP(duplexWriter{w}, r)
		}),
		MaxHeaderBytes:    opt.MaxHeaderBytes,
		ReadHeaderTimeout: opt.ReadHeaderTimeout,
		IdleTimeout:       opt.IdleTimeout,
		Logger:            opt.Log,
	}
	srv.ConnContext = func(ctx context.Context, c *quic.Conn) context.Context {
		ctx, cancel := context.WithCancel(ctx)
		stop := context.AfterFunc(base, cancel)
		context.AfterFunc(c.Context(), func() {
			stop()
			cancel()
		})
		return ctx
	}
	return &Server{srv: srv}
}

// duplexWriter is the ResponseWriter handlers get. An HTTP/3 response
// can always be sent while the request body still arrives, as over
// HTTP/2, so EnableFullDuplex has nothing to do; the HTTP/3
// implementation's own writer lacks the method, which
// http.ResponseController would report as not supported. Unwrap gives
// ResponseController the writer's other methods.
type duplexWriter struct{ http.ResponseWriter }

// EnableFullDuplex reports success: HTTP/3 is always full duplex.
func (duplexWriter) EnableFullDuplex() error { return nil }

// Unwrap returns the HTTP/3 implementation's writer.
func (w duplexWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// ServeConn serves c's requests until c ends or the server is closed,
// then closes c.
func (s *Server) ServeConn(c *Conn) error {
	err := s.srv.ServeQUICConn(c.c)
	// No error code: the connection ended normally, or with an error
	// already sent to the client.
	_ = c.c.CloseWithError(quic.ApplicationErrorCode(http3.ErrCodeNoError), "") // Ends it if the server did not.
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Shutdown tells every client to send no new requests (an HTTP/3 GOAWAY
// frame) and waits until the requests under way have ended and the
// clients have closed their connections, or ctx ends.
func (s *Server) Shutdown(ctx context.Context) error { return s.srv.Shutdown(ctx) }

// Close ends every connection of the server at once.
func (s *Server) Close() error { return s.srv.Close() }

// AltSvc returns the value of an Alt-Svc header (RFC 7838) announcing
// HTTP/3 on port of the same host, for clients to remember for maxAge.
func AltSvc(port int, maxAge time.Duration) string {
	return `h3=":` + strconv.Itoa(port) + `"; ma=` + strconv.FormatInt(int64(maxAge/time.Second), 10)
}
