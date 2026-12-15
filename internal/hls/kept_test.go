// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package hls

import (
	"bytes"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/stream"
)

// TestKeptSongsOfEarlySource checks that songs are found however far
// ahead of real time a source sends, which moves the segments' dates
// away from when they arrived.
func TestKeptSongsOfEarlySource(t *testing.T) {
	set := Settings{Enabled: true, Segment: time.Second, Window: 3, Rewind: 30 * time.Second}
	s := NewSegmenter(set, 0)
	start := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	// Each chunk holds a second of audio and arrives 500 ms after the
	// one before, so the last is dated 30 seconds after it arrived.
	s.now = stepClock(start, 500*time.Millisecond)
	s.Start("audio/aac")
	for i := range 60 {
		md := entry(t, fmt.Sprintf("Song %d", i/20))
		s.Chunk(bytes.Join(aacFrames(43), nil), true, stream.Media{Samples: 43 * 1024, Rate: 44100}, nil, md)
	}
	kept := s.Snapshot().Rewind().KeptSongs()
	at := func(chunk int) time.Time { return start.Add(time.Duration(chunk+1) * 500 * time.Millisecond) }
	for i, want := range []Kept{KeptNone, KeptPartial, KeptFull} {
		var ended time.Time
		if i < 2 {
			ended = at((i + 1) * 20)
		}
		if got := kept.Kept(fmt.Sprintf("Song %d", i), at(i*20), ended); got != want {
			t.Errorf("song %d: %q, want %q", i, got, want)
		}
	}
}

func TestKeptSongs(t *testing.T) {
	base := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	at := func(sec int) time.Time { return base.Add(time.Duration(sec) * time.Second) }
	// Four-second segments from second 100 on: the end of A, all of B, a
	// moment without a song, A again, and C, which still plays.
	snap := &Snapshot{Enabled: true, Packaged: true, Running: true, currentFrom: at(200)}
	for sec := 100; sec < 200; sec += 4 {
		song := "A"
		switch {
		case sec >= 180:
			song = "C"
		case sec >= 148:
		case sec >= 140:
			song = ""
		case sec >= 120:
			song = "B"
		}
		snap.Segments = append(snap.Segments, &Segment{from: at(sec), to: at(sec + 3), Song: song})
	}
	snap.Window = len(snap.Segments)
	var playing time.Time
	for _, c := range []struct {
		what, song     string
		started, ended time.Time
		want           Kept
	}{
		{"playing", "C", at(180), playing, KeptFull},
		{"a repeat, whole", "A", at(148), at(180), KeptFull},
		{"whole", "B", at(120), at(140), KeptFull},
		{"its start has left", "A", at(50), at(120), KeptPartial},
		{"its start is the oldest audio", "A", at(100), at(120), KeptFull},
		{"all of it has left", "A", at(10), at(50), KeptNone},
		{"never heard over HLS", "D", at(150), at(170), KeptNone},
		{"just started", "D", at(200), playing, KeptFull},
		{"just started to be cut", "D", at(150), playing, KeptPartial},
	} {
		if got := snap.KeptSongs().Kept(c.song, c.started, c.ended); got != c.want {
			t.Errorf("%s: %q, want %q", c.what, got, c.want)
		}
	}

	// Only what the playlist lists counts, not what is kept after it.
	short := *snap
	short.Window = 5
	if got := short.KeptSongs().Kept("B", at(120), at(140)); got != KeptNone {
		t.Errorf("a song that left the playlist: %q, want none", got)
	}
	// Off air, the audio kept can still be played.
	off := *snap
	off.Running = false
	if got := off.KeptSongs().Kept("B", at(120), at(140)); got != KeptFull {
		t.Errorf("off air: %q, want full", got)
	}
	// While a stream without HLS plays, the playlist cannot be loaded.
	other := *snap
	other.Packaged = false
	if got := other.KeptSongs().Kept("B", at(120), at(140)); got != KeptNone {
		t.Errorf("while another format plays: %q, want none", got)
	}
}

// TestKeptSongsFoundOnce checks that the songs of a published snapshot,
// and of its Rewind, are found once and shared by every request, and
// found anew for the next snapshot.
func TestKeptSongsFoundOnce(t *testing.T) {
	set := Settings{Enabled: true, Segment: time.Second, Window: 3, Rewind: 30 * time.Second}
	s := NewSegmenter(set, 0)
	s.now = stepClock(time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC), time.Second)
	s.Start("audio/aac")
	chunk := func(i int) {
		s.Chunk(bytes.Join(aacFrames(43), nil), true, stream.Media{Samples: 43 * 1024, Rate: 44100}, nil, entry(t, fmt.Sprintf("Song %d", i)))
	}
	for i := range 10 {
		chunk(i)
	}
	snap := s.Snapshot()
	same := func(a, b KeptSongs) bool {
		return reflect.ValueOf(a.runs).Pointer() == reflect.ValueOf(b.runs).Pointer()
	}
	if !same(snap.Rewind().KeptSongs(), snap.Rewind().KeptSongs()) {
		t.Error("the songs of a snapshot's Rewind were found again for another request")
	}
	if same(snap.KeptSongs(), snap.Rewind().KeptSongs()) {
		t.Error("a snapshot and its Rewind share the songs they list")
	}
	chunk(10)
	if same(s.Snapshot().Rewind().KeptSongs(), snap.Rewind().KeptSongs()) {
		t.Error("a newer snapshot reused the songs of the one before")
	}
}
