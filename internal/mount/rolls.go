// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package mount

import (
	"log/slog"

	"github.com/xogium/skywave/internal/audiofile"
	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/stream"
)

// Roll is an audio file that listeners of a mount hear in place of its
// stream for as long as it lasts.
type Roll struct {
	// File is the file, whose units every listener is sent as they are.
	File *audiofile.File
	// Metadata is what listeners are told while it plays, or nil when
	// nothing says what it is, so that the stream's own title stays.
	Metadata *meta.Block
}

// newRoll returns the Roll of f, whose configured title is title, or nil
// when f is nil.
func newRoll(f *audiofile.File, title string) *Roll {
	if f == nil {
		return nil
	}
	r := &Roll{File: f, Metadata: f.Metadata(title)}
	if r.Metadata != nil {
		r.Metadata.Unlist()
	}
	return r
}

// same reports whether r and o, either of which may be nil, play the same
// file.
func (r *Roll) same(o *Roll) bool {
	if r == nil || o == nil {
		return r == o
	}
	return r.File.Same(o.File)
}

// audioFiles returns the audio files s, which may be nil, holds, except
// those postrollFiles returns.
func (s *settings) audioFiles() []*audiofile.File {
	if s == nil {
		return nil
	}
	var out []*audiofile.File
	if s.file != nil {
		out = append(out, s.file)
	}
	if s.preroll != nil {
		out = append(out, s.preroll.File)
	}
	for _, r := range s.midrolls {
		out = append(out, r.File)
	}
	return out
}

// postrollFiles returns the post-roll s, which may be nil, holds, if any.
func (s *settings) postrollFiles() []*audiofile.File {
	if s == nil || s.postroll == nil {
		return nil
	}
	return []*audiofile.File{s.postroll.File}
}

// Preroll returns what a listener that reads the mount's stream with rd
// hears first, or nil when the mount has no preroll_file, or one that rd's
// stream cannot follow, or when nothing of that stream was published yet,
// so that nobody can tell.
func (m *Mount) Preroll(rd *stream.Reader) *Roll {
	return m.settings.Load().preroll.beside(rd)
}

// Postroll returns what a listener that read the mount's stream with rd
// hears last, or nil when the mount has no postroll_file, or one that
// cannot follow rd's stream.
func (m *Mount) Postroll(rd *stream.Reader) *Roll {
	return m.settings.Load().postroll.beside(rd)
}

// beside returns r, or nil when r is nil or its file does not match the
// stream that rd reads.
func (r *Roll) beside(rd *stream.Reader) *Roll {
	if r == nil {
		return nil
	}
	if key, ok := rd.Key(); !ok || len(codec.Mismatches(key, r.File.Key)) > 0 {
		return nil
	}
	return r
}

// checkRolls logs a warning for each of the mount's rolls that does not
// fit the stream with key that its source plays, and which listeners
// therefore do not hear.
func (m *Mount) checkRolls(key string, log *slog.Logger) {
	set := m.settings.Load()
	type named struct {
		name string
		roll *Roll
	}
	rolls := []named{{"preroll_file", set.preroll}, {"postroll_file", set.postroll}}
	for _, r := range set.midrolls {
		rolls = append(rolls, named{"midroll_file", r})
	}
	for _, r := range rolls {
		if r.roll == nil {
			continue
		}
		if d := codec.Mismatches(key, r.roll.File.Key); len(d) > 0 {
			log.Warn("The mount's "+r.name+" does not match the stream its source plays, so listeners receive the stream without it.",
				observe.ID("SW-ROLL-MISMATCH"), r.name, r.roll.File.Name, "differences", codec.Describe(d))
		}
	}
}
