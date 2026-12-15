// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package hls

import (
	"io"
	"strconv"
	"sync"
)

// SharedPlaylist is an encoded media playlist that every request for it
// shares read-only, whatever suffix each adds to the URIs in it.
type SharedPlaylist struct {
	// body is the playlist with no suffix, and uris where in it each
	// URI ends.
	body []byte
	uris []int
}

// Size returns the length of the playlist with suffix after each URI.
func (p *SharedPlaylist) Size(suffix string) int {
	return len(p.body) + len(p.uris)*len(suffix)
}

// WriteWith writes the playlist to w with suffix after each URI.
func (p *SharedPlaylist) WriteWith(w io.Writer, suffix string) error {
	at := 0
	if suffix != "" {
		add := []byte(suffix)
		for _, end := range p.uris {
			if _, err := w.Write(p.body[at:end]); err != nil {
				return err
			}
			if _, err := w.Write(add); err != nil {
				return err
			}
			at = end
		}
	}
	_, err := w.Write(p.body[at:])
	return err
}

// sharedPlaylists are the media playlists of one snapshot, each encoded
// when the first request asks for it, and the songs it lists. They live
// as long as the snapshot is the newest or a response still uses them.
type sharedPlaylists struct {
	window, rewind, delta struct {
		once     sync.Once
		playlist *SharedPlaylist
	}
	// keptWindow and keptRewind hold what KeptSongs finds in the
	// snapshot and in its Rewind, which every request for the song log
	// would otherwise find again.
	keptWindow, keptRewind struct {
		once  sync.Once
		songs KeptSongs
	}
}

// Shared returns the media playlist that AppendLowLatency appends, whose
// URIs are prefix followed by the name of a segment, part or
// initialization segment. It encodes each playlist once, so prefix must
// be the same in every call for the snapshots of a Segmenter.
func (s *Snapshot) Shared(prefix string, delta bool) *SharedPlaylist {
	if s.shared == nil {
		return s.encode(prefix, delta)
	}
	p := &s.shared.window
	switch {
	case s.skip && delta:
		p = &s.shared.delta
	case s.skip:
		p = &s.shared.rewind
	}
	p.once.Do(func() { p.playlist = s.encode(prefix, delta) })
	return p.playlist
}

// encode returns the playlist that Shared does, encoded anew.
func (s *Snapshot) encode(prefix string, delta bool) *SharedPlaylist {
	p := new(SharedPlaylist)
	body := s.AppendLowLatency(nil, func(dst []byte, seq uint64, ext string) []byte {
		dst = append(dst, prefix...)
		dst = strconv.AppendUint(dst, seq, 10)
		dst = append(dst, '.')
		dst = append(dst, ext...)
		p.uris = append(p.uris, len(dst))
		return dst
	}, func(dst []byte, seq uint64, index int, ext string) []byte {
		dst = append(dst, prefix...)
		dst = strconv.AppendUint(dst, seq, 10)
		dst = append(dst, '.')
		dst = strconv.AppendInt(dst, int64(index), 10)
		dst = append(dst, '.')
		dst = append(dst, ext...)
		p.uris = append(p.uris, len(dst))
		return dst
	}, delta)
	// Without the room that appending left, since it may be kept long.
	p.body = append(make([]byte, 0, len(body)), body...)
	return p
}
