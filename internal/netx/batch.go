// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package netx

import (
	"context"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// Beat wakes everything that waits for it at the same moments, an interval
// apart, so that work which arrives in small pieces on many connections is
// done together and the process sleeps in between. Its timer runs only
// while something waits.
type Beat struct {
	interval time.Duration
	// mu guards the rest; it is never held across I/O.
	mu sync.Mutex
	// next is closed at the next beat, and nil while nothing waits.
	next  chan struct{}
	last  time.Time
	timer *time.Timer
}

// NewBeat returns a Beat whose beats are interval apart.
func NewBeat(interval time.Duration) *Beat { return &Beat{interval: interval} }

// Next returns a channel that is closed at the next beat, at most an
// interval from now.
func (b *Beat) Next() <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.next == nil {
		b.next = make(chan struct{})
		wait := b.interval - time.Since(b.last)
		if wait <= 0 {
			// Nothing waited for the beat that would have been.
			wait = b.interval
		}
		if b.timer == nil {
			b.timer = time.AfterFunc(wait, b.beat)
		} else {
			b.timer.Reset(wait)
		}
	}
	return b.next
}

// beat runs on the timer.
func (b *Beat) beat() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.last = time.Now()
	close(b.next)
	b.next = nil
}

// batchSize is the most one batched read takes. A connection that has more
// to give is read again at once.
const batchSize = 16 << 10

// bulkSize is how much a connection gives in one interval of the beat when
// it is sending in bulk rather than at the pace of live audio: with 100 ms,
// 2.6 Mbit/s, which is more than lossless audio at CD quality takes.
const bulkSize = 32 << 10

// batch reads a connection in batches: once a read has taken all that had
// arrived, the next one waits for a beat. While the connection sends in
// bulk, and at first, until its pace is known, reads do not wait: its
// system's receive buffer could fill up between two beats, which would
// hold the sender back.
type batch struct {
	beat *Beat
	// hurry ends a wait early, for a connection that was closed or whose
	// read deadline was set to now.
	hurry chan struct{}
	// stopped is set once reads are to go straight to the connection
	// again, after what buf still holds.
	stopped atomic.Bool

	// The rest belongs to the goroutine that reads the connection.
	// rest is the part of buf not returned yet, and err the error that
	// came with it. drained is set when the last read took all there was.
	buf, rest []byte
	err       error
	drained   bool
	// slow is set while reads wait for beats. took is how much was read
	// since the moment since: the last beat waited for, or, while reads
	// do not wait, when the pace was last measured.
	slow  bool
	since time.Time
	took  int
}

func (b *batch) read(c net.Conn, p []byte) (int, error) {
	if len(b.rest) == 0 {
		if err := b.err; err != nil {
			b.err = nil
			return 0, err
		}
		if b.stopped.Load() {
			return c.Read(p)
		}
		if b.slow && b.drained {
			select {
			case <-b.beat.Next():
			case <-b.hurry:
			}
			b.since, b.took = time.Now(), 0
		}
		n, err := c.Read(b.buf)
		b.drained = n < len(b.buf)
		b.measure(n)
		if n == 0 {
			return 0, err
		}
		b.rest, b.err = b.buf[:n], err
	}
	n := copy(p, b.rest)
	b.rest = b.rest[n:]
	return n, nil
}

// measure notes that n bytes were read, and decides from the pace they
// arrive at whether reads wait for beats.
func (b *batch) measure(n int) {
	b.took += n
	if b.slow {
		if b.took >= bulkSize {
			b.slow, b.since, b.took = false, time.Now(), 0
		}
		return
	}
	now := time.Now()
	if elapsed := now.Sub(b.since); elapsed >= b.beat.interval {
		b.slow = float64(b.took)*float64(b.beat.interval) < bulkSize*float64(elapsed)
		b.since, b.took = now, 0
	}
}

// wake ends a wait for a beat, now or the next time there is one.
func (b *batch) wake() {
	select {
	case b.hurry <- struct{}{}:
	default:
	}
}

// ReadInBatches makes reads of c take what has arrived at the beats of
// beat, instead of each piece of data as it comes, once c has been read for
// an interval and as long as it does not send in bulk. It looks for the
// CountedConn under c and does nothing when there is none, or when it has
// been called for c before. The goroutine that reads c must call it, and
// later stop, between two reads; stop makes reads immediate again and loses
// no data. A read deadline that passes
// while a read waits for a beat is noticed at the beat, but one set to now
// or earlier, and Close, end the wait at once.
func ReadInBatches(c net.Conn, beat *Beat) (stop func()) {
	for c != nil {
		if cc, ok := c.(*CountedConn); ok {
			b := &batch{beat: beat, hurry: make(chan struct{}, 1), buf: make([]byte, batchSize), since: time.Now()}
			if !cc.batch.CompareAndSwap(nil, b) {
				return func() {} // An earlier request on c did.
			}
			return func() { b.stopped.Store(true) }
		}
		under, ok := c.(interface{ NetConn() net.Conn })
		if !ok {
			break
		}
		c = under.NetConn()
	}
	return func() {}
}

// connKey is the context key of WithConn.
type connKey struct{}

// WithConn returns ctx with the connection its requests come over, for an
// http.Server's ConnContext.
func WithConn(ctx context.Context, c net.Conn) context.Context {
	return context.WithValue(ctx, connKey{}, c)
}

// ConnOf returns the connection WithConn added to ctx, or nil.
func ConnOf(ctx context.Context) net.Conn {
	c, _ := ctx.Value(connKey{}).(net.Conn)
	return c
}
