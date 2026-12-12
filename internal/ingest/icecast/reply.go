// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package icecast

import (
	"io"
	"time"
)

const (
	// firstWait is how long a source that has sent none of its stream is
	// waited for before it gets its reply: it may be waiting for it.
	firstWait = 50 * time.Millisecond
	// replyWait is how long reads wait, in all, for a source that began
	// its stream without waiting for the reply, before it gets it.
	replyWait = time.Second
)

// replyReader reads a source's stream and sends the reply that accepts
// the source once reads have had to wait for data. A source that sends
// its whole stream at once, such as a short file, may have closed its
// connection by the time its password is checked, with much of the
// stream still in its system's send buffer. A reply that reaches a
// closed connection makes that system reset it and drop the rest, so the
// reply is held for as long as data keeps coming without a wait. A live
// source, which sends at the pace its audio plays, is waited for nearly
// all the time, and so gets its reply after about replyWait.
type replyReader struct {
	body io.Reader
	// reply sends the reply. It may run while body.Read does, on another
	// goroutine, but never twice, and never after finish returned.
	reply func() error
	// waited is how long the reads after the first data have waited.
	waited time.Duration
	// started is set once data has arrived, and sent once the reply is.
	started, sent bool
}

// Read reads from the stream, sending the reply if that takes too long.
// A reply that cannot be sent is not an error of the stream: what the
// source sent before its connection broke can still be read, and the
// read that finds the connection broken reports it.
func (r *replyReader) Read(p []byte) (int, error) {
	if r.sent {
		return r.body.Read(p)
	}
	limit := firstWait
	if r.started {
		limit = replyWait - r.waited
	}
	done := make(chan struct{})
	timer := time.AfterFunc(limit, func() {
		defer close(done)
		_ = r.reply()
	})
	start := time.Now()
	n, err := r.body.Read(p)
	if !timer.Stop() {
		<-done
		r.sent = true
	}
	if r.started {
		r.waited += time.Since(start)
	}
	r.started = r.started || n > 0
	return n, err
}

// finish sends the reply if no read has. The stream is over, so an error
// changes nothing.
func (r *replyReader) finish() {
	if !r.sent {
		r.sent = true
		_ = r.reply()
	}
}
