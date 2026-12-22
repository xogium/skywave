// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package meta

import (
	"slices"
	"strconv"
	"strings"
	"time"
)

// Limits on a SongLog, besides how far back it goes.
const (
	// maxSongs is the most songs a SongLog holds.
	maxSongs = 1000
	// maxSongBytes is the most metadata a SongLog's songs hold together.
	maxSongBytes = 1 << 20
	// resumeWithin is how soon after a song ended the same song, with no
	// other in between, counts as that song going on, as when a source
	// reconnects and sends its title again.
	resumeWithin = time.Minute
)

// Song is one song of a SongLog.
type Song struct {
	// Block is the song's newest metadata, without what Hold gave it.
	Block *Block
	// At is when the song's first audio was sent.
	At time.Time
	// Start is the position of the song's first audio on the mount's
	// timeline, the running total of the audio the mount has played.
	Start time.Duration
	// Ended reports whether the song has ended, at the position End and
	// the time EndedAt.
	Ended   bool
	End     time.Duration
	EndedAt time.Time
}

// SongLog records which songs a mount played, when, and where on its
// timeline. Unlike a History, it has one entry per song however often
// the song's other fields change, and knows where each song ended. The
// zero SongLog is off. It is not safe for concurrent use.
type SongLog struct {
	keep  time.Duration
	songs []Song // Oldest first; only the last may not have ended.
	bytes int
}

// SetKeep makes the log keep the songs that ended less than keep ago,
// within its other limits; 0 turns it off and empties it.
func (l *SongLog) SetKeep(keep time.Duration, now time.Time) {
	l.keep = keep
	if keep <= 0 {
		l.songs, l.bytes = nil, 0
		return
	}
	l.trim(now)
}

// On reports whether the log records songs.
func (l *SongLog) On() bool { return l.keep > 0 }

// Play records that the audio from position on, sent at now, has the
// metadata b, which is nil for none. Audio without a song text ends the
// song before it and starts none. The log does not keep what b holds
// alive: it goes back hours, and the cover art of all its songs would
// fill the mount's share of the art store.
func (l *SongLog) Play(b *Block, position time.Duration, now time.Time) {
	if l.keep <= 0 {
		return
	}
	if b == nil || b.Title() == "" {
		l.Stop(position, now)
		return
	}
	b = b.withoutHeld()
	if n := len(l.songs); n > 0 {
		last := &l.songs[n-1]
		if last.Block.Title() == b.Title() && (!last.Ended || now.Sub(last.EndedAt) < resumeWithin) {
			l.bytes += b.size() - last.Block.size()
			last.Block = b
			last.Ended, last.End, last.EndedAt = false, 0, time.Time{}
			l.trim(now)
			return
		}
	}
	l.Stop(position, now)
	l.songs = append(l.songs, Song{Block: b, At: now, Start: position})
	l.bytes += b.size()
	l.trim(now)
}

// Stop records that the song playing, if any, ended at position.
func (l *SongLog) Stop(position time.Duration, now time.Time) {
	if n := len(l.songs); n > 0 && !l.songs[n-1].Ended {
		s := &l.songs[n-1]
		s.Ended, s.End, s.EndedAt = true, position, now
	}
}

// trim drops the oldest songs beyond the log's limits, but never the
// one playing.
func (l *SongLog) trim(now time.Time) {
	drop := 0
	for drop < len(l.songs) {
		s := &l.songs[drop]
		if !s.Ended || now.Sub(s.EndedAt) < l.keep && len(l.songs)-drop <= maxSongs && l.bytes <= maxSongBytes {
			break
		}
		l.bytes -= s.Block.size()
		drop++
	}
	l.songs = slices.Delete(l.songs, 0, drop)
}

// Songs returns the songs kept at now, newest first.
func (l *SongLog) Songs(now time.Time) []Song {
	l.trim(now)
	out := slices.Clone(l.songs)
	slices.Reverse(out)
	return out
}

// size returns about how much memory b's metadata takes.
func (b *Block) size() int {
	n := len(b.data) + len(b.title)
	for _, f := range b.fields {
		n += len(f.Name) + len(f.Value)
	}
	return n
}

// maxLength is the longest song length ParseLength accepts.
const maxLength = 24 * time.Hour

// ParseLength returns the length that the value of a duration field
// gives: HH:MM:SS, MM:SS or a number of seconds, any of them with
// decimals after the seconds. It reports false for anything else, and
// for a length of zero or more than a day.
func ParseLength(value string) (time.Duration, bool) {
	value = strings.TrimSpace(value)
	whole, decimals, hasDecimals := strings.Cut(value, ".")
	parts := strings.Split(whole, ":")
	if len(parts) > 3 || hasDecimals && !digits(decimals, 9) {
		return 0, false
	}
	var seconds int64
	for i, p := range parts {
		n, err := strconv.ParseInt(p, 10, 64)
		if !digits(p, 6) || err != nil || i > 0 && (n > 59 || len(p) != 2) {
			return 0, false
		}
		seconds = seconds*60 + n
	}
	d := time.Duration(min(seconds, 2*int64(maxLength/time.Second))) * time.Second
	if hasDecimals {
		nanos, err := strconv.ParseInt((decimals + "000000000")[:9], 10, 64)
		if err != nil {
			return 0, false
		}
		d += time.Duration(nanos)
	}
	return d, d > 0 && d <= maxLength
}

// digits reports whether s is 1 to most ASCII digits.
func digits(s string, most int) bool {
	return s != "" && len(s) <= most && !strings.ContainsFunc(s, func(r rune) bool { return r < '0' || r > '9' })
}
