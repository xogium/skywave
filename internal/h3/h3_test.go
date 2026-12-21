// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package h3

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/h3/h3test"
	"github.com/xogium/skywave/internal/netx/netxtest"
)

// testName is the name the test certificate is for.
const testName = "stream.example.com"

// fixture is an endpoint on the loopback address with a certificate
// for testName, and the pool that trusts it.
type fixture struct {
	endpoint *Endpoint
	pool     *x509.CertPool
	url      string
}

// newFixture binds an endpoint on a free loopback port, closed when the
// test ends.
func newFixture(t testing.TB) *fixture {
	t.Helper()
	certFile, keyFile := netxtest.WriteCert(t, t.TempDir(), "cert", testName)
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(certFile) //nolint:gosec // A file the test wrote.
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(b)
	parsed, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(parsed)
	e, err := Listen(context.Background(), "127.0.0.1:0", Options{
		GetCertificate:   func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return &cert, nil },
		HandshakeTimeout: 5 * time.Second,
		IdleTimeout:      30 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := e.Close(); err != nil {
			t.Errorf("closing the endpoint: %v", err)
		}
	})
	return &fixture{endpoint: e, pool: pool, url: "https://" + e.Addr().String()}
}

// serve accepts the connections of ln and serves each with srv until
// ln is closed; the returned function waits for that and for every
// connection served.
func serve(t testing.TB, ln *Listener, srv *Server) (wait func()) {
	t.Helper()
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			c, err := ln.Accept(context.Background())
			if err != nil {
				if !errors.Is(err, ErrClosed) {
					t.Errorf("Accept: %v", err)
				}
				return
			}
			wg.Go(func() {
				if err := srv.ServeConn(c); err != nil {
					t.Logf("ServeConn: %v", err)
				}
			})
		}
	})
	return wg.Wait
}

// get sends a GET for path with client and returns the response, whose
// body the caller closes.
func get(ctx context.Context, t testing.TB, client *http.Client, url string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	return resp
}

// readAll reads and closes resp's body.
func readAll(t testing.TB, resp *http.Response) string {
	t.Helper()
	b, err := io.ReadAll(resp.Body)
	if cerr := resp.Body.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestServe checks that a request over HTTP/3 reaches the handler with
// the client's address and TLS state, that the response arrives, and
// that a handler can set write deadlines and flush, as a listener's
// stream does.
func TestServe(t *testing.T) {
	f := newFixture(t)
	ln, err := f.endpoint.Listen()
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(context.Background(), ServerOptions{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 3 || r.TLS == nil || r.TLS.ServerName != testName {
			t.Errorf("the request came as %s with TLS state %+v", r.Proto, r.TLS)
		}
		if _, err := net.ResolveUDPAddr("udp", r.RemoteAddr); err != nil {
			t.Errorf("RemoteAddr %q is not an address: %v", r.RemoteAddr, err)
		}
		rc := http.NewResponseController(w)
		if err := rc.EnableFullDuplex(); err != nil {
			t.Errorf("EnableFullDuplex: %v", err)
		}
		if err := rc.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
			t.Errorf("SetWriteDeadline: %v", err)
		}
		for _, line := range []string{"one\n", "two\n"} {
			if _, err := io.WriteString(w, line); err != nil {
				t.Error(err)
			}
			if err := rc.Flush(); err != nil {
				t.Errorf("Flush: %v", err)
			}
		}
	}), MaxHeaderBytes: 8 << 10, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second})
	wait := serve(t, ln, srv)
	defer wait()
	defer func() {
		if err := ln.Close(); err != nil {
			t.Error(err)
		}
	}()

	client := h3test.Client(t, f.pool, testName)
	resp := get(context.Background(), t, client, f.url+"/live")
	if resp.ProtoMajor != 3 {
		t.Errorf("the response came as %s", resp.Proto)
	}
	if got := readAll(t, resp); got != "one\ntwo\n" {
		t.Errorf("the body is %q", got)
	}
	if err := srv.Close(); err != nil {
		t.Error(err)
	}
}

// TestWriteTimeout checks that a response its client does not read ends
// after the server's write timeout, and that a handler which sets its
// own deadline is not held to that.
func TestWriteTimeout(t *testing.T) {
	f := newFixture(t)
	ln, err := f.endpoint.Listen()
	if err != nil {
		t.Fatal(err)
	}
	stalled := make(chan error, 1)
	const timeout = 300 * time.Millisecond
	srv := NewServer(context.Background(), ServerOptions{WriteTimeout: timeout, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/stream" {
			if err := http.NewResponseController(w).SetWriteDeadline(time.Time{}); err != nil {
				t.Errorf("SetWriteDeadline: %v", err)
			}
			time.Sleep(2 * timeout)
			if _, err := io.WriteString(w, "late"); err != nil {
				t.Errorf("a write after the timeout by a handler without a deadline: %v", err)
			}
			return
		}
		b := make([]byte, 64<<10)
		for {
			if _, err := w.Write(b); err != nil {
				stalled <- err
				return
			}
		}
	})})
	wait := serve(t, ln, srv)
	defer wait()
	defer func() {
		if err := errors.Join(srv.Close(), ln.Close()); err != nil {
			t.Error(err)
		}
	}()
	client := h3test.Client(t, f.pool, testName)
	resp := get(context.Background(), t, client, f.url+"/page")
	defer func() { _ = resp.Body.Close() }() // Never read.
	select {
	case err := <-stalled:
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("the response that is not read ended with %v, want a deadline that passed", err)
		}
	case <-time.After(10 * time.Second):
		t.Error("the response that is not read did not end")
	}
	resp = get(context.Background(), t, client, f.url+"/stream")
	if got := readAll(t, resp); got != "late" {
		t.Errorf("the handler with its own deadline sent %q, want late", got)
	}
}

// TestQuietResponse checks that a response which sends nothing for longer
// than the idle timeout keeps its connection while its client is there,
// and that a connection without a request is still closed.
func TestQuietResponse(t *testing.T) {
	f := newFixture(t)
	const idle = time.Second
	f.endpoint.idle = idle
	ln, err := f.endpoint.Listen()
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(context.Background(), ServerOptions{IdleTimeout: idle, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for i, part := range []string{"before", " and after"} {
			time.Sleep(time.Duration(i) * 5 * idle / 2)
			if _, err := io.WriteString(w, part); err != nil {
				t.Errorf("writing %q: %v", part, err)
			}
			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Errorf("Flush: %v", err)
			}
		}
	})})
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		c, err := ln.Accept(context.Background())
		if err != nil {
			t.Errorf("Accept: %v", err)
			return
		}
		_ = srv.ServeConn(c) // Ends with the idle timeout.
	}()
	resp := get(context.Background(), t, h3test.Client(t, f.pool, testName), f.url+"/") //nolint:bodyclose // readAll closes it.
	if got := readAll(t, resp); got != "before and after" {
		t.Errorf("the response is %q, want both parts", got)
	}
	select {
	case <-ended:
	case <-time.After(10 * idle):
		t.Error("the connection without a request stayed open")
	}
	if err := errors.Join(srv.Close(), ln.Close()); err != nil {
		t.Error(err)
	}
}

// TestListenerCloseKeepsConnections checks that closing a listener
// keeps a stream going on a connection it accepted, that no new
// connection is accepted, and that the endpoint can listen again.
func TestListenerCloseKeepsConnections(t *testing.T) {
	f := newFixture(t)
	ln, err := f.endpoint.Listen()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.endpoint.Listen(); err == nil {
		t.Error("a second Listen while the first listener accepts succeeded")
	}
	release := make(chan struct{})
	srv := NewServer(context.Background(), ServerOptions{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := io.WriteString(w, "first\n"); err != nil {
			t.Error(err)
		}
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Error(err)
		}
		<-release
		if _, err := io.WriteString(w, "second\n"); err != nil {
			t.Error(err)
		}
	})})
	wait := serve(t, ln, srv)

	client := h3test.Client(t, f.pool, testName)
	resp := get(context.Background(), t, client, f.url+"/")
	r := bufio.NewReader(resp.Body)
	if line, err := r.ReadString('\n'); err != nil || line != "first\n" {
		t.Fatalf("the first line is %q, %v", line, err)
	}
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}

	// A new client gets no connection.
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.url+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := h3test.Client(t, f.pool, testName).Do(req); err == nil {
		_ = resp.Body.Close() // Unexpected; reported below.
		t.Error("a new connection was served after the listener closed")
	}

	close(release)
	if rest, err := io.ReadAll(r); err != nil || string(rest) != "second\n" {
		t.Errorf("the rest of the stream is %q, %v", rest, err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Error(err)
	}

	ln2, err := f.endpoint.Listen()
	if err != nil {
		t.Fatalf("listening again: %v", err)
	}
	srv2 := NewServer(context.Background(), ServerOptions{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "again") // A failure shows in the body checked below.
	})})
	wait2 := serve(t, ln2, srv2)
	again := get(context.Background(), t, h3test.Client(t, f.pool, testName), f.url+"/")
	defer func() { _ = again.Body.Close() }() // readAll closed it; this covers a failure before.
	if got := readAll(t, again); got != "again" {
		t.Errorf("after listening again the body is %q", got)
	}
	if err := ln2.Close(); err != nil {
		t.Error(err)
	}
	for _, s := range []*Server{srv, srv2} {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	}
	wait()
	wait2()
}

// TestBaseContext checks that ending a server's BaseContext ends the
// context of a request under way, as Skywave's shutdown needs to end
// listeners' streams.
func TestBaseContext(t *testing.T) {
	f := newFixture(t)
	ln, err := f.endpoint.Listen()
	if err != nil {
		t.Fatal(err)
	}
	base, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	srv := NewServer(base, ServerOptions{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Error(err)
		}
		<-r.Context().Done()
		close(ended)
	})})
	wait := serve(t, ln, srv)
	resp := get(context.Background(), t, h3test.Client(t, f.pool, testName), f.url+"/")
	cancel()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the request's context did not end with the base context")
	}
	_ = resp.Body.Close() // The stream was ended by the server.
	if err := ln.Close(); err != nil {
		t.Error(err)
	}
	if err := srv.Close(); err != nil {
		t.Error(err)
	}
	wait()
}

// TestRefuse checks that a refused connection serves no request.
func TestRefuse(t *testing.T) {
	f := newFixture(t)
	ln, err := f.endpoint.Listen()
	if err != nil {
		t.Fatal(err)
	}
	refused := make(chan net.Addr, 1)
	go func() {
		for {
			c, err := ln.Accept(context.Background())
			if err != nil {
				return // The listener closed.
			}
			select {
			case refused <- c.RemoteAddr():
			default:
			}
			c.Refuse()
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.url+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := h3test.Client(t, f.pool, testName).Do(req); err == nil {
		_ = resp.Body.Close() // Unexpected; reported below.
		t.Error("a refused connection was served")
	}
	if addr := <-refused; addr == nil {
		t.Error("the refused connection had no remote address")
	}
	if err := ln.Close(); err != nil {
		t.Error(err)
	}
}

// TestShutdown checks that Shutdown lets a request under way finish and
// returns once its client has gone, and that Close ends the rest.
func TestShutdown(t *testing.T) {
	f := newFixture(t)
	ln, err := f.endpoint.Listen()
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	srv := NewServer(context.Background(), ServerOptions{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Error(err)
		}
		<-release
		_, _ = io.WriteString(w, "done") // A failure shows in the body checked below.
	})})
	wait := serve(t, ln, srv)
	client := h3test.Client(t, f.pool, testName)
	resp := get(context.Background(), t, client, f.url+"/")
	defer func() { _ = resp.Body.Close() }() // readAll closes it; this covers a failure before.
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	shut := make(chan error, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	go func() { shut <- srv.Shutdown(ctx) }()
	close(release)
	if got := readAll(t, resp); got != "done" {
		t.Errorf("the request under way ended with %q", got)
	}
	// The client keeps its idle connection; Shutdown waits for it until
	// ctx ends, and then closes it.
	if err := <-shut; err != nil && !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Shutdown: %v", err)
	}
	if err := srv.Close(); err != nil {
		t.Error(err)
	}
	wait()
}

// TestEndpointCloseEndsConnections checks that closing the endpoint
// ends a connection whose stream is under way.
func TestEndpointCloseEndsConnections(t *testing.T) {
	f := newFixture(t)
	ln, err := f.endpoint.Listen()
	if err != nil {
		t.Fatal(err)
	}
	conns := make(chan *Conn, 1)
	go func() {
		c, err := ln.Accept(context.Background())
		if err != nil {
			t.Errorf("Accept: %v", err)
			return
		}
		conns <- c
		srv := NewServer(context.Background(), ServerOptions{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Error(err)
			}
			<-r.Context().Done()
		})})
		_ = srv.ServeConn(c) // Ends with the endpoint, with an error or none.
	}()
	resp := get(context.Background(), t, h3test.Client(t, f.pool, testName), f.url+"/")
	defer func() { _ = resp.Body.Close() }() // Ended by the server.
	c := <-conns
	if err := f.endpoint.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-c.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the connection did not end with its endpoint")
	}
	if _, err := ln.Accept(context.Background()); !errors.Is(err, ErrClosed) {
		t.Errorf("Accept after Close returned %v, want ErrClosed", err)
	}
}

func TestAltSvc(t *testing.T) {
	if got, want := AltSvc(8443, 24*time.Hour), `h3=":8443"; ma=86400`; got != want {
		t.Errorf("AltSvc = %q, want %q", got, want)
	}
}

func TestNetwork(t *testing.T) {
	for addr, want := range map[string]string{
		"0.0.0.0:443": "udp4", "[::]:443": "udp6", "[2001:db8::1]:443": "udp6",
		":443": "udp", "stream.example.com:443": "udp", "bad": "udp",
	} {
		if got := Network(addr); got != want {
			t.Errorf("Network(%q) = %q, want %q", addr, got, want)
		}
	}
}

func TestHandshakeTimeout(t *testing.T) {
	f := newFixture(t)
	f.endpoint.SetHandshakeTimeout(3 * time.Second)
	if got := f.endpoint.config().HandshakeIdleTimeout; got != 3*time.Second {
		t.Errorf("a new connection's handshake timeout is %v, want 3s", got)
	}
}

func TestReceiveBuffer(t *testing.T) {
	f := newFixture(t)
	size, ok := f.endpoint.ReceiveBuffer()
	if ok && size <= 0 {
		t.Errorf("the receive buffer is reported as %d bytes", size)
	}
	if strings.TrimSpace(os.Getenv("QUIC_GO_DISABLE_RECEIVE_BUFFER_WARNING")) == "" {
		t.Error("quic-go's own buffer warning was not turned off")
	}
}
