// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package fallback

import (
	"bytes"
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/xogium/skywave/internal/audiofile"
	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/flac/flactest"
	"github.com/xogium/skywave/internal/codec/mp3/mp3test"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/stream"
)

// slowEvents is an Emitter that blocks for a time, as nothing in Skywave
// does, so that a test can hold the player up as a suspended machine
// would.
type slowEvents time.Duration

func (d slowEvents) Emit(observe.Event) { time.Sleep(time.Duration(d)) }

// startFile starts a Standby that plays f on a new Output, where hold is
// the content type of the stream to hold for a grace time of 3 seconds.
func startFile(t *testing.T, f *audiofile.File, hold string, events observe.Emitter) *stream.Output {
	t.Helper()
	out := stream.NewOutput(1<<20, 1<<14, 0)
	var wg sync.WaitGroup
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		wg.Wait()
	})
	Start(ctx, &wg, Options{Output: out, Hold: hold, Grace: 3 * time.Second, File: f, Events: events,
		Accept: func(string) []codec.Mismatch { return nil }})
	return out
}

func TestPlayFileAfterSuspension(t *testing.T) {
	var data []byte
	for i := range byte(100) {
		data = append(data, mp3test.Frame(1+i)...)
	}
	f, err := audiofile.Parse("x.mp3", data)
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		out := startFile(t, f, "audio/mpeg", slowEvents(time.Hour))
		time.Sleep(4 * time.Second) // It stops at 3 seconds, for an hour.
		before := out.MediaTime()
		time.Sleep(time.Hour)
		// It went on from where it was, for the second since.
		if sent := out.MediaTime() - before; sent < 900*time.Millisecond || sent > 1100*time.Millisecond {
			t.Errorf("after being held up for an hour, the player sent %s of audio in a second", sent)
		}
	})
}

func TestPlayFileFLAC(t *testing.T) {
	setup := append([]byte("fLaC"), flactest.StreamInfo(true)...)
	data := bytes.Clone(setup)
	for i := range byte(20) {
		data = append(data, flactest.Frame(i, 40, i)...)
	}
	f, err := audiofile.Parse("x.flac", data)
	if err != nil {
		t.Fatal(err)
	}
	frames := data[len(setup):]
	synctest.Test(t, func(t *testing.T) {
		out := startFile(t, f, "", nil)
		time.Sleep(time.Second / 2)
		rd, _, _ := out.Join(1 << 20)
		time.Sleep(5 * time.Second)
		bufs, err := rd.Read(nil, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		got := bytes.Join(bufs, nil)
		if !bytes.HasPrefix(got, append(bytes.Clone(setup), frames...)) {
			t.Error("a new listener does not receive the marker, STREAMINFO and the file's frames first")
		}
		// The second pass brings no second marker.
		if !bytes.HasPrefix(got[len(data):], frames) {
			t.Error("the file's frames do not follow its last one at the seam")
		}
	})
}
