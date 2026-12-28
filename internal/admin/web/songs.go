// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package web

import (
	"math"
	"strconv"
	"time"

	"github.com/xogium/skywave/internal/admin/api"
	"github.com/xogium/skywave/internal/hls"
	"github.com/xogium/skywave/internal/meta"
)

// shownSongs is how many songs a page lists unless it is asked for all
// of them.
const shownSongs = 10

// songsQuery is the query parameter that, set to "all", makes a page
// list every song of the song log.
const songsQuery = "songs"

// playedSong is a song of a song log as the pages list it.
type playedSong struct {
	// Key tells the song from the log's others, so that the page's
	// script recognizes it when it updates the list.
	Key string
	// Name is the song's title and Artist its artist when its metadata
	// has a title field; otherwise Name is its display string.
	Name, Artist, Album string
	Started             time.Time
	// Playing is set for the song that has not ended.
	Playing bool
	// Repeated is set when the log has another song with the same Label.
	Repeated bool
	// Seconds is how long the song lasted, or the length its source
	// declared while it plays, or 0 when not known.
	Seconds int64
	// Song is the song's display string, by which the page's script
	// finds it in the mount's HLS rewind. Rewind says how much of it the
	// rewind holds, or is empty when nothing can be replayed from it.
	Song   string
	Rewind hls.Kept
}

// Whole, Partial and Gone report whether the rewind holds the song from
// its start on, only its end, or none of it.
func (s playedSong) Whole() bool   { return s.Rewind == hls.KeptFull }
func (s playedSong) Partial() bool { return s.Rewind == hls.KeptPartial }
func (s playedSong) Gone() bool    { return s.Rewind == hls.KeptNone }

// Label names the song in the names of its buttons, which screen readers
// can list without the text around them.
func (s playedSong) Label() string {
	if s.Artist == "" {
		return s.Name
	}
	return s.Name + ", " + s.Artist
}

// songList is a page's list of the songs a mount played.
type songList struct {
	// Songs holds the songs to list, newest first, and Total is how many
	// the log has.
	Songs []playedSong
	Total int
	// RewindType is the media type of the segments of the mount's HLS
	// rewind, or empty when no song can be replayed from it.
	RewindType string
}

// More reports whether the log has songs that the list leaves out.
func (l songList) More() bool { return l.Total > len(l.Songs) }

// listSongs returns the list of log's songs, all of them or the newest
// shownSongs. rewindType is the media type of the segments of the
// mount's HLS rewind, or empty when no song can be replayed from it.
func listSongs(log []api.LoggedSong, all bool, rewindType string) songList {
	out := songList{Total: len(log), RewindType: rewindType}
	plays := make(map[string]int)
	for i, s := range log {
		p := playedSong{
			Key: strconv.FormatInt(s.Timestamp, 10), Song: s.Song, Name: s.Song, Album: s.MetadataExt["album"],
			Started: time.UnixMilli(s.Timestamp), Playing: i == 0 && !s.Ended,
		}
		if title := s.MetadataExt[meta.FieldTitle]; title != "" {
			p.Name, p.Artist = title, s.MetadataExt[meta.FieldArtist]
		}
		if rewindType != "" && s.Rewind != nil {
			p.Rewind = *s.Rewind
		}
		length := s.DurationSeconds
		if p.Playing {
			length = s.DeclaredDurationSeconds
		}
		if length != nil {
			p.Seconds = int64(math.Round(*length))
		}
		plays[p.Label()]++
		out.Songs = append(out.Songs, p)
	}
	if !all && len(out.Songs) > shownSongs {
		out.Songs = out.Songs[:shownSongs]
	}
	for i := range out.Songs {
		out.Songs[i].Repeated = plays[out.Songs[i].Label()] > 1
	}
	return out
}

// clockTime writes t as a time of day in UTC. A song log reaches back a
// day at most, so the date is left out.
func clockTime(t time.Time) string { return t.UTC().Format("15:04 UTC") }
