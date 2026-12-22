// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package srt

import (
	"bytes"
	"errors"
	"io"
	"testing"
	"time"
)

// TestQueueKeepsWhatWaits checks that a queue takes far more packets than
// the SRT library holds without waiting for its reader, and gives them
// all back in order before the end of the stream.
func TestQueueKeepsWhatWaits(t *testing.T) {
	const packets = 5000
	in, out := io.Pipe()
	q := newQueue(in, packets*4, func() { t.Error("the queue was full below its limit") })
	defer q.Close() //nolint:errcheck // Closing a pipe cannot fail.
	var sent []byte
	for i := range packets {
		p := []byte{byte(i >> 8), byte(i), 'o', 'k'}
		if _, err := out.Write(p); err != nil {
			t.Fatal(err)
		}
		sent = append(sent, p...)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(q)
	if err != nil || !bytes.Equal(got, sent) {
		t.Errorf("the queue gave back %d bytes and %v, want the %d sent", len(got), err, len(sent))
	}
	if c := q.buf.Cap(); c > queueKept {
		t.Errorf("the empty queue keeps %d bytes", c)
	}
}

// TestQueueFull checks that a queue past its limit says so once and stops
// reading.
func TestQueueFull(t *testing.T) {
	in, out := io.Pipe()
	full := make(chan struct{}, 2)
	q := newQueue(in, 10, func() { full <- struct{}{} })
	for range 3 {
		if _, err := out.Write([]byte("1234")); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case <-full:
	case <-time.After(5 * time.Second):
		t.Fatal("the queue did not say that it was full")
	}
	if got, err := io.ReadAll(q); string(got) != "12341234" || !errors.Is(err, io.ErrShortBuffer) {
		t.Errorf("the full queue gave back %q and %v", got, err)
	}
	if err := q.Close(); err != nil {
		t.Error(err)
	}
}

// TestQueueClose checks that closing a queue ends a read that waits.
func TestQueueClose(t *testing.T) {
	in, _ := io.Pipe()
	q := newQueue(in, 10, func() {})
	read := make(chan error)
	go func() {
		_, err := q.Read(make([]byte, 1))
		read <- err
	}()
	if err := q.Close(); err != nil {
		t.Error(err)
	}
	select {
	case err := <-read:
		if !errors.Is(err, io.EOF) {
			t.Errorf("the read ended with %v, want io.EOF", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the read still waits after the queue was closed")
	}
}
