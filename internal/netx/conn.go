// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package netx

import (
	"errors"
	"fmt"
	"net"
	"time"
)

// ReadProxyHeader reads the PROXY header at the start of c, which must
// arrive before deadline, and returns a connection that reports the
// header's addresses as its own and reads what followed the header. When
// the header gives no addresses, the connection reports c's own.
func ReadProxyHeader(c net.Conn, deadline time.Time) (net.Conn, ProxyHeader, error) {
	if err := c.SetReadDeadline(deadline); err != nil {
		return nil, ProxyHeader{}, fmt.Errorf("could not set a deadline for the PROXY header: %w", err)
	}
	buf := make([]byte, 0, 256)
	for {
		if len(buf) == cap(buf) {
			buf = append(buf, make([]byte, min(cap(buf), MaxProxyHeader))...)[:len(buf)]
		}
		n, err := c.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		h, size, perr := ParseProxyHeader(buf)
		switch {
		case perr == nil:
			if err := c.SetReadDeadline(time.Time{}); err != nil {
				return nil, ProxyHeader{}, fmt.Errorf("could not clear the deadline after the PROXY header: %w", err)
			}
			pc := &ProxyConn{Conn: c, Header: h}
			if rest := buf[size:]; len(rest) > 0 {
				// Keep only what followed the header, not the buffer.
				pc.rest = append([]byte(nil), rest...)
			}
			return pc, h, nil
		case !errors.Is(perr, ErrProxyIncomplete):
			return nil, ProxyHeader{}, perr
		case err != nil:
			return nil, ProxyHeader{}, fmt.Errorf("the connection ended before its PROXY header was complete: %w", err)
		}
	}
}

// ProxyConn is a connection that started with a PROXY header.
type ProxyConn struct {
	net.Conn
	// Header is the connection's PROXY header.
	Header ProxyHeader
	// rest is what was read after the header and not yet returned.
	rest []byte
}

// Read returns what followed the header first, then reads from the
// connection.
func (c *ProxyConn) Read(b []byte) (int, error) {
	if len(c.rest) > 0 {
		n := copy(b, c.rest)
		c.rest = c.rest[n:]
		if len(c.rest) == 0 {
			c.rest = nil
		}
		return n, nil
	}
	return c.Conn.Read(b)
}

// RemoteAddr returns the client's address from the header, or the
// connection's own when the header gives none.
func (c *ProxyConn) RemoteAddr() net.Addr {
	if c.Header.Proxied() {
		return net.TCPAddrFromAddrPort(c.Header.Source)
	}
	return c.Conn.RemoteAddr()
}

// LocalAddr returns the address the client connected to, from the
// header, or the connection's own when the header gives none.
func (c *ProxyConn) LocalAddr() net.Addr {
	if c.Header.Proxied() {
		return net.TCPAddrFromAddrPort(c.Header.Destination)
	}
	return c.Conn.LocalAddr()
}

// NetConn returns the underlying connection. Writes may go to it
// directly, so that net.Buffers reaches the socket's vectored write;
// reads must go through c.
func (c *ProxyConn) NetConn() net.Conn { return c.Conn }

// WriteConn returns the connection to write c's data to: for a
// ProxyConn or a CountedConn, the connection under it, looking through
// both, so that net.Buffers reaches the socket's vectored write;
// otherwise c itself.
func WriteConn(c net.Conn) net.Conn {
	for {
		switch v := c.(type) {
		case *ProxyConn:
			c = v.Conn
		case *CountedConn:
			c = v.Conn
		default:
			return c
		}
	}
}

// SocketConn returns the TCP connection under c, looking through TLS and
// PROXY connections, or nil when there is none.
func SocketConn(c net.Conn) *net.TCPConn {
	for {
		switch v := c.(type) {
		case *net.TCPConn:
			return v
		case interface{ NetConn() net.Conn }:
			c = v.NetConn()
		default:
			return nil
		}
	}
}
