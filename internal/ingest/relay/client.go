// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package relay

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Limits of a response head from an upstream server.
const (
	// maxHeadBytes is the most bytes a response head may take.
	maxHeadBytes = 16 << 10
	// maxHeadLines is the most lines it may have, the status line
	// included.
	maxHeadLines = 100
	// maxRedirects is how many redirects a request follows.
	maxRedirects = 5
	// MaxMetaint is the largest icy-metaint accepted.
	MaxMetaint = 1 << 20
	// headReadSize is the size of the buffered reader in front of the
	// connection.
	headReadSize = 4096
)

// StatusError reports an upstream that answered with a status other
// than 200.
type StatusError struct {
	// Code is the status code and Status the status line's text.
	Code   int
	Status string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("the upstream answered with status %d %s", e.Code, e.Status)
}

// Head is a response head: the protocol of its status line, such as
// HTTP/1.0 or ICY, its status code and reason, and its header fields
// with canonical names.
type Head struct {
	Proto  string
	Code   int
	Reason string
	Header http.Header
}

// ReadHead reads a response head from br: a status line in the form
// "HTTP/1.x code reason" or, as Shoutcast servers send it, "ICY code
// reason", header lines, and an empty line, at most maxHeadBytes and
// maxHeadLines in all, lines ending in "\r\n" or "\n".
func ReadHead(br *bufio.Reader) (Head, error) {
	total := 0
	next := func() (string, error) {
		line, err := readLine(br, maxHeadBytes-total)
		total += len(line) + 1
		return line, err
	}
	status, err := next()
	if err != nil {
		return Head{}, fmt.Errorf("could not read the status line: %w", err)
	}
	proto, rest, _ := strings.Cut(status, " ")
	if proto != "ICY" && proto != "HTTP/1.0" && proto != "HTTP/1.1" {
		return Head{}, fmt.Errorf("the status line %.40q is not an HTTP/1 or ICY status line", status)
	}
	codeText, reason, _ := strings.Cut(rest, " ")
	code, err := strconv.Atoi(codeText)
	if err != nil || len(codeText) != 3 || code < 100 {
		return Head{}, fmt.Errorf("the status line %.40q has no status code", status)
	}
	h := Head{Proto: proto, Code: code, Reason: reason, Header: make(http.Header)}
	for n := 1; ; n++ {
		if n == maxHeadLines {
			return Head{}, errors.New("the response head has too many lines")
		}
		line, err := next()
		if err != nil {
			return Head{}, fmt.Errorf("could not read the response head: %w", err)
		}
		if line == "" {
			return h, nil
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok || name == "" || strings.ContainsAny(name, " \t") {
			// Shoutcast servers send nothing malformed that matters;
			// skip what cannot be a header field.
			continue
		}
		h.Header.Add(textproto.CanonicalMIMEHeaderKey(name), strings.TrimSpace(value))
	}
}

// readLine reads one line of at most limit bytes, its end included,
// and returns it without its "\n" or "\r\n". A line with a control
// character other than a tab is an error.
func readLine(br *bufio.Reader, limit int) (string, error) {
	var line []byte
	for {
		chunk, err := br.ReadSlice('\n')
		if len(line)+len(chunk) > limit {
			return "", errors.New("the response head is too large")
		}
		line = append(line, chunk...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			return "", err
		}
		line = line[:len(line)-1]
		if n := len(line); n > 0 && line[n-1] == '\r' {
			line = line[:n-1]
		}
		for _, c := range line {
			if c < 0x20 && c != '\t' || c == 0x7f {
				return "", errors.New("the response head holds control characters")
			}
		}
		return string(line), nil
	}
}

// Request is what Open asks an upstream for.
type Request struct {
	// URL is the stream's absolute http or https URL.
	URL *url.URL
	// User and Password, when User is set, are sent in Basic auth, only
	// to URL's own scheme, host and port.
	User, Password string
	// UserAgent is sent as User-Agent.
	UserAgent string
	// ICY asks for ICY metadata blocks with Icy-MetaData: 1.
	ICY bool
	// Timeout bounds connecting, the TLS handshake and the response
	// head, for each redirect again.
	Timeout time.Duration
	// Dial, when set, opens connections in place of a net.Dialer.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
	// TLS, when set, is the base TLS configuration; ServerName is set
	// from the URL.
	TLS *tls.Config
	// Redirect, when set, is asked about each redirect's URL before it
	// is followed, and an error from it ends the request.
	Redirect func(next *url.URL) error
}

// Response is an upstream's answer whose body is the stream.
type Response struct {
	// Conn is the connection; the caller closes it and sets its read
	// deadlines.
	Conn net.Conn
	// Body reads the stream, after the head, with any chunked encoding
	// removed.
	Body io.Reader
	// Head is the response head.
	Head Head
	// URL is the URL that answered, after redirects.
	URL *url.URL
	// Metaint is the icy-metaint header's value, or 0 without ICY
	// metadata.
	Metaint int
}

// Open sends req and returns the response once its head has arrived
// with status 200, following redirects. A redirect to another scheme,
// host or port drops the credentials.
func Open(ctx context.Context, req Request) (*Response, error) {
	u := req.URL
	sendAuth := req.User != ""
	for range maxRedirects + 1 {
		resp, err := open(ctx, req, u, sendAuth)
		var redirect *redirectError
		if !errors.As(err, &redirect) {
			return resp, err
		}
		next, err := u.Parse(redirect.location)
		if err != nil || next.Scheme != "http" && next.Scheme != "https" || next.Host == "" {
			return nil, fmt.Errorf("the upstream redirected to %.200q, which is not an http or https URL", redirect.location)
		}
		next.User = nil
		if req.Redirect != nil {
			if err := req.Redirect(next); err != nil {
				return nil, err
			}
		}
		if next.Scheme != u.Scheme || next.Host != u.Host {
			sendAuth = false
		}
		u = next
	}
	return nil, fmt.Errorf("the upstream redirected more than %d times", maxRedirects)
}

// redirectError is a redirect to location.
type redirectError struct{ location string }

func (e *redirectError) Error() string { return "redirected to " + e.location }

// open sends req for u once.
func open(ctx context.Context, req Request, u *url.URL, sendAuth bool) (*Response, error) {
	ctx, cancel := context.WithTimeout(ctx, req.Timeout)
	defer cancel()
	host := u.Host
	if u.Port() == "" {
		port := "80"
		if u.Scheme == "https" {
			port = "443"
		}
		host = net.JoinHostPort(u.Hostname(), port)
	}
	dial := req.Dial
	if dial == nil {
		var d net.Dialer
		dial = d.DialContext
	}
	conn, err := dial(ctx, "tcp", host)
	if err != nil {
		return nil, fmt.Errorf("could not connect: %w", err)
	}
	ok := false
	defer func() {
		if !ok {
			_ = conn.Close() // Failed; the error says why.
		}
	}()
	if u.Scheme == "https" {
		conf := &tls.Config{MinVersion: tls.VersionTLS12}
		if req.TLS != nil {
			conf = req.TLS.Clone()
		}
		conf.ServerName = u.Hostname()
		conf.NextProtos = []string{"http/1.1"}
		tc := tls.Client(conn, conf)
		if err := tc.HandshakeContext(ctx); err != nil {
			return nil, fmt.Errorf("the TLS handshake failed: %w", err)
		}
		conn = tc
	}
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return nil, fmt.Errorf("could not set a deadline: %w", err)
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })
	defer stop()
	var b strings.Builder
	target := u.RequestURI()
	fmt.Fprintf(&b, "GET %s HTTP/1.0\r\nHost: %s\r\n", target, u.Host)
	if req.UserAgent != "" {
		fmt.Fprintf(&b, "User-Agent: %s\r\n", req.UserAgent)
	}
	if req.ICY {
		b.WriteString("Icy-MetaData: 1\r\n")
	}
	if sendAuth {
		cred := base64.StdEncoding.EncodeToString([]byte(req.User + ":" + req.Password))
		fmt.Fprintf(&b, "Authorization: Basic %s\r\n", cred)
	}
	b.WriteString("Accept: */*\r\n\r\n")
	if _, err := io.WriteString(conn, b.String()); err != nil {
		return nil, fmt.Errorf("could not send the request: %w", err)
	}
	br := bufio.NewReaderSize(conn, headReadSize)
	head, err := ReadHead(br)
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("no response head arrived within %s", req.Timeout)
		}
		return nil, err
	}
	switch head.Code {
	case http.StatusOK:
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		if loc := head.Header.Get("Location"); loc != "" {
			return nil, &redirectError{location: loc}
		}
		return nil, &StatusError{Code: head.Code, Status: head.Reason}
	default:
		return nil, &StatusError{Code: head.Code, Status: head.Reason}
	}
	resp := &Response{Conn: conn, Head: head, URL: u}
	var body io.Reader = br
	switch te := strings.ToLower(head.Header.Get("Transfer-Encoding")); te {
	case "":
	case "chunked":
		body = httputil.NewChunkedReader(br)
	default:
		return nil, fmt.Errorf("the response uses the transfer encoding %.40q, which Skywave cannot read", te)
	}
	if cl := head.Header.Get("Content-Length"); cl != "" && body == io.Reader(br) {
		n, err := strconv.ParseInt(cl, 10, 64)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("the response's Content-Length %.40q is not a length", cl)
		}
		body = io.LimitReader(br, n)
	}
	resp.Body = body
	if mi := head.Header.Get("Icy-Metaint"); mi != "" && req.ICY {
		n, err := strconv.Atoi(mi)
		if err != nil || n < 1 || n > MaxMetaint {
			return nil, fmt.Errorf("the response's icy-metaint %.40q is not a number between 1 and %d", mi, MaxMetaint)
		}
		resp.Metaint = n
	}
	// The caller sets read deadlines from now on.
	if err := conn.SetDeadline(time.Time{}); err != nil {
		return nil, fmt.Errorf("could not clear the deadline: %w", err)
	}
	ok = true
	return resp, nil
}

// Redacted returns u without its user information, query or fragment,
// for logs.
func Redacted(u *url.URL) string {
	c := *u
	c.User, c.RawQuery, c.Fragment, c.ForceQuery = nil, "", "", false
	return c.String()
}
