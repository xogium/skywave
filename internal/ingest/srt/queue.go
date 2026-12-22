// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package srt

import (
	"bytes"
	"io"
	"sync"
)

// queueLimit is how much of a source's stream may wait in its queue:
// about 50 seconds of audio at 320 kbit/s, on top of the mount's
// unpaced_allowance.
const queueLimit = 2 << 20

// queueKept is the most memory an empty queue keeps for later.
const queueKept = 64 << 10

// packetSize is room for the data of any SRT packet, which travels in one
// UDP packet of an Ethernet network.
const packetSize = 1500

// queue reads a connection as fast as its packets come and holds them for
// a slower reader. The SRT library drops packets, without counting them,
// once 1024 wait to be read, and SRT cannot slow a sender down as TCP
// does, so a source that sends faster than real time would lose audio
// from the middle of its stream while it is read at real-time pace. A
// queue instead calls full once more than limit bytes wait, and ends.
type queue struct {
	conn  io.ReadCloser
	limit int
	full  func()

	// mu guards the fields below, never a read or a close of conn.
	mu sync.Mutex
	// more is signaled when buf or err changes.
	more *sync.Cond
	buf  bytes.Buffer
	// err is what ended conn; Read returns it once buf is empty.
	err error
}

// newQueue returns a queue of conn, which it reads until conn ends or the
// queue is closed.
func newQueue(conn io.ReadCloser, limit int, full func()) *queue {
	q := &queue{conn: conn, limit: limit, full: full}
	q.more = sync.NewCond(&q.mu)
	go q.fill()
	return q
}

// fill moves what conn receives into the queue.
func (q *queue) fill() {
	b := make([]byte, packetSize)
	for {
		n, err := q.conn.Read(b)
		if !q.add(b[:n], err) {
			return
		}
	}
}

// add queues b and records err, and reports whether to go on reading.
func (q *queue) add(b []byte, err error) bool {
	q.mu.Lock()
	if q.err != nil {
		q.mu.Unlock()
		return false
	}
	over := q.buf.Len()+len(b) > q.limit
	if over {
		err = io.ErrShortBuffer
	} else {
		q.buf.Write(b) // A bytes.Buffer never fails.
	}
	q.err = err
	q.more.Signal()
	q.mu.Unlock()
	if over {
		q.full()
	}
	return err == nil
}

// Read returns what waits in the queue, waiting for some when it is
// empty.
func (q *queue) Read(b []byte) (int, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for q.buf.Len() == 0 && q.err == nil {
		q.more.Wait()
	}
	if q.buf.Len() == 0 {
		return 0, q.err
	}
	n, err := q.buf.Read(b)
	if q.buf.Len() == 0 && q.buf.Cap() > queueKept {
		q.buf = bytes.Buffer{}
	}
	return n, err
}

// Close drops what waits in the queue and closes the connection.
func (q *queue) Close() error {
	q.mu.Lock()
	q.buf = bytes.Buffer{}
	if q.err == nil {
		q.err = io.EOF
	}
	q.more.Signal()
	q.mu.Unlock()
	return q.conn.Close()
}
