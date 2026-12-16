// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package httpstream

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/stream"
)

// responseConn lets a listener's stream be written through net/http's
// ResponseWriter, for a request whose connection cannot be taken over,
// as an HTTP/2 stream's cannot: it is the net.Conn the listener writes
// to. Writes go to the response, and flush sends what they wrote.
//
// Over HTTP/2 a write deadline that passes resets the stream even while
// nothing is being written, so the deadline a write sets must not pass
// while the listener waits for audio, as it does when the source has
// left within reconnect_grace. Clearing it after every write would cost
// two more allocations per write, so a wait that lasts half of what is
// left of the deadline clears it instead: see quiet and settle.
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
	// deadline is the write deadline set last, zero when there is none.
	deadline time.Time

	// timer is what quiet returns the channel of, made by its first
	// call and reset by the others. Only the listener's goroutine uses
	// it.
	timer *time.Timer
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
	c.deadline = t
	return nil
}

// quiet returns a channel that delivers once half of what is left of
// the write deadline has passed, or nil when there is no deadline. The
// listener calls it before it waits for audio, and settle when the
// channel delivers.
func (c *responseConn) quiet() <-chan time.Time {
	c.mu.Lock()
	deadline := c.deadline
	c.mu.Unlock()
	if deadline.IsZero() {
		return nil
	}
	d := time.Until(deadline) / 2
	if c.timer == nil {
		c.timer = time.NewTimer(d)
	} else {
		c.timer.Reset(d)
	}
	return c.timer.C
}

// settle clears the write deadline while the listener waits for audio;
// the next write sets one again.
func (c *responseConn) settle() error { return c.SetWriteDeadline(time.Time{}) }

// streamCSP is the Content-Security-Policy of a stream response. A
// browser that opens a stream shows it in a player page of its own, which
// this policy applies to as well: media-src lets that player load the
// stream, and everything else is refused, so that nothing in the bytes
// runs, loads or submits anything, whatever they are. There is no sandbox
// directive because it gives the player page an opaque origin, which makes
// its request for the stream cross-origin, and forbids it to start playing.
const streamCSP = "default-src 'none'; media-src 'self'; form-action 'none'; base-uri 'none'"

// exposedHeaders are the headers of a stream response that scripts on
// other sites' pages may read.
const exposedHeaders = "Content-Type, icy-metaint, icy-br, ice-audio-info, icy-description, icy-genre, icy-name, icy-pub, icy-samplerate, icy-channels, icy-url, Skywave-Timeline, Skywave-Position"

// ServeOptions answers an OPTIONS request for a mount: a browser's CORS
// preflight request (Fetch Standard, section 3.3), which asks whether a
// page of another site may send a listener's request with the header
// Icy-MetaData. Any page may, as it may without that header.
func ServeOptions(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Allow-Methods", http.MethodGet+", "+http.MethodHead)
	h.Set("Access-Control-Allow-Headers", "Icy-MetaData")
	h.Set("Access-Control-Max-Age", "3600")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// place is where a listener's stream starts on its mount's timeline: the
// timeline's name and the position of the first audio on it. The zero
// place is unknown.
type place struct {
	timeline string
	position time.Duration
}

// placeOf returns where rd, a new reader of m's stream, starts, or the
// zero place when that cannot be said or m keeps no song log, which is
// what a player uses it with.
func placeOf(m *mount.Mount, rd *stream.Reader) place {
	if rd == nil || m.Config().SongLog == 0 {
		return place{}
	}
	position, ok := rd.Position()
	if !ok {
		return place{}
	}
	return place{timeline: m.Output().TimelineID(), position: position}
}

// header is one header line of a response.
type header struct{ name, value string }

// streamHeaders returns the header lines of a stream of contentType that
// info describes, after the status line and before Date, in the order
// they are sent: the server's name, the content type, the stream information that is
// known, then the cache and cross-origin headers, with icy-metaint when
// metaint is positive and where the stream starts when at says it.
func streamHeaders(contentType string, info meta.StreamInfo, metaint int, at place) []header {
	if !validHeaderValue(contentType) {
		contentType = "application/octet-stream"
	}
	h := make([]header, 0, 22)
	// A connection taken over does not send the Server header that the
	// server sets on every response, so it is written here as well.
	h = append(h, header{"Server", "Skywave"}, header{"Content-Type", contentType})
	if info.Bitrate > 0 {
		h = append(h, header{"icy-br", strconv.Itoa(info.Bitrate)})
	}
	if audio := info.AudioInfo(); audio != "" {
		h = append(h, header{"ice-audio-info", audio})
	}
	for _, f := range []header{
		{"icy-description", info.Description}, {"icy-genre", info.Genre}, {"icy-name", info.Name}, {"icy-pub", info.Public},
	} {
		if f.value != "" && validHeaderValue(f.value) {
			h = append(h, f)
		}
	}
	if info.SampleRate > 0 {
		h = append(h, header{"icy-samplerate", strconv.Itoa(info.SampleRate)})
	}
	if info.Channels > 0 {
		h = append(h, header{"icy-channels", strconv.Itoa(info.Channels)})
	}
	if info.URL != "" && validHeaderValue(info.URL) {
		h = append(h, header{"icy-url", info.URL})
	}
	h = append(h, header{"Accept-Ranges", "none"}, header{"X-Content-Type-Options", "nosniff"},
		header{"Content-Security-Policy", streamCSP})
	if metaint > 0 {
		h = append(h, header{"icy-metaint", strconv.Itoa(metaint)})
	}
	if at.timeline != "" {
		h = append(h, header{"Skywave-Timeline", at.timeline},
			header{"Skywave-Position", strconv.FormatFloat(at.position.Seconds(), 'f', 3, 64)})
	}
	return append(h, header{"Cache-Control", "max-age=0, no-cache, no-store"}, header{"Pragma", "no-cache"},
		header{"Access-Control-Allow-Origin", "*"}, header{"Access-Control-Expose-Headers", exposedHeaders})
}

// writeStreamHeader sends the response head of a stream of contentType
// that info describes, with icy-metaint when metaint is positive,
// through w, for a request whose connection is not taken over.
func writeStreamHeader(w http.ResponseWriter, contentType string, info meta.StreamInfo, metaint int, at place) {
	for _, f := range streamHeaders(contentType, info, metaint, at) {
		w.Header().Set(f.name, f.value)
	}
	w.Header().Set("Expires", time.Now().UTC().Format(http.TimeFormat))
	w.WriteHeader(http.StatusOK)
}

// responseHead returns the response head for a stream of contentType
// that info describes, announcing ICY metadata every metaint bytes
// unless metaint is 0, and with an Alt-Svc header of altSvc unless it is
// empty.
func responseHead(r *http.Request, contentType string, info meta.StreamInfo, metaint int, at place, altSvc string) []byte {
	proto := "HTTP/1.0"
	if r.ProtoAtLeast(1, 1) {
		proto = "HTTP/1.1"
	}
	b := make([]byte, 0, 768)
	b = append(b, proto...)
	b = append(b, " 200 OK\r\n"...)
	for _, f := range streamHeaders(contentType, info, metaint, at) {
		b = append(b, f.name...)
		b = append(b, ": "...)
		b = append(b, f.value...)
		b = append(b, "\r\n"...)
	}
	if altSvc != "" && validHeaderValue(altSvc) {
		b = append(b, "Alt-Svc: "...)
		b = append(b, altSvc...)
		b = append(b, "\r\n"...)
	}
	now := time.Now().UTC()
	b = append(b, "Connection: close\r\nDate: "...)
	b = now.AppendFormat(b, http.TimeFormat)
	b = append(b, "\r\nExpires: "...)
	b = now.AppendFormat(b, http.TimeFormat)
	b = append(b, "\r\n\r\n"...)
	return b
}

// validHeaderValue reports whether v can be written into a header line
// as it is: no control characters, which could end the line early.
func validHeaderValue(v string) bool {
	for i := range len(v) {
		if c := v[i]; c < ' ' && c != '\t' || c == 0x7f {
			return false
		}
	}
	return true
}
