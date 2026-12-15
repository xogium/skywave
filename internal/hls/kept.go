// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package hls

import "time"

// Kept says how much of a song's audio a Snapshot lists.
type Kept string

// The values of Kept.
const (
	// KeptFull is for a song whose audio is listed from its start on.
	KeptFull Kept = "full"
	// KeptPartial is for a song whose start is no longer listed.
	KeptPartial Kept = "partial"
	// KeptNone is for a song with no audio listed.
	KeptNone Kept = "none"
)

// songSlack is how far apart the song log and the segments may time the
// arrival of the same audio: both read the clock while the same chunk is
// published.
const songSlack = time.Second

// songRun is consecutive listed segments of one song, which arrived
// between from and to.
type songRun struct {
	from, to time.Time
	// first says that the run begins the list, so that audio of the song
	// before it may have left.
	first bool
}

// KeptSongs tells which songs a Snapshot lists the audio of.
type KeptSongs struct {
	// playable is set when the Snapshot's playlist can be loaded.
	playable bool
	// cutting is when the segment being cut began to arrive, and running
	// says that there is a stream to cut.
	cutting time.Time
	running bool
	runs    map[string][]songRun
}

// KeptSongs finds the songs of the segments s lists, once for each
// snapshot a Segmenter publishes.
func (s *Snapshot) KeptSongs() KeptSongs {
	if s.shared == nil {
		return s.keptSongs()
	}
	p := &s.shared.keptWindow
	if s.skip {
		p = &s.shared.keptRewind
	}
	p.once.Do(func() { p.songs = s.keptSongs() })
	return p.songs
}

// keptSongs finds the songs of the segments s lists.
func (s *Snapshot) keptSongs() KeptSongs {
	k := KeptSongs{playable: s.Enabled && s.Packaged, cutting: s.currentFrom, running: s.Running, runs: map[string][]songRun{}}
	listed := s.Listed()
	for i := 0; i < len(listed); {
		from := i
		for i < len(listed) && listed[i].Song == listed[from].Song {
			i++
		}
		last := listed[i-1]
		k.runs[last.Song] = append(k.runs[last.Song], songRun{from: listed[from].from, to: last.to, first: from == 0})
	}
	return k
}

// Kept returns how much is listed of the song named name, which started
// at started and ended at ended, or is still playing when ended is zero.
func (k KeptSongs) Kept(name string, started, ended time.Time) Kept {
	if !k.playable {
		return KeptNone
	}
	for _, r := range k.runs[name] {
		if r.to.Before(started.Add(-songSlack)) || !ended.IsZero() && r.from.After(ended.Add(songSlack)) {
			continue
		}
		if r.first && r.from.After(started.Add(songSlack)) {
			return KeptPartial
		}
		return KeptFull
	}
	switch {
	case !ended.IsZero() || !k.running:
		return KeptNone
	case k.cutting.After(started.Add(songSlack)):
		return KeptPartial
	}
	// The song's first segment is still being cut.
	return KeptFull
}
