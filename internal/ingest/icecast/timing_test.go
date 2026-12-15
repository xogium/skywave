// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package icecast

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/codec/mp3/mp3test"
	"github.com/xogium/skywave/internal/codec/ogg/oggtest"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/eventually"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/observe/observetest"
)

// TestSourceReportsItsAudio checks that the line logged when a framed
// source ends gives the audio it sent and its peak burst.
func TestSourceReportsItsAudio(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c := sourceConn(t, h, "audio/mpeg")
	if _, err := c.Write(append(bytes.Repeat(mp3test.Frame(1), 10), frameStart...)); err != nil {
		t.Fatal(err)
	}
	eventually.True(t, 5*time.Second, "the frames to arrive", func() bool { return len(chunks(h)) > 0 })
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	eventually.True(t, 5*time.Second, "the end of the stream to be logged", func() bool { return strings.Contains(h.logs.String(), "The source ended its stream.") })
	// Ten frames of 1152 samples at 44100 Hz.
	if !strings.Contains(h.logs.String(), "audio=261ms peak_burst=261ms") {
		t.Errorf("the end of the stream does not give the audio sent:\n%s", h.logs.String())
	}
}

// TestSourceTimingRecorded checks that a framed source's measurement is
// recorded on its mount for the administration interfaces, at most once
// a second.
func TestSourceTimingRecorded(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c := sourceConn(t, h, "audio/mpeg")
	if _, err := c.Write(bytes.Repeat(mp3test.Frame(1), 10)); err != nil {
		t.Fatal(err)
	}
	eventually.True(t, 5*time.Second, "the frames to arrive", func() bool { return len(chunks(h)) > 0 })
	time.Sleep(1100 * time.Millisecond)
	if _, err := c.Write(append(bytes.Repeat(mp3test.Frame(1), 10), frameStart...)); err != nil {
		t.Fatal(err)
	}
	var timing *mount.Timing
	eventually.True(t, 5*time.Second, "the timing to be recorded", func() bool {
		if st := h.mount.Status(); st.Source != nil {
			timing = st.Source.Timing
		}
		return timing != nil
	})
	// Twenty frames of 1152 samples at 44100 Hz.
	if want := time.Duration(20*1152) * time.Second / 44100; timing.Audio != want || timing.Speed <= 0 || timing.Estimated {
		t.Errorf("timing = %+v, want %s of audio, a speed and no drift estimate yet", *timing, want)
	}
}

// unpacedFrames returns seconds of MPEG audio frames, about 38 a second.
func unpacedFrames(seconds int) []byte {
	return bytes.Repeat(mp3test.Frame(1), seconds*44100/1152)
}

// TestSourceUnpacedThrottled checks that a source sending audio more
// than unpaced_allowance ahead of real time is read at real-time pace.
func TestSourceUnpacedThrottled(t *testing.T) {
	h := newHarnessWith(t, 10*time.Second, func(mc *config.Mount) { mc.UnpacedAllowance = config.Duration(time.Second) })
	c := sourceConn(t, h, "audio/mpeg")
	start := time.Now()
	audio := unpacedFrames(6)
	go func() { _, _ = c.Write(audio) }() // The write blocks once Skywave throttles.
	total := len(audio) - 417             // The last frame waits for the next header.
	eventually.True(t, 5*time.Second, "all the audio to be read", func() bool { return len(bytes.Join(chunks(h), nil)) >= total })
	// Six seconds of audio with a one-second allowance: reads after the
	// first wait until the audio is back within it. A read takes at most
	// frameBufferSize, about four seconds of this audio, so the last
	// one comes at least a second after the first.
	if d := time.Since(start); d < 900*time.Millisecond {
		t.Errorf("six seconds of audio were read within %s, despite a one-second allowance", d)
	}
	if !strings.Contains(h.logs.String(), "id=SW-SOURCE-UNPACED") || !strings.Contains(h.logs.String(), "reads it at real-time pace") {
		t.Errorf("the throttle was not logged:\n%s", h.logs.String())
	}
	if !slices.ContainsFunc(h.events.Get(), func(e observe.Event) bool {
		return e.Name == observe.EventSourceUnpaced && observetest.Field(e, "speed") != ""
	}) {
		t.Errorf("the throttle sent no source_unpaced event: %+v", h.events.Get())
	}
}

// TestSourceUnpacedRefused checks that a mount whose unpaced_source is
// refuse disconnects a source that runs too far ahead.
func TestSourceUnpacedRefused(t *testing.T) {
	h := newHarnessWith(t, 10*time.Second, func(mc *config.Mount) {
		mc.UnpacedAllowance, mc.UnpacedSource = config.Duration(time.Second), config.UnpacedRefuse
	})
	c := sourceConn(t, h, "audio/mpeg")
	if _, err := c.Write(unpacedFrames(3)); err != nil {
		t.Fatal(err)
	}
	eventually.True(t, 5*time.Second, "the source to be refused", func() bool {
		return strings.Contains(h.logs.String(), "the mount's unpaced_source is refuse.")
	})
	if !strings.Contains(h.logs.String(), "id=SW-SOURCE-UNPACED") {
		t.Errorf("the refusal has no message ID:\n%s", h.logs.String())
	}
	eventually.True(t, 5*time.Second, "the source to be detached", func() bool { return h.mount.Feed() == nil })
	eventually.True(t, 5*time.Second, "the end event", func() bool {
		return slices.ContainsFunc(h.events.Get(), func(e observe.Event) bool {
			return e.Name == observe.EventSourceEnded && observetest.Field(e, "reason") == "unpaced"
		})
	})
}

// TestSourceUnpacedWithoutGranule checks that an Ogg source whose pages
// give no granule position still has its pace measured from the
// packets they hold, and is refused when it runs too far ahead.
func TestSourceUnpacedWithoutGranule(t *testing.T) {
	h := newHarnessWith(t, 10*time.Second, func(mc *config.Mount) {
		mc.UnpacedAllowance, mc.UnpacedSource = config.Duration(time.Second), config.UnpacedRefuse
	})
	c := sourceConn(t, h, "audio/ogg")
	pages := append(oggtest.Page(1, 0, oggtest.BOS, 0, false, []byte("OpusHead\x01\x02\x38\x01\x80\xbb\x00\x00\x00\x00\x00")),
		oggtest.Page(1, 1, 0, 0, false, []byte("OpusTags\x00\x00\x00\x00\x00\x00\x00\x00"))...)
	packets := make([][]byte, 50) // One second of 20 ms packets.
	for i := range packets {
		packets[i] = []byte{0xF8, byte(i)}
	}
	for seq := range uint32(4) {
		pages = append(pages, oggtest.Page(1, 2+seq, 0, -1, false, packets...)...)
	}
	if _, err := c.Write(pages); err != nil {
		t.Fatal(err)
	}
	eventually.True(t, 5*time.Second, "the source to be refused", func() bool {
		return strings.Contains(h.logs.String(), "the mount's unpaced_source is refuse.")
	})
}
