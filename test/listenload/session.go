// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"syscall"
	"time"
)

// outcome says how a session ended.
type outcome string

const (
	// The listener left when it meant to.
	finished outcome = "finished"
	// The listener left with all the others in a mass disconnect.
	dropped outcome = "dropped"
	// The run ended while the listener was connected.
	cut outcome = "cut"

	// The connection could not be opened.
	connectFailed outcome = "connect_failed"
	// The answer was not a valid one with status 200, or came too late.
	badAnswer outcome = "bad_answer"
	// The server ended the stream before the listener left.
	closedEarly outcome = "closed_early"
	// Nothing arrived for so long that the listener gave up.
	silent outcome = "silent"

	// The load generator ran out of files or ports: a fault of the test,
	// not of the server.
	generatorError outcome = "generator_error"
)

// failed reports whether the server is at fault.
func (o outcome) failed() bool {
	switch o {
	case connectFailed, badAnswer, closedEarly, silent:
		return true
	}
	return false
}

// Why a listener leaves, as the cause of its context.
var (
	errLeft    = errors.New("the listener left")
	errDropped = errors.New("every listener left at once")
	errOver    = errors.New("the run is over")
)

// Limits of one session.
const (
	// answerTimeout bounds the time from connecting to the end of the
	// response head.
	answerTimeout = 10 * time.Second
	// giveUp is how long a listener waits for data before it leaves.
	giveUp = 30 * time.Second
	// settle is how long after its first byte a session's rate begins to
	// be measured, so that the burst on connecting cannot hide audio that
	// is missing later, and rateWindow the least time it is measured over.
	settle     = 10 * time.Second
	rateWindow = time.Minute
)

// result is what one session measured.
type result struct {
	slot  int
	start time.Duration // Since the start of the run.
	icy   bool
	// rush is set for a session that follows a mass disconnect, when
	// every listener connects again at once.
	rush    bool
	outcome outcome
	detail  string // Why a session failed.

	// Both count from the moment the listener began to connect; answered
	// is set once audio arrived, and firstByte means nothing before.
	connect, firstByte time.Duration
	answered           bool

	listened   time.Duration // From the first byte of audio to the end.
	audio      int64         // Bytes, without metadata.
	longestGap time.Duration
	stalls     int
	// rate is the audio received after settle in relation to the
	// stream's bit rate, 1 when all of it arrived; 0 when the session was
	// too short to tell.
	rate float64
}

// target is the stream every listener plays.
type target struct {
	dial      func(context.Context) (net.Conn, error)
	host      string
	path      string  // With the query.
	byteRate  float64 // Bytes of audio per second.
	stall     time.Duration
	streaming func(delta int64)
	received  func(bytes int64)
	meter     *meter
}

// play runs one session until ctx ends, whose cause then says why the
// listener left, or until the session fails.
func (t *target) play(ctx context.Context, icy bool) result {
	r := result{icy: icy}
	begin := time.Now()
	fail := func(o outcome, err error) result {
		switch cause := context.Cause(ctx); {
		case errors.Is(cause, errLeft):
			o = finished
		case errors.Is(cause, errDropped):
			o = dropped
		case cause != nil:
			o = cut
		case errors.Is(err, syscall.EMFILE), errors.Is(err, syscall.ENFILE), errors.Is(err, syscall.EADDRNOTAVAIL), errors.Is(err, syscall.EADDRINUSE):
			// Linux says that the address is in use when a listener with an
			// address of its own finds no free port.
			o, r.detail = generatorError, err.Error()
		default:
			r.detail = err.Error()
		}
		r.outcome = o
		t.meter.ended(o)
		return r
	}

	dialCtx, cancel := context.WithTimeout(ctx, answerTimeout)
	defer cancel()
	conn, err := t.dial(dialCtx)
	if err != nil {
		return fail(connectFailed, err)
	}
	r.connect = time.Since(begin)
	// Closing the connection ends a read that waits, so that the
	// listener leaves at once.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer func() {
		if stop() {
			_ = conn.Close() // The session is over; nothing is left to send.
		}
	}()

	if err := conn.SetDeadline(begin.Add(answerTimeout)); err != nil {
		return fail(badAnswer, err)
	}
	if _, err := io.WriteString(conn, t.request(icy)); err != nil {
		return fail(badAnswer, err)
	}
	br := bufio.NewReaderSize(conn, 4096)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		return fail(badAnswer, fmt.Errorf("the response head could not be read: %w", err))
	}
	defer func() { _ = resp.Body.Close() }() // Closing conn is what counts.
	if resp.StatusCode != http.StatusOK {
		return fail(badAnswer, fmt.Errorf("the server answered with status %d", resp.StatusCode))
	}
	interval := 0
	if v := resp.Header.Get("Icy-Metaint"); v != "" {
		if interval, err = strconv.Atoi(v); err != nil || interval < 1 {
			return fail(badAnswer, fmt.Errorf("the icy-metaint header is %q, not a positive number", v))
		}
	}
	t.streaming(1)
	defer t.streaming(-1)

	counter := newICYCounter(interval)
	buf := make([]byte, 4096)
	var first, last, rateFrom time.Time
	var rateBase int64
	gap := func(now time.Time) {
		d := now.Sub(last)
		r.longestGap = max(r.longestGap, d)
		if d > t.stall {
			r.stalls++
			t.meter.stalls.Add(1)
		}
	}
	for {
		if err = conn.SetReadDeadline(time.Now().Add(giveUp)); err != nil {
			break
		}
		var n int
		n, err = resp.Body.Read(buf)
		if audio := int64(counter.count(buf[:n])); audio > 0 {
			now := time.Now()
			if r.answered {
				gap(now)
			} else {
				r.answered, r.firstByte, first = true, now.Sub(begin), now
				t.meter.answered(r.firstByte)
			}
			if !rateFrom.IsZero() {
				t.meter.settled(audio, now.Sub(last))
			}
			last = now
			r.audio += audio
			t.received(audio)
			if rateFrom.IsZero() && now.Sub(first) >= settle {
				rateFrom, rateBase = now, r.audio
			}
		}
		if err != nil {
			break
		}
	}
	if r.answered {
		// A listener that leaves while nothing arrives has met that
		// silence too.
		now := time.Now()
		gap(now)
		r.listened = now.Sub(first)
		if d := last.Sub(rateFrom); !rateFrom.IsZero() && d >= rateWindow {
			r.rate = float64(r.audio-rateBase) / d.Seconds() / t.byteRate
		}
	}
	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() {
		return fail(silent, fmt.Errorf("nothing arrived for %s", giveUp))
	}
	return fail(closedEarly, fmt.Errorf("the server ended the stream: %w", err))
}

func (t *target) request(icy bool) string {
	head := "GET " + t.path + " HTTP/1.1\r\nHost: " + t.host + "\r\nUser-Agent: listenload\r\nAccept: */*\r\n"
	if icy {
		head += "Icy-MetaData: 1\r\n"
	}
	return head + "Connection: close\r\n\r\n"
}
