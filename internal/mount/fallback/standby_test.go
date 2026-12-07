// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package fallback

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/stream"
)

// heldOutput returns an Output whose stream a Feed wrote to and left
// open, with a reader of it, and that Feed.
func heldOutput() (*stream.Output, *stream.Reader, *stream.Feed) {
	o := stream.NewOutput(1<<20, 64, 0)
	f := o.Start("audio/mpeg")
	f.Write([]byte("a"))
	rd, _, _ := o.Join(1 << 20)
	return o, rd, f
}

// ended reports whether rd's stream has ended, after reading what is left.
func ended(rd *stream.Reader) bool {
	for {
		bufs, err := rd.Read(nil, 1<<20)
		if errors.Is(err, stream.ErrEnded) {
			return true
		}
		if len(bufs) == 0 {
			return false
		}
	}
}

func TestStandbyHoldsThenEnds(t *testing.T) {
	o, rd, live := heldOutput()
	var wg sync.WaitGroup
	var expired atomic.Bool
	Start(context.Background(), &wg, Options{Output: o, Hold: "audio/mpeg", Grace: 50 * time.Millisecond,
		Expired: func(*Standby) { expired.Store(true) }})
	live.Close(nil)
	if ended(rd) {
		t.Fatal("the stream ended while the Standby held it")
	}
	wg.Wait()
	if !expired.Load() {
		t.Error("Expired was not called after the grace time")
	}
	if !ended(rd) {
		t.Error("the stream did not end after the grace time")
	}
}

func TestStandbyStopped(t *testing.T) {
	o, rd, live := heldOutput()
	var wg sync.WaitGroup
	s := Start(context.Background(), &wg, Options{Output: o, Hold: "audio/mpeg", Grace: time.Hour,
		Expired: func(*Standby) { t.Error("Expired was called for a stopped Standby") }})
	live.Close(nil)
	back := o.Start("audio/mpeg") // A source comes back.
	s.Stop()
	wg.Wait()
	back.Write([]byte("b"))
	if ended(rd) {
		t.Error("the stream ended although a source came back")
	}
}

func TestStandbyShutdown(t *testing.T) {
	o, rd, live := heldOutput()
	var wg sync.WaitGroup
	ctx, cancel := context.WithCancel(context.Background())
	Start(ctx, &wg, Options{Output: o, Hold: "audio/mpeg", Grace: time.Hour,
		Expired: func(*Standby) { t.Error("Expired was called at shutdown") }})
	live.Close(nil)
	cancel()
	wg.Wait()
	if !ended(rd) {
		t.Error("the held stream did not end at shutdown")
	}
}
