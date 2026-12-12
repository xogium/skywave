// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package stream

import (
	"encoding/binary"
	"math/rand/v2"
	"testing"
	"time"
)

// TestPositions publishes random chunks through random takeovers and
// ends of stream. Each chunk holds its own number, and the test keeps
// where each starts. Every reader that joins must be told where its
// first chunk starts.
func TestPositions(t *testing.T) {
	const ms = time.Millisecond
	for seed := range uint64(200) {
		rnd := rand.New(rand.NewPCG(seed, 1)) //nolint:gosec // A reproducible test.
		o := NewOutput(4<<10, 64, 0)
		var starts []time.Duration // Of each chunk, by its number.
		var end time.Duration
		feed := o.Start("audio/x-test")
		published := false
		for range 400 {
			switch rnd.IntN(12) {
			case 0: // Another source takes over.
				next := o.Start("audio/x-test")
				feed.Close(nil)
				feed = next
			case 1: // The stream ends and another starts.
				feed.Close(nil)
				feed, published = o.Start("audio/x-test"), false
			case 2: // A reader joins.
				rd, _, ok := o.Join(rnd.IntN(2000))
				if !ok {
					t.Fatal("no stream is running")
				}
				at, ok := rd.Position()
				if !ok {
					t.Fatalf("seed %d: a reader's position is unknown", seed)
				}
				c, some, err := rd.Next()
				if err != nil {
					t.Fatal(err)
				}
				want := end
				if some {
					want = starts[binary.BigEndian.Uint32(c.Data)]
				}
				if at != want {
					t.Fatalf("seed %d: a reader was told that its audio starts at %s, want %s", seed, at, want)
				}
			default:
				// Every feed starts with a chunk readers may start at,
				// so that nothing is held back.
				join := !published || feed.Outcome() == Unpublished || rnd.IntN(3) > 0
				length := time.Duration(rnd.IntN(50)) * ms
				data := make([]byte, 4+rnd.IntN(200))
				binary.BigEndian.PutUint32(data, uint32(len(starts))) //nolint:gosec // A few hundred.
				starts = append(starts, end)
				end += length
				feed.WriteMedia(data, join, Media{Samples: int64(length / ms), Rate: 1000})
				published = true
			}
		}
		feed.Close(nil)
	}
}

// TestPositionWhileWaiting checks the position of a reader that joins a
// mount whose stream has no data yet, and of one whose first chunk is
// gone by the time it is asked for.
func TestPositionWhileWaiting(t *testing.T) {
	o := NewOutput(1<<10, 16, 0)
	second := Media{Samples: 1000, Rate: 1000}
	f := o.Start("audio/x-test")
	f.WriteMedia([]byte("a"), true, second)
	f.Close(nil)
	f = o.Start("audio/x-test")
	rd, _, _ := o.Join(100)
	if at, ok := rd.Position(); !ok || at != time.Second {
		t.Errorf("before any data of the second stream, Position = %s, %t; want 1s", at, ok)
	}
	f.WriteMedia([]byte("b"), true, second)
	f.WriteMedia([]byte("c"), false, second)
	if at, ok := rd.Position(); !ok || at != time.Second {
		t.Errorf("once there is data, Position = %s, %t; want 1s", at, ok)
	}
	for range 20 {
		f.WriteMedia(make([]byte, 100), true, second)
	}
	if at, ok := rd.Position(); ok {
		t.Errorf("after the first chunk was replaced, Position = %s, want none", at)
	}
}
