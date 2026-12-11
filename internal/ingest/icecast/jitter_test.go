// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package icecast

import (
	"bytes"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/codec/mp3/mp3test"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/eventually"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/stream"
)

// audioOf returns the length of n test MPEG frames, 1152 samples each
// at 44100 Hz, as the timeline counts it.
func audioOf(n int) time.Duration {
	return stream.Media{Samples: int64(n) * 1152, Rate: 44100}.Duration()
}

// near reports whether a and b differ by at most a microsecond, as
// lengths summed frame by frame and counted whole may.
func near(a, b time.Duration) bool { return (a - b).Abs() <= time.Microsecond }

// withDejitter returns a harness change that gives the mount a
// de-jitter buffer of depth.
func withDejitter(depth time.Duration) func(*config.Mount) {
	return func(mc *config.Mount) { mc.DejitterBuffer = config.Duration(depth) }
}

// dejitterStatus returns the mount's source's de-jitter description, or
// nil.
func dejitterStatus(h *harness) *mount.Dejitter {
	src := h.mount.Status().Source
	if src == nil {
		return nil
	}
	return src.Dejitter
}

// framesOf returns n test frames filled with fill.
func framesOf(fill byte, n int) []byte { return bytes.Repeat(mp3test.Frame(fill), n) }

// TestDejitterHoldsUntilDepth checks that a mount with a de-jitter
// buffer publishes nothing until the buffer holds dejitter_buffer of
// audio, and that the status reports the buffer.
func TestDejitterHoldsUntilDepth(t *testing.T) {
	h := newHarnessWith(t, 5*time.Second, withDejitter(300*time.Millisecond))
	c := sourceConn(t, h, "audio/mpeg")
	// Four frames, about 104ms, then the start of a fifth so that the
	// fourth is known to be whole.
	send(t, c, "%s", framesOf(1, 5)[:4*417+4])
	eventually.True(t, 5*time.Second, "the buffer to hold four frames", func() bool {
		d := dejitterStatus(h)
		return d != nil && near(d.Depth, audioOf(4))
	})
	time.Sleep(100 * time.Millisecond)
	if got := len(bytes.Join(chunks(h), nil)); got != 0 {
		t.Fatalf("the mount published %d bytes while its de-jitter buffer held less than its depth", got)
	}
	if d := dejitterStatus(h); d.Target != 300*time.Millisecond || d.Underruns != 0 {
		t.Errorf("the de-jitter status = %+v, want a target of 300ms and no underruns", *d)
	}
	// Enough to pass the depth: the buffer starts to release.
	send(t, c, "%s", framesOf(1, 12)[4:])
	eventually.True(t, 5*time.Second, "the buffer to release audio", func() bool { return len(bytes.Join(chunks(h), nil)) > 0 })
	for i, ch := range chunks(h) {
		if len(ch)%417 != 0 {
			t.Errorf("chunk %d has %d bytes; want whole frames", i, len(ch))
		}
	}
}

// TestDejitterDrainsOnEnd checks that a source that ends its stream on
// its own has everything its buffer holds published, at pace, before
// its session ends.
func TestDejitterDrainsOnEnd(t *testing.T) {
	h := newHarnessWith(t, 5*time.Second, withDejitter(time.Second))
	c := sourceConn(t, h, "audio/mpeg")
	frames := framesOf(1, 10)
	send(t, c, "%s", append(frames, frameStart...))
	eventually.True(t, 5*time.Second, "the buffer to hold the frames", func() bool {
		d := dejitterStatus(h)
		return d != nil && near(d.Depth, audioOf(10))
	})
	start := time.Now()
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	eventually.True(t, 5*time.Second, "the session to end", func() bool { return h.mount.Feed() == nil })
	if got, want := h.mount.Output().MediaTime(), audioOf(10); !near(got, want) {
		t.Errorf("the mount published %s of audio from a source that ended, want all %s it sent", got, want)
	}
	// The last of the ten frames starts nine frames after the first.
	if d := time.Since(start); d < audioOf(9)*9/10 {
		t.Errorf("the buffer released ten frames in %s, faster than real time", d)
	}
	if strings.Contains(h.logs.String(), "SW-SOURCE-UNDERRUN") {
		t.Errorf("draining at the end was logged as an underrun:\n%s", h.logs.String())
	}
}

// TestDejitterDropsOnTakeover checks that the audio a source's buffer
// holds is dropped when another source takes over the mount.
func TestDejitterDropsOnTakeover(t *testing.T) {
	h := newHarnessWith(t, 5*time.Second, func(mc *config.Mount) {
		mc.DejitterBuffer = config.Duration(time.Second)
		mc.OnSourceConflict = config.ConflictReplace
	})
	c1 := sourceConn(t, h, "audio/mpeg")
	send(t, c1, "%s", append(framesOf(1, 10), frameStart...))
	eventually.True(t, 5*time.Second, "the first buffer to hold the frames", func() bool {
		d := dejitterStatus(h)
		return d != nil && near(d.Depth, audioOf(10))
	})

	c2 := sourceConn(t, h, "audio/mpeg")
	if _, err := io.ReadAll(c1); err != nil {
		t.Errorf("the first source's connection failed instead of closing: %v", err)
	}
	// More than the depth, so the second buffer releases.
	send(t, c2, "%s", framesOf(2, 50))
	eventually.True(t, 5*time.Second, "the second source's audio", func() bool { return len(bytes.Join(chunks(h), nil)) > 0 })
	time.Sleep(200 * time.Millisecond)
	if got := h.output(t); bytes.IndexByte(got, 1) >= 0 {
		t.Error("the mount published audio the first source's buffer held when the second source took over")
	}
}

// output returns everything the mount's ring holds, across boundaries.
func (h *harness) output(t *testing.T) []byte {
	t.Helper()
	rd, _, ok := h.mount.Output().Join(1 << 30)
	if !ok {
		return nil
	}
	var all []byte
	for {
		bufs, err := rd.Read(nil, 1<<30)
		if err != nil {
			t.Fatalf("reading the mount's ring failed: %v", err)
		}
		if len(bufs) == 0 {
			return all
		}
		all = append(all, bytes.Join(bufs, nil)...)
	}
}

// TestDejitterPassthroughExempt checks that a passthrough stream is
// published as it arrives, without a buffer, and that this is logged.
func TestDejitterPassthroughExempt(t *testing.T) {
	h := newHarnessWith(t, 5*time.Second, withDejitter(time.Second))
	c := sourceConn(t, h, "application/octet-stream")
	send(t, c, "%s", "any bytes")
	eventually.True(t, 5*time.Second, "the data to reach the ring", func() bool { return received(h) == "any bytes" })
	if !strings.Contains(h.logs.String(), "The mount's dejitter_buffer does not apply to this source") {
		t.Errorf("the exemption was not logged:\n%s", h.logs.String())
	}
	if d := dejitterStatus(h); d != nil {
		t.Errorf("a passthrough source reports a de-jitter buffer: %+v", *d)
	}
}

// TestDejitterUnderrun checks that a buffer that runs empty while the
// source stays connected logs SW-SOURCE-UNDERRUN and counts it.
func TestDejitterUnderrun(t *testing.T) {
	h := newHarnessWith(t, 5*time.Second, withDejitter(200*time.Millisecond))
	c := sourceConn(t, h, "audio/mpeg")
	// About 400ms of audio at once, then nothing.
	start := time.Now()
	send(t, c, "%s", append(framesOf(1, 16), frameStart...))
	eventually.True(t, 5*time.Second, "the underrun to be logged", func() bool { return strings.Contains(h.logs.String(), "id=SW-SOURCE-UNDERRUN") })
	// The 418ms sent run out at about that time; the source stays
	// connected without sending, so only the buffer's own timer can
	// notice.
	if d := time.Since(start); d > 1500*time.Millisecond {
		t.Errorf("the underrun was logged %s after the audio was sent, long after it ran out", d)
	}
	if !strings.Contains(h.logs.String(), "dejitter_buffer=200ms underruns=1") {
		t.Errorf("the underrun warning lacks the depth or count:\n%s", h.logs.String())
	}
	if d := dejitterStatus(h); d == nil || d.Underruns != 1 {
		t.Errorf("the de-jitter status = %+v, want one underrun", d)
	}
	if got, want := h.mount.Output().MediaTime(), audioOf(16); !near(got, want) {
		t.Errorf("the mount published %s before the underrun, want all %s", got, want)
	}
}

// TestDejitterTitleFollowsAudio checks that a title set through the
// administration interfaces while the buffer holds audio applies to the
// audio the source sends after it, not to the audio already held.
func TestDejitterTitleFollowsAudio(t *testing.T) {
	h := newHarnessWith(t, 5*time.Second, withDejitter(300*time.Millisecond))
	c := sourceConn(t, h, "audio/mpeg")
	// The first batch ends with the header of the second, so that its
	// last frame is known to be whole before the title is set.
	second := framesOf(2, 20)
	send(t, c, "%s", append(framesOf(1, 20), second[:4]...))
	eventually.True(t, 5*time.Second, "the buffer to hold the first frames", func() bool {
		d := dejitterStatus(h)
		return d != nil && h.mount.Output().MediaTime()+d.Depth >= audioOf(20)-time.Microsecond
	})
	if !h.mount.SetMetadata(meta.NewBlock("Next")) {
		t.Fatal("SetMetadata found no source")
	}
	send(t, c, "%s", append(second[4:], frameStart...))
	eventually.True(t, 5*time.Second, "every frame to be released", func() bool { return near(h.mount.Output().MediaTime(), audioOf(40)) })

	rd, _, ok := h.mount.Output().Join(1 << 30)
	if !ok {
		t.Fatal("the mount has no stream")
	}
	seen := 0
	for {
		bufs, err := rd.Read(nil, 1<<30)
		if err != nil {
			t.Fatal(err)
		}
		if len(bufs) == 0 {
			break
		}
		titled := rd.Metadata() != nil && rd.Metadata().Title() == "Next"
		for _, ch := range bufs {
			if fill := ch[4]; titled != (fill == 2) {
				t.Fatalf("a frame from the source's %s batch was released with titled = %v", map[byte]string{1: "first", 2: "second"}[fill], titled)
			}
			seen++
		}
	}
	if seen != 40 {
		t.Errorf("read %d frames from the ring, want 40", seen)
	}
}
