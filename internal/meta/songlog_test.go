// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package meta

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// songEntry returns a block for song with the field name set to value.
func songEntry(t *testing.T, song, name, value string) *Block {
	t.Helper()
	var f Fields
	if err := f.Set(name, value); err != nil {
		t.Fatal(err)
	}
	return NewEntry(song, &f)
}

// logged describes the songs of l at now, newest first.
func logged(l *SongLog, now time.Time) []string {
	var out []string
	for _, s := range l.Songs(now) {
		line := fmt.Sprintf("%s %d", s.Block.Title(), s.Start/time.Second)
		if s.Ended {
			line += fmt.Sprintf("-%d", s.End/time.Second)
		}
		out = append(out, line)
	}
	return out
}

func TestSongLog(t *testing.T) {
	start := time.Unix(1_800_000_000, 0)
	// Each step is one call at a second since start, with the position
	// of its audio in seconds.
	type step struct {
		at, position int
		play         string // Or "-" for Stop and "" for no metadata.
	}
	for _, tt := range []struct {
		name  string
		steps []step
		want  []string
	}{
		{"songs end where the next starts", []step{{0, 0, "A"}, {200, 200, "B"}, {300, 300, "C"}}, []string{"C 300", "B 200-300", "A 0-200"}},
		{"untitled audio ends a song", []step{{0, 10, "A"}, {50, 60, ""}, {100, 110, "B"}}, []string{"B 110", "A 10-60"}},
		{"the end of the stream ends a song", []step{{0, 0, "A"}, {50, 50, "-"}}, []string{"A 0-50"}},
		{"a source that reconnects", []step{{0, 0, "A"}, {50, 50, ""}, {52, 52, "A"}}, []string{"A 0"}},
		{"a source that restarts its stream", []step{{0, 0, "A"}, {50, 50, "-"}, {52, 50, "A"}, {90, 88, "B"}}, []string{"B 88", "A 0-88"}},
		{"the same song much later", []step{{0, 0, "A"}, {50, 50, "-"}, {600, 50, "A"}}, []string{"A 50", "A 0-50"}},
		{"the same song after another", []step{{0, 0, "A"}, {5, 5, "B"}, {10, 10, "A"}}, []string{"A 10", "B 5-10", "A 0-5"}},
		{"nothing played", []step{{0, 0, ""}, {1, 1, "-"}}, nil},
		{"old songs are dropped", []step{{0, 0, "A"}, {100, 100, "B"}, {3000, 3000, "C"}, {3701, 3701, "D"}}, []string{"D 3701", "C 3000-3701", "B 100-3000"}},
	} {
		var l SongLog
		l.SetKeep(time.Hour, start)
		now := start
		for _, s := range tt.steps {
			now = start.Add(time.Duration(s.at) * time.Second)
			position := time.Duration(s.position) * time.Second
			switch s.play {
			case "-":
				l.Stop(position, now)
			case "":
				l.Play(nil, position, now)
			default:
				l.Play(NewBlock(s.play), position, now)
			}
		}
		if got := logged(&l, now); !slices.Equal(got, tt.want) {
			t.Errorf("%s: the log holds %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestSongLogFields(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	var l SongLog
	l.Play(NewBlock("A"), 0, now)
	if l.On() || len(l.Songs(now)) != 0 {
		t.Error("a log that is off recorded a song")
	}
	l.SetKeep(time.Hour, now)
	l.Play(NewBlock("A"), 0, now)
	l.Play(songEntry(t, "A", "album", "Album"), 5*time.Second, now.Add(5*time.Second))
	got := l.Songs(now)
	if len(got) != 1 || got[0].Start != 0 || !got[0].At.Equal(now) || len(got[0].Block.Fields()) != 1 {
		t.Errorf("after a change of fields, the log holds %+v, want one song with its new fields from where it started", got)
	}
	// A song without a text is none.
	l.Play(songEntry(t, "", "album", "Album"), 9*time.Second, now)
	if got := logged(&l, now); !slices.Equal(got, []string{"A 0-9"}) {
		t.Errorf("after fields without a song, the log holds %q", got)
	}
	l.SetKeep(0, now)
	if l.On() || len(l.Songs(now)) != 0 || l.bytes != 0 {
		t.Error("turning the log off did not empty it")
	}
}

// TestSongLogHolds checks that the log keeps no block's held value alive,
// for a new song and for one whose fields change, and leaves the block it
// was given, which others share, as it was.
func TestSongLogHolds(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	var l SongLog
	l.SetKeep(time.Hour, now)
	for _, album := range []string{"First", "Second"} {
		b := songEntry(t, "A", "album", album)
		b.Hold("cover")
		l.Play(b, 0, now)
		got := l.Songs(now)
		if len(got) != 1 || !got[0].Block.Equal(b) || got[0].Block.held != nil {
			t.Errorf("album %s: the log holds %+v, want one song with its fields and nothing held", album, got)
		}
		if b.held != "cover" {
			t.Errorf("album %s: the log changed what the block holds to %v", album, b.held)
		}
	}
}

func TestSongLogLimits(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	var l SongLog
	l.SetKeep(24*time.Hour, now)
	for i := range maxSongs + 50 {
		l.Play(NewBlock(fmt.Sprintf("Song %d", i)), time.Duration(i)*time.Second, now)
	}
	got := l.Songs(now)
	if len(got) != maxSongs || got[0].Block.Title() != fmt.Sprintf("Song %d", maxSongs+49) || got[0].Ended {
		t.Errorf("the log holds %d songs, newest %q, want the newest %d", len(got), got[0].Block.Title(), maxSongs)
	}
	large := strings.Repeat("x", MaxValue)
	for i := range maxSongs {
		l.Play(songEntry(t, fmt.Sprintf("Large %d", i), "comment", large), 0, now)
		total := 0
		for _, s := range l.songs {
			total += s.Block.size()
		}
		if total != l.bytes || total > maxSongBytes {
			t.Fatalf("the log counts %d bytes and holds %d, of at most %d", l.bytes, total, maxSongBytes)
		}
	}
	if n := len(l.Songs(now)); n < 100 || n >= maxSongs {
		t.Errorf("the log holds %d songs with large fields", n)
	}
}

func TestParseLength(t *testing.T) {
	for value, want := range map[string]time.Duration{
		"00:04:20": 260 * time.Second, "4:20": 260 * time.Second, "04:20.5": 260500 * time.Millisecond, "1:00:00": time.Hour,
		"260": 260 * time.Second, " 260.25 ": 260250 * time.Millisecond, "24:00:00": 24 * time.Hour, "90:00": 90 * time.Minute,
		"": 0, "0": 0, "00:00:00": 0, "24:00:01": 0, "260000": 0, "4:60": 0, "4:5": 0, "1:2:3:4": 0, "-5": 0, "+5": 0, "4:20.": 0,
		"four": 0, "4 min": 0, ":20": 0, "1e3": 0, "99999999999999999999": 0, "1.0000000001": 0, "٤": 0,
	} {
		if got, ok := ParseLength(value); ok != (want != 0) || ok && got != want {
			t.Errorf("ParseLength(%q) = %s, %t; want %s", value, got, ok, want)
		}
	}
}

func FuzzParseLength(f *testing.F) {
	for _, s := range []string{"00:04:20", "4:20.5", "260", "99:99:99", "1.", ":", ""} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, value string) {
		if d, ok := ParseLength(value); ok && (d <= 0 || d > maxLength) {
			t.Errorf("ParseLength(%q) = %s, which is out of range", value, d)
		}
	})
}
