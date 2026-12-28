// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package stream

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/codec/flac/flactest"
	"github.com/xogium/skywave/internal/meta"
)

// readNow returns what rd has to read now, whether it begins a different
// stream, and the read's error.
func readNow(rd *Reader) (string, bool, error) {
	bufs, err := rd.Read(nil, 1<<20)
	return string(bytes.Join(bufs, nil)), rd.Boundary(), err
}

func TestOutputStartsAStreamAtOnce(t *testing.T) {
	o := NewOutput(1<<20, 64, 0)
	if _, _, ok := o.Join(0); ok {
		t.Fatal("an Output without a Feed has a stream running")
	}
	f := o.Start("audio/mpeg")
	rd, ct, ok := o.Join(0)
	if !ok || ct != "audio/mpeg" {
		t.Fatalf("Join after Start = %v, %q; want a stream of audio/mpeg", ok, ct)
	}
	if f.Outcome() != Unpublished {
		t.Errorf("Outcome before any data = %v, want Unpublished", f.Outcome())
	}
	f.Write([]byte("a"))
	if got, boundary, err := readNow(rd); got != "a" || boundary || err != nil {
		t.Errorf("read %q, boundary %t, %v; want \"a\", false, nil", got, boundary, err)
	}
	if f.Outcome() != Started {
		t.Errorf("Outcome = %v, want Started", f.Outcome())
	}
	f.Close(nil)
	if _, _, err := readNow(rd); !errors.Is(err, ErrEnded) {
		t.Errorf("after Close, Read = %v, want ErrEnded", err)
	}
	if _, _, ok := o.Join(0); ok {
		t.Error("the stream outlived its only Feed")
	}

	// A Feed that closes before writing anything ends the stream that
	// started for it.
	g := o.Start("audio/mpeg")
	rd, _, _ = o.Join(0)
	g.Close(nil)
	if _, _, err := readNow(rd); !errors.Is(err, ErrEnded) {
		t.Errorf("after a Feed closed without data, Read = %v, want ErrEnded", err)
	}
}

func TestOutputTakeoverWaitsForTheOldFeed(t *testing.T) {
	o := NewOutput(1<<20, 64, 0)
	old := o.Start("audio/ogg")
	old.SetKey("ogg")
	old.SetMetadata(meta.NewBlock("Old"))
	old.Write([]byte("A"))
	rd, _, _ := o.Join(1 << 20)
	if got, _, _ := readNow(rd); got != "A" {
		t.Fatalf("read %q, want \"A\"", got)
	}

	cur := o.Start("application/ogg") // Another Ogg content type.
	cur.SetKey("ogg")
	old.Write([]byte("late")) // Discarded: no longer the newest.
	cur.WriteContinuation([]byte("h"))
	cur.SetSetup(NewSetup([]byte("<h>")))
	cur.Write([]byte("B"))
	if got, _, _ := readNow(rd); got != "" {
		t.Errorf("before the old Feed closed, read %q, want nothing", got)
	}
	if b := o.Metadata(); b == nil || b.Title() != "Old" {
		t.Errorf("before the switch, Metadata = %v, want the old Feed's", b)
	}
	if settled(cur) {
		t.Errorf("the new Feed settled before it was published")
	}
	old.Close([]byte("end"))
	if !settled(cur) {
		t.Errorf("the new Feed did not settle when it was published")
	}
	if got, boundary, _ := readNow(rd); got != "end" || boundary {
		t.Errorf("read %q, boundary %t; want the old stream's end, \"end\", and no boundary", got, boundary)
	}
	if got, boundary, err := readNow(rd); got != "hB" || !boundary || err != nil {
		t.Errorf("read %q, boundary %t, %v; want \"hB\", true, nil", got, boundary, err)
	}
	if cur.Outcome() != Continued {
		t.Errorf("Outcome = %v, want Continued", cur.Outcome())
	}
	if o.Metadata() != nil {
		t.Errorf("after the switch, Metadata = %v, want the new Feed's, none", o.Metadata())
	}
	if ct, _ := o.ContentType(); ct != "audio/ogg" {
		t.Errorf("the continued stream's content type is %q, want the one listeners were sent, audio/ogg", ct)
	}
	// A listener joining now starts with the new Feed's setup.
	late, _, _ := o.Join(1)
	if got, _, _ := readNow(late); got != "<h>B" {
		t.Errorf("a new listener read %q, want \"<h>B\"", got)
	}
	cur.Write([]byte("C"))
	if got, boundary, _ := readNow(rd); got != "C" || boundary {
		t.Errorf("read %q, boundary %t; want \"C\", false", got, boundary)
	}
	cur.Close(nil)
	if _, _, err := readNow(rd); !errors.Is(err, ErrEnded) {
		t.Errorf("after the last Feed closed, Read = %v, want ErrEnded", err)
	}
}

func TestOutputTakeoverByAnotherKind(t *testing.T) {
	o := NewOutput(1<<20, 64, 0)
	old := o.Start("audio/flac")
	old.SetKey("codec=flac sample_rate=44100")
	old.Write([]byte("A"))
	rd, _, _ := o.Join(1 << 20)
	cur := o.Start("audio/flac")
	cur.SetKey("codec=flac sample_rate=48000") // Same content type, but a stream it cannot continue.
	cur.Write([]byte("B"))
	old.Close(nil)
	if got, _, err := readNow(rd); got != "A" || err != nil {
		t.Errorf("read %q, %v; want \"A\"", got, err)
	}
	if _, _, err := readNow(rd); !errors.Is(err, ErrEnded) {
		t.Errorf("then Read = %v, want ErrEnded", err)
	}
	if cur.Outcome() != Restarted {
		t.Errorf("Outcome = %v, want Restarted", cur.Outcome())
	}
	if m := cur.Mismatches(); len(m) != 1 || m[0].Field != "sample_rate" {
		t.Errorf("Mismatches = %v, want the sample rate", m)
	}
	next, _, _ := o.Join(1 << 20)
	if got, _, _ := readNow(next); got != "B" {
		t.Errorf("a new listener read %q, want \"B\"", got)
	}
}

// TestOutputTakeoverLimit checks that a new Feed stops waiting for the old
// one to close once it holds the Output's byte limit, and that the old
// Feed's end is then dropped.
func TestOutputTakeoverLimit(t *testing.T) {
	o := NewOutput(4, 64, 0)
	old := o.Start("audio/mpeg")
	old.Write([]byte("A"))
	rd, _, _ := o.Join(1 << 20)
	if got, _, _ := readNow(rd); got != "A" {
		t.Fatalf("read %q, want \"A\"", got)
	}
	cur := o.Start("audio/mpeg")
	cur.Write([]byte("BB"))
	if got, _, _ := readNow(rd); got != "" {
		t.Errorf("below the limit, read %q, want nothing", got)
	}
	cur.Write([]byte("CC"))
	if got, boundary, _ := readNow(rd); got != "BBCC" || !boundary {
		t.Errorf("at the limit, read %q, boundary %t; want \"BBCC\", true", got, boundary)
	}
	old.Close([]byte("end"))
	cur.Write([]byte("D"))
	if got, _, err := readNow(rd); got != "D" || err != nil {
		t.Errorf("read %q, %v; want \"D\": the old Feed's end comes too late", got, err)
	}
}

// TestOutputNewFeedLeavesFirst checks the stream's end when the Feed that
// took over closes before publishing anything.
// settled reports whether f's Settled channel is closed.
func settled(f *Feed) bool {
	select {
	case <-f.Settled():
		return true
	default:
		return false
	}
}

func TestOutputNewFeedLeavesFirst(t *testing.T) {
	for _, oldFirst := range []bool{false, true} {
		o := NewOutput(1<<20, 64, 0)
		old := o.Start("audio/mpeg")
		old.Write([]byte("A"))
		rd, _, _ := o.Join(1 << 20)
		cur := o.Start("audio/mpeg")
		cur.WriteContinuation([]byte("x")) // Not a place to start: held.
		if oldFirst {
			old.Close(nil)
			cur.Close(nil)
		} else {
			cur.Close(nil)
			old.Close(nil)
		}
		if got, _, err := readNow(rd); got != "A" || err != nil {
			t.Errorf("old Feed first %t: read %q, %v; want \"A\"", oldFirst, got, err)
		}
		if _, _, err := readNow(rd); !errors.Is(err, ErrEnded) {
			t.Errorf("old Feed first %t: then Read = %v, want ErrEnded", oldFirst, err)
		}
		if _, _, ok := o.Join(0); ok {
			t.Errorf("old Feed first %t: a stream is still running", oldFirst)
		}
		if !settled(cur) {
			t.Errorf("old Feed first %t: the closed Feed did not settle", oldFirst)
		}
		if cur.Outcome() != Unpublished {
			t.Errorf("old Feed first %t: Outcome = %v, want Unpublished", oldFirst, cur.Outcome())
		}
	}
}

// TestOutputConcurrentTakeovers runs Feeds that take over from each other
// while listeners read, for the race detector.
func TestOutputConcurrentTakeovers(t *testing.T) {
	o := NewOutput(1<<12, 64, 0)
	var wg sync.WaitGroup
	done := make(chan struct{})
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
				}
				rd, _, ok := o.Join(1 << 10)
				if !ok {
					continue
				}
				for range 50 {
					if _, err := rd.Read(nil, 1<<10); err != nil {
						break
					}
					_ = o.Metadata()
				}
			}
		})
	}
	var feeds sync.WaitGroup
	for i := range byte(8) {
		feeds.Go(func() {
			for j := range byte(50) {
				f := o.Start("audio/mpeg")
				f.SetMetadata(meta.NewBlock("T"))
				f.Write([]byte{i, j})
				f.WriteContinuation([]byte{1})
				f.Close([]byte{2})
			}
		})
	}
	feeds.Wait()
	close(done)
	wg.Wait()
	if _, _, ok := o.Join(0); ok {
		t.Error("a stream is still running after every Feed closed")
	}
}

// TestOutputTakeoverWithSmallerMaximum checks that a key's max_ fields
// let a stream follow one whose maximum is the same or larger, and that
// the running stream keeps the maximum its listeners were set up for.
func TestOutputTakeoverWithSmallerMaximum(t *testing.T) {
	o := NewOutput(1<<20, 64, 0)
	first := o.Start("audio/flac")
	first.SetKey("codec=flac max_block_size=4096")
	first.Write([]byte("A"))
	smaller := o.Start("audio/flac")
	smaller.SetKey("codec=flac max_block_size=1152")
	first.Close(nil)
	smaller.Write([]byte("B"))
	if smaller.Outcome() != Continued || smaller.Mismatches() != nil {
		t.Errorf("a smaller maximum gave %v, %v; want Continued and no mismatches", smaller.Outcome(), smaller.Mismatches())
	}
	// Still within what the listeners were first set up for.
	again := o.Start("audio/flac")
	again.SetKey("codec=flac max_block_size=4096")
	smaller.Close(nil)
	again.Write([]byte("C"))
	if again.Outcome() != Continued {
		t.Errorf("the first stream's maximum gave %v, want Continued", again.Outcome())
	}
	larger := o.Start("audio/flac")
	larger.SetKey("codec=flac max_block_size=8192")
	again.Close(nil)
	larger.Write([]byte("D"))
	if larger.Outcome() != Restarted {
		t.Errorf("a larger maximum gave %v, want Restarted", larger.Outcome())
	}
}

// TestOutputInactiveFeedCannotSetMetadata checks that a Feed that has
// been replaced, or has closed, can no longer change the title
// listeners see, even while they still receive its data.
func TestOutputInactiveFeedCannotSetMetadata(t *testing.T) {
	o := NewOutput(1<<20, 64, 0)
	old := o.Start("audio/mpeg")
	old.SetMetadata(meta.NewBlock("Old"))
	old.Write([]byte("A"))
	cur := o.Start("audio/mpeg")
	old.SetMetadata(meta.NewBlock("Late"))
	if b := o.Metadata(); b == nil || b.Title() != "Old" {
		t.Errorf("after a replaced Feed set a title, Metadata = %v, want the title it had, Old", b)
	}
	cur.SetMetadata(meta.NewBlock("New"))
	old.Close(nil)
	cur.Write([]byte("B"))
	if b := o.Metadata(); b == nil || b.Title() != "New" {
		t.Errorf("after the switch, Metadata = %v, want New", b)
	}
	cur.Close(nil)
	cur.SetMetadata(meta.NewBlock("Closed"))
	if b := cur.Metadata(); b == nil || b.Title() != "New" {
		t.Errorf("a closed Feed's metadata became %v, want it kept as New", b)
	}
}

// TestOutputPublishedChunksNeverChange checks that what a listener has
// read stays as it was published while the stream goes on, wraps its
// slots, evicts it, and switches to another Feed: the Output never
// reuses or rewrites a chunk's memory.
func TestOutputPublishedChunksNeverChange(t *testing.T) {
	o := NewOutput(64, 8, 0)
	f := o.Start("audio/mpeg")
	rd, _, _ := o.Join(0)
	var got, want [][]byte
	for i := range 100 {
		chunk := []byte{byte(i), byte(i), byte(i)}
		want = append(want, bytes.Clone(chunk))
		f.Write(chunk)
		bufs, err := rd.Read(nil, 1<<20)
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		got = append(got, bufs...)
		if i == 50 {
			g := o.Start("audio/mpeg")
			f.Close(nil)
			f = g
		}
	}
	f.Close(nil)
	if len(got) != len(want) {
		t.Fatalf("read %d chunks, want %d", len(got), len(want))
	}
	for i := range want {
		if !bytes.Equal(got[i], want[i]) {
			t.Fatalf("chunk %d is %v once the stream went on, want %v as published", i, got[i], want[i])
		}
	}
}

// TestOutputStalledReaderDoesNotBlockTheWriter checks that a reader that
// stops reading neither blocks the Feed nor holds data beyond the
// Output's limits, and that it finds out it fell behind.
func TestOutputStalledReaderDoesNotBlockTheWriter(t *testing.T) {
	o := NewOutput(1024, 16, 0)
	f := o.Start("audio/mpeg")
	stalled, _, _ := o.Join(0)
	f.Write([]byte("first"))
	if got, _, err := readNow(stalled); got != "first" || err != nil {
		t.Fatalf("the reader read %q, %v; want \"first\"", got, err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 100000 {
			f.Write(make([]byte, 100))
		}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the writer was blocked by a reader that does not read")
	}
	if _, err := stalled.Read(nil, 1<<20); !errors.Is(err, ErrLagged) {
		t.Errorf("the stalled reader's Read = %v, want ErrLagged", err)
	}
	// Another reader still reads the newest data.
	fresh, _, _ := o.Join(0)
	f.Write([]byte("new"))
	if got, _, err := readNow(fresh); got != "new" || err != nil {
		t.Errorf("a new reader read %q, %v; want \"new\"", got, err)
	}
	f.Close(nil)
}

// closed reports whether ch is closed.
func closed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func TestOutputChangedAndKey(t *testing.T) {
	o := NewOutput(1<<20, 64, 0)
	if _, ok := o.Key(); ok {
		t.Error("an Output without a stream has a key")
	}
	ch := o.Changed()
	f := o.Start("audio/flac")
	if !closed(ch) {
		t.Error("Changed was not closed when a stream started")
	}
	if _, ok := o.Key(); ok {
		t.Error("an Output whose stream holds no data yet has a key")
	}
	f.SetKey("flac 1")
	if f.Key() != "flac 1" {
		t.Errorf("Feed.Key = %q, want \"flac 1\"", f.Key())
	}
	ch = o.Changed()
	f.Write([]byte("a"))
	if !closed(ch) {
		t.Error("Changed was not closed when the Feed published")
	}
	if key, ok := o.Key(); !ok || key != "flac 1" {
		t.Errorf("Output.Key = %q, %t; want the Feed's, \"flac 1\"", key, ok)
	}
	ch = o.Changed()
	f.Write([]byte("b"))
	if closed(ch) {
		t.Error("Changed was closed by an ordinary write")
	}
	f.Close(nil)
	if !closed(ch) {
		t.Error("Changed was not closed when the stream ended")
	}
}

func TestFeedWriteMedia(t *testing.T) {
	o := NewOutput(1<<20, 64, 0)
	old := o.Start("audio/mpeg")
	if !old.WriteMedia([]byte("a"), true, Media{}) {
		t.Error("WriteMedia by the newest Feed reported its data discarded")
	}
	rd, _, _ := o.Join(1 << 20)
	if !old.WriteMedia([]byte("b"), false, Media{}) {
		t.Error("WriteMedia of a continuation reported it discarded")
	}
	if got, _, _ := readNow(rd); got != "ab" {
		t.Errorf("read %q, want \"ab\"", got)
	}
	o.Start("audio/mpeg")
	if old.WriteMedia([]byte("c"), true, Media{}) {
		t.Error("Forward by a replaced Feed reported its data kept")
	}
}

// TestOutputMetadataFollowsData checks that a title a Feed sets applies
// to the data it writes from then on, including data it holds before it
// is published, so that a listener behind the newest data receives each
// title with the data it belongs to.
func TestOutputMetadataFollowsData(t *testing.T) {
	o := NewOutput(1<<20, 64, 0)
	old := o.Start("audio/mpeg")
	old.SetMetadata(meta.NewBlock("Old"))
	old.Write([]byte("A"))
	rd, _, _ := o.Join(0)
	old.Write([]byte("B"))
	cur := o.Start("audio/mpeg")
	cur.SetMetadata(meta.NewBlock("New"))
	cur.Write([]byte("C"))
	cur.SetMetadata(meta.NewBlock("Next"))
	cur.Write([]byte("D"))
	old.Close(nil)
	cur.Write([]byte("E"))

	type read struct{ data, title string }
	var got []read
	for {
		bufs, err := rd.Read(nil, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		if len(bufs) == 0 {
			break
		}
		got = append(got, read{string(bytes.Join(bufs, nil)), title(rd.Metadata())})
	}
	want := []read{{"B", "Old"}, {"C", "New"}, {"DE", "Next"}}
	if len(got) != len(want) {
		t.Fatalf("reads = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("read %d = %v, want %v", i, got[i], want[i])
		}
	}
	if b := o.Metadata(); title(b) != "Next" {
		t.Errorf("Metadata = %q, want the newest title, Next", title(b))
	}
}

func TestOutputSetLimits(t *testing.T) {
	o := NewOutput(1<<20, 64, 0)
	if o.SetLimits(1<<20, 64) {
		t.Error("new limits are pending on an Output without a stream")
	}
	f := o.Start("audio/mpeg")
	f.Write([]byte("a"))
	if o.SetLimits(1<<20, 64) {
		t.Error("the running stream's own limits are pending")
	}
	if !o.SetLimits(4, 64) {
		t.Error("smaller limits are not pending while a stream runs")
	}
	// The running stream keeps its Ring and its limit.
	f.Write([]byte("bcdefgh"))
	rd, _, _ := o.Join(1 << 20)
	if got, _, _ := readNow(rd); got != "abcdefgh" {
		t.Errorf("the running stream holds %q, want all of it", got)
	}
	f.Close(nil)

	// The next stream starts with the new limit of 4 bytes.
	g := o.Start("audio/mpeg")
	g.Write([]byte("ab"))
	g.Write([]byte("cd"))
	g.Write([]byte("ef"))
	rd, _, _ = o.Join(1 << 20)
	if got, _, _ := readNow(rd); got != "cdef" {
		t.Errorf("the next stream holds %q, want the last 4 bytes", got)
	}
	g.Close(nil)
}

// recordingTap records what an Output hands its Tap.
type recordingTap struct{ calls []string }

func (r *recordingTap) Start(contentType string) { r.calls = append(r.calls, "start "+contentType) }
func (r *recordingTap) Chunk(data []byte, join bool, m Media, setup *Setup, md *meta.Block) {
	call := fmt.Sprintf("chunk %s %v %d", data, join, m.Samples)
	if setup != nil {
		call += fmt.Sprintf(" setup %s", bytes.Join(setup.Parts(), nil))
	}
	if md != nil {
		call += " title " + md.Title()
	}
	r.calls = append(r.calls, call)
}
func (r *recordingTap) Boundary() { r.calls = append(r.calls, "boundary") }
func (r *recordingTap) End()      { r.calls = append(r.calls, "end") }

// TestOutputTap checks that a Tap receives each stream's start, its
// chunks as they are published with their setup data and metadata, a
// boundary where
// another Feed continues the stream, and its end, and that a Tap set
// while a stream runs starts with it.
func TestOutputTap(t *testing.T) {
	o := NewOutput(1<<20, 64, 0)
	tap := &recordingTap{}
	o.SetTap(tap)
	a := o.Start("audio/mpeg")
	a.WriteMedia([]byte("a1"), true, Media{Samples: 1152, Rate: 44100})
	a.SetMetadata(meta.NewBlock("Song A"))
	a.WriteContinuation([]byte("a2"))
	// A stream of another kind replaces it: no end, a new start.
	b := o.Start("audio/flac")
	b.SetSetup(NewSetup([]byte("fLaC"), []byte("info")))
	b.WriteMedia([]byte("b1"), true, Media{Samples: 4096, Rate: 44100})
	a.Close(nil)
	b.WriteMedia([]byte("b2"), true, Media{Samples: 4096, Rate: 44100})
	// A stream of the same kind continues it after a boundary once b
	// has closed.
	d := o.Start("audio/flac")
	d.SetSetup(NewSetup([]byte("fLaC"), []byte("info")))
	d.WriteMedia([]byte("d1"), true, Media{Samples: 4096, Rate: 44100})
	b.Close(nil)
	d.Close(nil)
	want := []string{"start audio/mpeg", "chunk a1 true 1152", "chunk a2 false 0 title Song A", "start audio/flac",
		"chunk b1 true 4096 setup fLaCinfo", "chunk b2 true 4096 setup fLaCinfo",
		"boundary", "chunk d1 true 4096 setup fLaCinfo", "end"}
	if !slices.Equal(tap.calls, want) {
		t.Errorf("the tap received %q, want %q", tap.calls, want)
	}
	c := o.Start("audio/ogg")
	late := &recordingTap{}
	o.SetTap(late)
	c.Close(nil)
	if want := []string{"start audio/ogg", "end"}; !slices.Equal(late.calls, want) {
		t.Errorf("a tap set while a stream ran received %q, want %q", late.calls, want)
	}
}

func TestOutputStreamInfo(t *testing.T) {
	o := NewOutput(1<<20, 64, 0)
	if got := o.StreamInfo(); got != (meta.StreamInfo{}) {
		t.Errorf("an Output without a stream describes it as %+v, want nothing", got)
	}
	f := o.Start("audio/mpeg")
	f.SetKey("codec=mpeg mpeg_version=1 layer=3 sample_rate=44100 channels=2")
	// What the frames say replaces what the source declared.
	f.SetInfo(meta.StreamInfo{Name: "Example", Bitrate: 128, SampleRate: 48000, Channels: 1})
	f.Write([]byte("frame"))
	want := meta.StreamInfo{Name: "Example", Bitrate: 128, SampleRate: 44100, Channels: 2}
	if got := o.StreamInfo(); got != want {
		t.Errorf("StreamInfo = %+v, want %+v", got, want)
	}
}

// TestOutputJoinerIsToldTheLargestBlocks checks that a listener who joins
// native FLAC while a stream with smaller blocks continues one with
// larger ones is told of the larger ones, which may come back, and that
// the data itself stays as it is.
func TestOutputJoinerIsToldTheLargestBlocks(t *testing.T) {
	info := func(block int) []byte {
		b := flactest.StreamInfo(true)
		b[6], b[7] = byte(block>>8), byte(block) //nolint:gosec // The test's sizes fit.
		return b
	}
	start := func(o *Output, block int) *Feed {
		f := o.Start("audio/flac")
		f.SetKey(fmt.Sprintf("codec=flac max_block_size=%d", block))
		f.SetSetup(NewSetup([]byte("fLaC"), info(block)))
		return f
	}
	joined := func(o *Output) []byte {
		rd, _, _ := o.Join(1)
		bufs, err := rd.Read(nil, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		return bytes.Join(bufs, nil)
	}
	o := NewOutput(1<<20, 64, 0)
	live := start(o, 4608)
	live.Write([]byte("A"))
	if got, want := joined(o), "fLaC"+string(info(4608))+"A"; string(got) != want {
		t.Errorf("a listener of the first stream got %x, want %x", got, want)
	}
	fallback := start(o, 1152)
	live.Close(nil)
	fallback.Write([]byte("B"))
	if got, want := joined(o), "fLaC"+string(info(4608))+"B"; string(got) != want {
		t.Errorf("a listener who joined the smaller blocks got %x, want %x", got, want)
	}
	fallback.Write([]byte("C"))
	back := start(o, 4608)
	fallback.Close(nil)
	back.Write([]byte("D"))
	if back.Outcome() != Continued {
		t.Errorf("the larger blocks gave %v, want Continued", back.Outcome())
	}
}

// TestOutputKeyChangeMidStream checks that a source whose parameters
// change while it streams takes the running stream's key along, so that
// it can reconnect with those it had when it left, and no longer with
// those it began with.
func TestOutputKeyChangeMidStream(t *testing.T) {
	const stereo, mono = "codec=mpeg channels=2", "codec=mpeg channels=1"
	o := NewOutput(1<<20, 64, 0)
	src := o.Start("audio/mpeg")
	src.SetKey(stereo)
	src.Write([]byte("A"))
	rd, _, _ := o.Join(1)
	changed := o.Changed()
	src.SetKey(mono)
	src.Write([]byte("B"))
	select {
	case <-changed:
	default:
		t.Error("the change of key was not signaled")
	}
	if key, _ := o.Key(); key != mono {
		t.Errorf("the stream's key is %q, want %q", key, mono)
	}
	if key, _ := rd.Key(); key != mono {
		t.Errorf("the reader's key is %q, want %q", key, mono)
	}
	for _, next := range []struct {
		key  string
		want Outcome
	}{{mono, Continued}, {stereo, Restarted}} {
		f := o.Start("audio/mpeg")
		f.SetKey(next.key)
		src.Close(nil)
		f.Write([]byte("C"))
		if f.Outcome() != next.want {
			t.Errorf("a source with %q gave %v, want %v", next.key, f.Outcome(), next.want)
		}
		src = f
	}
}

// TestHeld checks when an Output says that its stream is only kept open,
// and that those waiting on Changed learn of it.
func TestHeld(t *testing.T) {
	o := NewOutput(1<<16, 64, 0)
	check := func(when string, want bool, act func()) {
		t.Helper()
		before, changed := o.Held(), o.Changed()
		act()
		if o.Held() != want {
			t.Errorf("%s, Held = %v, want %v", when, !want, want)
		}
		if before == want {
			return
		}
		select {
		case <-changed:
		default:
			t.Errorf("%s, Changed was not closed", when)
		}
	}
	first := o.Start("audio/mpeg")
	check("with a source", false, func() { first.Write([]byte("a")) })
	hold := o.Start("audio/mpeg")
	check("once the stream is held", true, hold.Hold)
	check("once the source has closed", true, func() { first.Close(nil) })
	check("after Hold on a closed Feed", true, first.Hold)
	next := o.StartNext("audio/mpeg", nil)
	check("with a silent source waiting", true, func() {})
	check("once that source sends audio", false, func() { o.Activate(next); hold.Close(nil); next.Write([]byte("b")) })
	check("once the source's own Feed holds", true, next.Hold)
	check("once it writes again", false, func() { next.Write([]byte("c")) })
	last := o.StartNext("audio/mpeg", nil)
	check("with only a next Feed left", true, func() { next.Close(nil) })
	check("once the stream has ended", false, func() { last.Close(nil) })
}
