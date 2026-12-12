// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package stream

import (
	"encoding/binary"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/meta"
)

// TestPositions publishes random chunks through random takeovers, ends
// of stream and title changes. Each chunk holds its own number, and the
// test keeps where each starts and what song it belongs to. Every reader
// that joins must be told where its first chunk starts, and the song log
// must say exactly where each song starts and ends.
func TestPositions(t *testing.T) {
	const ms = time.Millisecond
	for seed := range uint64(200) {
		rnd := rand.New(rand.NewPCG(seed, 1)) //nolint:gosec // A reproducible test.
		o := NewOutput(4<<10, 64, 0)
		o.SetSongLog(time.Hour)
		var starts []time.Duration // Of each chunk, by its number.
		var end time.Duration
		type song struct {
			title      string
			start, end time.Duration
		}
		var songs []song
		playing := false
		stop := func() {
			if playing {
				songs[len(songs)-1].end, playing = end, false
			}
		}
		feed := o.Start("audio/x-test")
		title, titles := "", 0
		published := false
		for range 400 {
			switch rnd.IntN(12) {
			case 0: // Another source takes over.
				next := o.Start("audio/x-test")
				feed.Close(nil)
				feed, title = next, ""
			case 1: // The stream ends and another starts.
				feed.Close(nil)
				stop()
				feed, title, published = o.Start("audio/x-test"), "", false
			case 2:
				titles++
				title = "Song " + string(rune('A'+titles%26)) + string(rune('A'+titles/26%26))
				feed.SetMetadata(meta.NewBlock(title))
			case 3: // A reader joins.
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
				if title != "" && (!playing || songs[len(songs)-1].title != title) {
					stop()
					songs, playing = append(songs, song{title: title, start: end}), true
				} else if title == "" {
					stop()
				}
				starts = append(starts, end)
				end += length
				feed.WriteMedia(data, join, Media{Samples: int64(length / ms), Rate: 1000})
				published = true
			}
		}
		feed.Close(nil)
		stop()
		log, ok := o.Songs()
		if !ok || log.Position != end || log.TimelineID != o.TimelineID() || len(log.TimelineID) != 16 {
			t.Fatalf("seed %d: Songs = %+v, %t; want the position %s", seed, log, ok, end)
		}
		if len(log.Songs) != len(songs) {
			t.Fatalf("seed %d: the log holds %d songs, want %d", seed, len(log.Songs), len(songs))
		}
		for i, got := range log.Songs {
			want := songs[len(songs)-1-i]
			if got.Block.Title() != want.title || got.Start != want.start || !got.Ended || got.End != want.end {
				t.Errorf("seed %d: the log has %s from %s to %s, want %+v", seed, got.Block.Title(), got.Start, got.End, want)
			}
		}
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

// TestSongLogTurnedOn checks that the song playing when the log is
// turned on is logged, and that a stream that replaces another keeps the
// timeline.
func TestSongLogTurnedOn(t *testing.T) {
	o := NewOutput(1<<10, 16, 0)
	f := o.Start("audio/x-test")
	f.SetMetadata(meta.NewBlock("A"))
	second := Media{Samples: 1000, Rate: 1000}
	f.WriteMedia([]byte("a"), true, second)
	if _, ok := o.Songs(); ok {
		t.Error("an Output that keeps no song log has one")
	}
	o.SetSongLog(time.Hour)
	f.WriteMedia([]byte("a"), true, second)
	other := o.Start("audio/x-other")
	other.SetMetadata(meta.NewBlock("B"))
	other.WriteMedia([]byte("b"), true, second)
	f.Close(nil)
	if other.Outcome() != Restarted || len(codec.Mismatches("audio/x-test", "audio/x-other")) == 0 {
		t.Fatal("the other stream did not replace the first")
	}
	log, _ := o.Songs()
	if len(log.Songs) != 2 || log.Songs[1].Start != time.Second || log.Songs[1].End != 2*time.Second || log.Songs[0].Start != 2*time.Second || log.Songs[0].Ended || log.Position != 3*time.Second {
		t.Errorf("Songs = %+v", log)
	}
}
