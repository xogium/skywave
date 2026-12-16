// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package relay

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/netx"
)

// rawServer answers each connection with the reply that answer returns
// for the request head it read, then closes it.
type rawServer struct {
	addr     string
	mu       sync.Mutex
	requests []string
}

func newRawServer(t *testing.T, answer func(n int, request string) string) *rawServer {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &rawServer{addr: ln.Addr().String()}
	var wg sync.WaitGroup
	wg.Go(func() {
		for n := 0; ; n++ {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			br := bufio.NewReader(c)
			var req strings.Builder
			for {
				line, err := br.ReadString('\n')
				req.WriteString(line)
				if err != nil || line == "\r\n" {
					break
				}
			}
			s.mu.Lock()
			s.requests = append(s.requests, req.String())
			s.mu.Unlock()
			_, _ = io.WriteString(c, answer(n, req.String()))
			_ = c.Close()
		}
	})
	t.Cleanup(func() { _ = ln.Close(); wg.Wait() })
	return s
}

func (s *rawServer) request(i int) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i >= len(s.requests) {
		return ""
	}
	return s.requests[i]
}

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func openBody(t *testing.T, req Request) (*Response, string) {
	t.Helper()
	if req.Timeout == 0 {
		req.Timeout = 5 * time.Second
	}
	resp, err := Open(context.Background(), req)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer resp.Conn.Close() //nolint:errcheck // Test connection.
	body, _ := io.ReadAll(resp.Body)
	return resp, string(body)
}

func TestOpenICYStatusLine(t *testing.T) {
	s := newRawServer(t, func(int, string) string {
		return "ICY 200 OK\r\nicy-name:Test\r\ncontent-type:audio/mpeg\r\nicy-metaint:8192\r\n\r\nAUDIO"
	})
	resp, body := openBody(t, Request{URL: mustURL(t, "http://"+s.addr+"/;stream.mp3?x=1"), User: "relay", Password: "pw", UserAgent: "Skywave", ICY: true})
	if resp.Head.Proto != "ICY" || resp.Metaint != 8192 || resp.Head.Header.Get("Content-Type") != "audio/mpeg" || body != "AUDIO" {
		t.Errorf("response = %+v with body %q", resp.Head, body)
	}
	req := s.request(0)
	for _, want := range []string{"GET /;stream.mp3?x=1 HTTP/1.0\r\n", "Host: " + s.addr + "\r\n", "Icy-MetaData: 1\r\n", "User-Agent: Skywave\r\n", "Authorization: Basic cmVsYXk6cHc=\r\n"} {
		if !strings.Contains(req, want) {
			t.Errorf("the request lacks %q:\n%s", want, req)
		}
	}
}

func TestOpenBodies(t *testing.T) {
	for name, tt := range map[string]struct{ reply, body string }{
		"until close":    {"HTTP/1.0 200 OK\r\n\r\nabcdef", "abcdef"},
		"content length": {"HTTP/1.1 200 OK\r\nContent-Length: 3\r\n\r\nabcdef", "abc"},
		"chunked":        {"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n3\r\nabc\r\n2\r\nde\r\n0\r\n\r\n", "abcde"},
		"bare line ends": {"HTTP/1.0 200 OK\nX: y\n\nab", "ab"},
	} {
		s := newRawServer(t, func(int, string) string { return tt.reply })
		_, body := openBody(t, Request{URL: mustURL(t, "http://"+s.addr+"/live")})
		if body != tt.body {
			t.Errorf("%s: body = %q, want %q", name, body, tt.body)
		}
	}
}

func TestOpenRedirects(t *testing.T) {
	other := newRawServer(t, func(int, string) string { return "HTTP/1.0 200 OK\r\n\r\nother" })
	s := newRawServer(t, func(n int, _ string) string {
		if n == 0 {
			return "HTTP/1.0 302 Found\r\nLocation: /next\r\n\r\n"
		}
		return "HTTP/1.0 301 Moved\r\nLocation: http://" + other.addr + "/there\r\n\r\n"
	})
	resp, body := openBody(t, Request{URL: mustURL(t, "http://"+s.addr+"/live"), User: "relay", Password: "pw"})
	if body != "other" || resp.URL.Host != other.addr {
		t.Errorf("after redirects the body is %q from %s", body, resp.URL)
	}
	if !strings.Contains(s.request(1), "GET /next HTTP/1.0") || !strings.Contains(s.request(1), "Authorization:") {
		t.Errorf("a redirect on the same host did not keep the path or credentials:\n%s", s.request(1))
	}
	if strings.Contains(other.request(0), "Authorization:") {
		t.Errorf("a redirect to another host carried the credentials:\n%s", other.request(0))
	}

	loop := newRawServer(t, func(int, string) string { return "HTTP/1.0 302 Found\r\nLocation: /again\r\n\r\n" })
	if _, err := Open(context.Background(), Request{URL: mustURL(t, "http://"+loop.addr+"/"), Timeout: 5 * time.Second}); err == nil || !strings.Contains(err.Error(), "more than 5 times") {
		t.Errorf("a redirect loop gave %v", err)
	}
	ftp := newRawServer(t, func(int, string) string { return "HTTP/1.0 302 Found\r\nLocation: ftp://example.com/\r\n\r\n" })
	if _, err := Open(context.Background(), Request{URL: mustURL(t, "http://"+ftp.addr+"/"), Timeout: 5 * time.Second}); err == nil {
		t.Error("a redirect to ftp was followed")
	}
}

func TestOpenRefused(t *testing.T) {
	for name, tt := range map[string]struct {
		reply  string
		status int
	}{
		"unauthorized":   {"HTTP/1.0 401 Unauthorized\r\n\r\n", 401},
		"not found":      {"ICY 404 Resource Not Found\r\n\r\n", 404},
		"not http":       {"SSH-2.0-OpenSSH\r\n\r\n", 0},
		"bad metaint":    {"HTTP/1.0 200 OK\r\nicy-metaint: 0\r\n\r\n", 0},
		"bad encoding":   {"HTTP/1.1 200 OK\r\nTransfer-Encoding: gzip\r\n\r\n", 0},
		"head too large": {"HTTP/1.0 200 OK\r\n" + strings.Repeat("X-Pad: "+strings.Repeat("a", 200)+"\r\n", 90) + "\r\n", 0},
		"no head end":    {"HTTP/1.0 200 OK\r\nX: y\r\n", 0},
	} {
		s := newRawServer(t, func(int, string) string { return tt.reply })
		_, err := Open(context.Background(), Request{URL: mustURL(t, "http://"+s.addr+"/"), ICY: true, Timeout: 5 * time.Second})
		var se *StatusError
		switch {
		case err == nil:
			t.Errorf("%s: Open succeeded", name)
		case tt.status != 0 && (!errors.As(err, &se) || se.Code != tt.status):
			t.Errorf("%s: Open failed with %v, want status %d", name, err, tt.status)
		}
	}
}

func TestOpenTimeout(t *testing.T) {
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close() //nolint:errcheck // Test listener.
	go func() {
		c, err := ln.Accept()
		if err == nil {
			defer c.Close() //nolint:errcheck // Test connection.
			time.Sleep(2 * time.Second)
		}
	}()
	began := time.Now()
	_, err = Open(context.Background(), Request{URL: mustURL(t, "http://"+ln.Addr().String()+"/"), Timeout: 200 * time.Millisecond})
	if err == nil || time.Since(began) > time.Second {
		t.Errorf("a silent upstream gave %v after %s, want a timeout after 200ms", err, time.Since(began))
	}
}

func TestOpenTLS(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		reply := "secure without ICY"
		if r.Header.Get("Icy-MetaData") == "1" {
			reply = "secure 1"
		}
		_, _ = io.WriteString(w, reply)
	}))
	defer srv.Close()
	conf := srv.Client().Transport.(*http.Transport).TLSClientConfig //nolint:forcetypeassert // httptest's client has this transport.
	_, body := openBody(t, Request{URL: mustURL(t, srv.URL+"/live"), ICY: true, TLS: conf})
	if body != "secure 1" {
		t.Errorf("body = %q", body)
	}
	_, err := Open(context.Background(), Request{URL: mustURL(t, srv.URL+"/live"), Timeout: 5 * time.Second, TLS: &tls.Config{MinVersion: tls.VersionTLS12}})
	if err == nil || !strings.Contains(err.Error(), "TLS handshake failed") {
		t.Errorf("an untrusted certificate gave %v", err)
	}
}

func TestRedacted(t *testing.T) {
	if got := Redacted(mustURL(t, "https://user@example.com:8443/live?token=abc#x")); got != "https://example.com:8443/live" {
		t.Errorf("Redacted = %q", got)
	}
}

// FuzzReadHead checks that ReadHead never panics and never accepts a
// head over its limits.
func FuzzReadHead(f *testing.F) {
	for _, s := range []string{
		"HTTP/1.0 200 OK\r\n\r\n", "ICY 200 OK\r\nicy-metaint:8192\r\n\r\n", "HTTP/1.1 302 Found\nLocation: /x\n\n",
		"HTTP/1.1 999\r\n\r\n", "ICY 20\r\n", "HTTP/2 200\r\n\r\n", "HTTP/1.0 200 OK\r\n: x\r\nA B: c\r\n\r\n",
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		r := bytes.NewReader(data)
		br := bufio.NewReaderSize(r, headReadSize)
		h, err := ReadHead(br)
		if err != nil {
			return
		}
		if used := len(data) - r.Len() - br.Buffered(); used > maxHeadBytes {
			t.Fatalf("ReadHead accepted a head of %d bytes", used)
		}
		if h.Code < 100 || h.Code > 999 || h.Proto == "" {
			t.Fatalf("ReadHead accepted %+v", h)
		}
	})
}

// TestOpenRedirectToPrivate checks that a redirect from a public address
// to a private one is refused before connecting, since each connection,
// a redirect's included, goes through the dialer that judges the
// address it reaches.
func TestOpenRedirectToPrivate(t *testing.T) {
	inside := newRawServer(t, func(int, string) string { return "HTTP/1.0 200 OK\r\n\r\nsecret" })
	public := newRawServer(t, func(int, string) string {
		return "HTTP/1.0 302 Found\r\nLocation: http://" + inside.addr + "/secret\r\n\r\n"
	})
	var dests netx.Destinations
	// radio.example.com stands for the public address 192.0.2.10, which
	// the guard allows; the test server behind it is on this machine.
	dial := func(ctx context.Context, network, address string) (net.Conn, error) {
		if address == "radio.example.com:80" {
			if err := dests.Check("192.0.2.10:80"); err != nil {
				return nil, err
			}
			var d net.Dialer
			return d.DialContext(ctx, network, public.addr)
		}
		return dests.DialContext(ctx, network, address)
	}
	_, err := Open(context.Background(), Request{URL: mustURL(t, "http://radio.example.com/live"), Timeout: 5 * time.Second, Dial: dial})
	var refused *netx.DestinationError
	if !errors.As(err, &refused) || refused.Kind != "loopback" {
		t.Fatalf("a redirect to a private address gave %v, want a refusal", err)
	}
	if public.request(0) == "" {
		t.Error("the public upstream was not asked")
	}
	if got := inside.request(0); got != "" {
		t.Errorf("the private address was reached through a redirect:\n%s", got)
	}
}
