// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package api

import (
	"net/http"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/hls"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/mount"
)

// Station is what the public pages show of a mount: only what its
// listeners receive anyway, never its source or listeners' addresses.
type Station struct {
	// Path is the mount's path, which is also its stream's address.
	Path string
	// Name, Description, Genre and URL are the station's, as listeners
	// receive them: the mount's stream_* keys, or what its source
	// declares. While the mount plays its fallback, they are those keys
	// alone, never what the fallback's source declares.
	Name, Description, Genre, URL string
	// ContentType is the type of the stream, or empty while off air.
	ContentType string
	// Bitrate is in kbit/s, or 0 when not known.
	Bitrate int
	// SampleRate is in Hz, or 0 when not known.
	SampleRate int
	// OnAir is set while a source or the fallback plays.
	OnAir bool
	// Song is the metadata's display string; Title, Artist and Album
	// are its fields of those names, when it has them.
	Song, Title, Artist, Album string
	// ArtworkURL is the address of the cover art, or empty.
	ArtworkURL string
	// Listeners is how many listeners are connected.
	Listeners int64
	// ListsSongs is set when the mount's page lists the songs of its
	// song log, and Songs then holds them, newest first. Only Station
	// sets them.
	ListsSongs bool
	Songs      []LoggedSong
	// HLSType is the media type of the mount's HLS segments, with their
	// codecs when the type alone does not say, for the player of the
	// mount's page to play them. It is empty while there are none, and on
	// a mount with a pre-roll or a post-roll, which HLS listeners do not
	// hear. Only Station sets it.
	HLSType string
	// Rewinds is set when the mount is set to keep an HLS rewind.
	// RewindType is the media type of its segments, with their codecs
	// when the type alone does not say, or empty while it holds nothing
	// or the mount is off air or plays a format without HLS. Only
	// Station sets them.
	Rewinds    bool
	RewindType string
	// Replays is set when the mount's page offers to play earlier songs
	// again: the mount keeps an HLS rewind of its stream, and its page
	// lists its songs.
	Replays bool
}

// Public reports whether m may have a public page: its public_page key
// is set, and its listeners need no login, signed link or webhook,
// which a web page's audio player cannot give.
func Public(m *mount.Mount) bool {
	cfg := m.Config()
	return cfg.PublicPage && !cfg.NeedsListenerAuth()
}

// rewinds reports whether m is set to keep an HLS rewind and, while a
// stream runs, can package it. Unlike the segments kept, that does not
// change while a stream starts.
func rewinds(m *mount.Mount) bool {
	cfg, snap := m.Config(), m.HLS()
	return cfg.HLS && cfg.HLSRewind > 0 && (snap.Packaged || !snap.Running)
}

// station describes m for the public pages.
func station(m *mount.Mount) Station {
	st := m.Status()
	info, cfg := m.StreamInfo(), m.Config()
	out := Station{
		Path: st.Path, Name: info.Name, Description: info.Description, Genre: info.Genre, URL: info.URL,
		ContentType: st.ContentType, Bitrate: info.Bitrate, SampleRate: info.SampleRate, Listeners: st.Listeners,
		OnAir:   st.Source != nil || st.PlayingFallback,
		Replays: rewinds(m) && cfg.PublicSongs && cfg.SongLog > 0,
	}
	if st.PlayingFallback {
		// What the fallback's source declares describes the fallback,
		// which may have no public page, rather than this mount.
		out.Name, out.Description, out.Genre, out.URL = cfg.StreamName, cfg.StreamDescription, cfg.StreamGenre, cfg.StreamURL
	}
	if b := st.Metadata; b != nil {
		out.Song = b.Title()
		for _, f := range b.Fields() {
			switch f.Name {
			case meta.FieldTitle:
				out.Title = f.Value
			case meta.FieldArtist:
				out.Artist = f.Value
			case "album":
				out.Album = f.Value
			case meta.FieldArtworkURL:
				out.ArtworkURL = f.Value
			}
		}
	}
	return out
}

// Stations describes the mounts that r's client may see on the public
// station index, in order of path: those on air, public, and whose
// address lists admit the client.
func (s *Service) Stations(r *http.Request) []Station {
	addr := auth.ClientAddr(r)
	var list []Station
	for _, m := range s.opt.Mounts.Mounts() {
		if !Public(m) || !m.Access().AllowsAddr(addr) {
			continue
		}
		if st := station(m); st.OnAir {
			list = append(list, st)
		}
	}
	return list
}

// segmentType returns the media type of the segments that a playlist of
// s lists, with their codecs when the type alone does not say, or "" when
// it lists none of the stream that s is of.
func segmentType(s *hls.Snapshot) string {
	listed := s.Listed()
	if len(listed) == 0 || !s.Packaged {
		return ""
	}
	if listed[0].Init != nil {
		return s.ContentType + `; codecs="` + s.Codecs + `"`
	}
	return s.ContentType
}

// Station describes the mount at path for r's client, on air or not,
// or reports false when there is no such mount, it is not public, or
// its address lists refuse the client.
func (s *Service) Station(r *http.Request, path string) (Station, bool) {
	m := s.opt.Mounts.Lookup(path)
	if m == nil || !Public(m) || !m.Access().AllowsAddr(auth.ClientAddr(r)) {
		return Station{}, false
	}
	st := station(m)
	if cfg, live := m.Config(), m.HLS(); live.Enabled && live.Running && st.OnAir && cfg.PrerollFile == "" && cfg.PostrollFile == "" {
		st.HLSType = segmentType(live)
	}
	if rw := m.HLS().Rewind(); rw != nil && rw.Enabled {
		st.Rewinds = true
		if st.OnAir {
			st.RewindType = segmentType(rw)
		}
	}
	if m.Config().PublicSongs {
		if log, on := songLog(m); on {
			st.ListsSongs, st.Songs = true, log.Songs
		}
	}
	return st, true
}
