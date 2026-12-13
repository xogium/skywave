// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package api

import (
	"fmt"
	"net/http"
	"time"

	"github.com/xogium/skywave/internal/hls"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/mount"
)

// SongLog is the body of GET /{mount}/song-log. Positions are in seconds
// of audio on the mount's timeline, which Timeline names; a listener's
// response head gives the same name and the position of the first audio
// it receives.
type SongLog struct {
	Timeline string `json:"timeline"`
	// PositionSeconds is the end of the newest audio.
	PositionSeconds float64 `json:"position_seconds"`
	// Songs holds the songs, newest first.
	Songs []LoggedSong `json:"songs"`
}

// LoggedSong is one song of a SongLog.
type LoggedSong struct {
	Song        string            `json:"song"`
	MetadataExt map[string]string `json:"metadata_ext"`
	// Timestamp is when the song's first audio was sent, in milliseconds
	// since the Unix epoch.
	Timestamp int64 `json:"timestamp"`
	// PositionSeconds is where the song starts. It is null, as is
	// DurationSeconds, for a format whose audio Skywave does not count.
	PositionSeconds *float64 `json:"position_seconds"`
	// DurationSeconds is how much audio the song had, or null until it
	// has ended, and DeclaredDurationSeconds what the source's duration
	// field says, or null.
	DurationSeconds         *float64 `json:"duration_seconds"`
	DeclaredDurationSeconds *float64 `json:"declared_duration_seconds"`
	// Rewind says how much of the song's audio the mount's HLS rewind
	// lists, or is null when the mount keeps no rewind.
	Rewind *hls.Kept `json:"rewind"`
	// Ended reports whether the song has ended, for the web pages; the
	// JSON says so with DurationSeconds.
	Ended bool `json:"-"`
}

// ServeSongLog answers GET /{mount}/song-log, which needs no
// credentials, with the songs the mount played, as far back as its
// song_log says.
func (s *Service) ServeSongLog(w http.ResponseWriter, r *http.Request, mountPath, _ string) {
	m := s.publicMount(w, r, mountPath)
	if m == nil {
		return
	}
	out, on := songLog(m)
	if !on {
		Error(w, http.StatusNotFound, fmt.Sprintf("The mount %s keeps no song log.", mountPath))
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// songLog describes the songs m played, or reports false when it keeps
// no song log.
func songLog(m *mount.Mount) (SongLog, bool) {
	log, on := m.Output().Songs()
	if !on {
		return SongLog{}, false
	}
	out := SongLog{Timeline: log.TimelineID, PositionSeconds: round(log.Position.Seconds(), 3), Songs: make([]LoggedSong, 0, len(log.Songs))}
	// The rewind is read after the log, so that it has the last segment
	// of every song that the log says has ended.
	rewind := m.HLS().Rewind()
	var kept hls.KeptSongs
	if rewind != nil {
		kept = rewind.KeptSongs()
	}
	for _, e := range log.Songs {
		ext := extended(e.Block)
		song := LoggedSong{Song: e.Block.Title(), MetadataExt: ext, Timestamp: e.At.UnixMilli(), Ended: e.Ended}
		if rewind != nil {
			k := kept.Kept(song.Song, e.At, e.EndedAt)
			song.Rewind = &k
		}
		end := log.Position
		if e.Ended {
			end = e.End
		}
		if end > e.Start {
			song.PositionSeconds = secondsOf(e.Start)
			if e.Ended {
				song.DurationSeconds = secondsOf(end - e.Start)
			}
		}
		if d, ok := meta.ParseLength(ext[meta.FieldDuration]); ok {
			song.DeclaredDurationSeconds = secondsOf(d)
		}
		out.Songs = append(out.Songs, song)
	}
	return out, true
}

// Songs describes the songs m played, newest first, or reports false
// when it keeps no song log.
func (s *Service) Songs(m *mount.Mount) ([]LoggedSong, bool) {
	log, on := songLog(m)
	return log.Songs, on
}

// secondsOf returns d in seconds, to the millisecond.
func secondsOf(d time.Duration) *float64 {
	v := round(d.Seconds(), 3)
	return &v
}
