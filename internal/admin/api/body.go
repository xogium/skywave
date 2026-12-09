// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package api

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"
)

// maxBodyTime is how long any request body may take in all, however
// steadily it arrives.
const maxBodyTime = 60 * time.Second

// errBodyTimeout is returned by reading a request body that went
// without sending anything for server.request_body_timeout, or that
// took longer than maxBodyTime.
var errBodyTimeout = errors.New("the request body was not sent in time")

// limitBody makes reading r's body fail after max bytes, when it sends
// nothing for server.request_body_timeout, and once maxBodyTime has
// passed. Without it, a client could hold a connection and its
// goroutine open by sending a body one byte at a time.
func (s *Service) limitBody(w http.ResponseWriter, r *http.Request, max int64) {
	t := &timedBody{
		header: w.Header(),
		rc:     http.NewResponseController(w),
		body:   r.Body,
		idle:   s.settings.Load().bodyTimeout,
		end:    time.Now().Add(maxBodyTime),
	}
	r.Body = http.MaxBytesReader(w, t, max)
}

// timedBody is a request body whose every read must arrive before a
// deadline it moves forward before each one.
type timedBody struct {
	// header is the answer's, whose Connection: close the server set
	// in case the body went unread, and which is taken off once it has
	// been read to its end.
	header http.Header
	rc     *http.ResponseController
	body   io.ReadCloser
	idle   time.Duration
	end    time.Time
	done   bool
}

func (t *timedBody) Read(p []byte) (int, error) {
	if t.done {
		return t.body.Read(p)
	}
	at := time.Now().Add(t.idle)
	if at.After(t.end) {
		at = t.end
	}
	if err := t.setDeadline(at); err != nil {
		return 0, err
	}
	n, err := t.body.Read(p)
	switch {
	case errors.Is(err, os.ErrDeadlineExceeded):
		return n, fmt.Errorf("%w: %w", errBodyTimeout, err)
	case err != nil:
		// Done with the body, whether at its end or on another error:
		// the connection's later reads must not inherit the deadline.
		t.done = true
		if err == io.EOF && t.header.Get("Connection") == "close" {
			t.header.Del("Connection")
		}
		if derr := t.setDeadline(time.Time{}); derr != nil {
			return n, derr
		}
	}
	return n, err
}

func (t *timedBody) Close() error { return t.body.Close() }

// setDeadline sets the connection's read deadline to at, the zero time
// for none. A ResponseWriter that cannot, such as a test recorder,
// leaves reads without one.
func (t *timedBody) setDeadline(at time.Time) error {
	if err := t.rc.SetReadDeadline(at); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return fmt.Errorf("setting the request body's read deadline: %w", err)
	}
	return nil
}

// bodyTimedOut answers 408 to a request whose body was not sent in time
// and reports true, or reports false when err is another error.
func bodyTimedOut(w http.ResponseWriter, err error) bool {
	if !errors.Is(err, errBodyTimeout) {
		return false
	}
	w.Header().Set("Connection", "close")
	Error(w, http.StatusRequestTimeout, "The request's body was not sent within server.request_body_timeout, or took longer than a minute in all.")
	return true
}
