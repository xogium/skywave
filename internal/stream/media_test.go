// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package stream

import (
	"slices"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/meta"
)

func TestTimeline(t *testing.T) {
	var tl Timeline
	tl.Add(Media{})
	tl.Add(Media{Samples: 100})
	tl.Add(Media{Rate: 48000})
	if got := tl.Duration(); got != 0 {
		t.Errorf("chunks without a length counted %s", got)
	}
	for range 50 {
		tl.Add(Media{Samples: 960, Rate: 48000}) // 20 ms each.
	}
	if got := tl.Duration(); got != time.Second {
		t.Errorf("fifty 20 ms chunks counted %s, want 1s", got)
	}
	// A new sample rate keeps what was counted at the old one.
	tl.Add(Media{Samples: 1152, Rate: 44100})
	if got, want := tl.Duration(), time.Second+1152*time.Second/44100; got != want {
		t.Errorf("after a rate change the timeline is %s, want %s", got, want)
	}
	// Exact at a rate that does not divide a second evenly.
	var exact Timeline
	for range 44100 {
		exact.Add(Media{Samples: 1152, Rate: 44100})
	}
	if got := exact.Duration(); got != 1152*time.Second {
		t.Errorf("44100 frames of 1152 samples counted %s, want exactly 19m12s", got)
	}
	// A corrupt chunk counts at most an hour.
	var huge Timeline
	huge.Add(Media{Samples: 1 << 62, Rate: 8000})
	if got := huge.Duration(); got != time.Hour {
		t.Errorf("a chunk claiming centuries counted %s, want 1h", got)
	}
}

// TestOutputTimeline checks that an Output counts the audio of the
// chunks it publishes, and only those, across a takeover that continues
// the stream, one that restarts it, and a gap without a stream.
func TestOutputTimeline(t *testing.T) {
	o := NewOutput(1<<20, 64, 0)
	frame := Media{Samples: 4800, Rate: 48000} // 100 ms.
	a := o.Start("audio/ogg")
	a.WriteMedia([]byte("a1"), true, frame)
	a.WriteMedia([]byte("a2"), false, frame)
	a.WriteMedia([]byte("setup"), false, Media{})
	if got := o.MediaTime(); got != 200*time.Millisecond {
		t.Fatalf("after two frames the timeline is %s, want 200ms", got)
	}

	// A new Feed's chunks count only once it publishes.
	b := o.Start("audio/ogg")
	b.WriteMedia([]byte("b1"), true, frame)
	if a.WriteMedia([]byte("a3"), true, frame) {
		t.Error("a replaced Feed's write was kept")
	}
	if got := o.MediaTime(); got != 200*time.Millisecond {
		t.Errorf("a waiting Feed's or a replaced Feed's chunk counted: %s", got)
	}
	a.Close(nil)
	<-b.Settled()
	if b.Outcome() != Continued {
		t.Fatalf("Outcome = %v, want Continued", b.Outcome())
	}
	if got := o.MediaTime(); got != 300*time.Millisecond {
		t.Errorf("after a takeover that continued the stream the timeline is %s, want 300ms", got)
	}

	// A stream that cannot continue restarts, and the timeline goes on.
	c := o.Start("audio/mpeg")
	c.WriteMedia([]byte("c1"), true, Media{Samples: 1152, Rate: 48000})
	b.Close(nil)
	<-c.Settled()
	if c.Outcome() != Restarted {
		t.Fatalf("Outcome = %v, want Restarted", c.Outcome())
	}
	if got := o.MediaTime(); got != 324*time.Millisecond {
		t.Errorf("after a restart the timeline is %s, want 324ms", got)
	}

	// A gap without a stream changes nothing.
	c.Close(nil)
	d := o.Start("audio/mpeg")
	d.WriteMedia([]byte("d1"), true, Media{Samples: 1152, Rate: 48000})
	if got := o.MediaTime(); got != 348*time.Millisecond {
		t.Errorf("after a gap the timeline is %s, want 348ms", got)
	}
	d.Close(nil)
}

// TestReaderChunkMedia checks that a reader receives each chunk's
// length, so that a fallback forwarding chunks can pass it on.
func TestReaderChunkMedia(t *testing.T) {
	r := NewRing(1<<20, 16, 0)
	r.AppendMedia([]byte("x"), true, Media{Samples: 960, Rate: 48000})
	r.AppendContinuation([]byte("y"))
	rd := r.NewReader(1 << 20)
	for _, want := range []Media{{Samples: 960, Rate: 48000}, {}} {
		c, ok, err := rd.Next()
		if !ok || err != nil || c.Media != want {
			t.Errorf("Next = %+v, %v, %v; want media %+v", c, ok, err, want)
		}
	}
}

// TestOutputHistory checks that the Output records the metadata of the
// chunks it publishes, from any Feed, once per change, and only once a
// chunk carries it.
func TestOutputHistory(t *testing.T) {
	o := NewOutput(1<<20, 64, 0)
	o.History().SetSize(10)
	frame := Media{Samples: 4800, Rate: 48000}
	a := o.Start("audio/ogg")
	a.SetMetadata(meta.NewBlock("One"))
	if n := len(o.History().Entries()); n != 0 {
		t.Fatalf("metadata no chunk carries yet was recorded: %d entries", n)
	}
	a.WriteMedia([]byte("a1"), true, frame)
	a.WriteMedia([]byte("a2"), true, frame)
	a.SetMetadata(meta.NewBlock("Two"))
	a.WriteMedia([]byte("a3"), true, frame)
	a.SetMetadata(meta.NewBlock("Two")) // The same again: not a change.
	a.WriteMedia([]byte("a4"), true, frame)

	// A Feed that takes over records its metadata when it publishes.
	b := o.Start("audio/ogg")
	b.SetMetadata(meta.NewBlock("Three"))
	b.WriteMedia([]byte("b1"), true, frame)
	a.Close(nil)
	<-b.Settled()

	var got []string
	for _, e := range o.History().Entries() {
		got = append(got, e.Block.Title())
	}
	if want := []string{"Three", "Two", "One"}; !slices.Equal(got, want) {
		t.Errorf("history = %v, want %v, newest first", got, want)
	}
}

func TestOutputMetadataChanged(t *testing.T) {
	o := NewOutput(1<<20, 64, 0)
	frame := Media{Samples: 4800, Rate: 48000}
	closed := func(ch <-chan struct{}) bool {
		select {
		case <-ch:
			return true
		default:
			return false
		}
	}
	ch := o.MetadataChanged()
	a := o.Start("audio/ogg")
	a.SetMetadata(meta.NewBlock("One"))
	if closed(ch) {
		t.Error("metadata of a Feed that has not published signaled a change")
	}
	a.WriteMedia([]byte("a1"), true, frame)
	if !closed(ch) || o.Metadata().Title() != "One" {
		t.Errorf("publishing did not signal its metadata, %v", o.Metadata())
	}
	ch = o.MetadataChanged()
	a.SetMetadata(meta.NewBlock("Two"))
	if !closed(ch) || o.Metadata().Title() != "Two" {
		t.Error("new metadata of the shown Feed did not signal a change")
	}
	ch = o.MetadataChanged()
	a.Close(nil)
	if !closed(ch) || o.Metadata() != nil {
		t.Error("the end of the stream did not signal a change")
	}
}
