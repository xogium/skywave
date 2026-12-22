// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package mount

import (
	"bytes"
	"errors"
	"math/rand/v2"
	"sync"
	"sync/atomic"

	"github.com/xogium/skywave/internal/audiofile"
	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/mp3"
	"github.com/xogium/skywave/internal/codec/ogg"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/stream"
)

// Errors that PlayMidroll returns. Each is a sentence for whoever asked.
var (
	// ErrNoMidrolls means the mount has no midroll_files.
	ErrNoMidrolls = errors.New("the mount has no midroll_files")
	// ErrMidrollNoSource means no source's stream plays on the mount.
	ErrMidrollNoSource = errors.New("the mount has no source whose stream a mid-roll could take the place of")
	// ErrMidrollPlaying means one plays, or is about to.
	ErrMidrollPlaying = errors.New("a mid-roll is already playing on the mount")
	// ErrMidrollMismatch means no file can follow the source's stream.
	ErrMidrollMismatch = errors.New("none of the mount's midroll_files matches the stream its source plays")
)

// PlayMidroll puts the next of the mount's midroll_files that match the
// source's stream in the place of that stream, for as long as the file
// lasts, and returns it. It starts with the next audio the source sends.
func (m *Mount) PlayMidroll() (*Roll, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.settings.Load().midrolls) == 0 {
		return nil, ErrNoMidrolls
	}
	if m.source == nil || m.source.feed.Outcome() == stream.Unpublished {
		return nil, ErrMidrollNoSource
	}
	mid := &m.source.midroll
	// In this order: the source's goroutine sets busy first.
	if mid.asked.Load() != nil || mid.busy.Load() {
		return nil, ErrMidrollPlaying
	}
	roll := m.takeMidroll()
	if roll == nil {
		return nil, ErrMidrollMismatch
	}
	mid.asked.Store(roll)
	return roll, nil
}

// takeMidroll returns the next of the mount's mid-rolls that match the
// stream that plays, and moves on to the one after it, or returns nil when
// none does. m.mu is held.
func (m *Mount) takeMidroll() *Roll {
	rolls := m.settings.Load().midrolls
	key, ok := m.out.Key()
	if !ok {
		return nil
	}
	for i := range rolls {
		n := (m.nextMidroll + i) % len(rolls)
		if len(codec.Mismatches(key, rolls[n].File.Key)) == 0 {
			m.nextMidroll = n + 1
			return rolls[n]
		}
	}
	return nil
}

// midroll puts audio files in the place of a source's stream, between the
// source and the mount's Output, so that everything that reads the Output
// hears them as the mount's stream: listeners, HLS, and mounts that fall
// back to this one. The source's audio sets the pace, and what a file
// replaces is lost. Only asked, busy and the metadata are used by others
// than the source's goroutine.
type midroll struct {
	src *Source
	// format is the name of the source's format.
	format string
	// asked is the roll that takes the stream's place at the next chunk
	// a listener may start at, or nil. busy is set from then until the
	// stream goes on.
	asked atomic.Pointer[Roll]
	busy  atomic.Bool

	// file plays the roll; file.File is nil when none plays. over is set
	// once it has been played, until the stream goes on, at the next
	// chunk a listener may start at.
	// given is set once an Ogg roll's setup data was given to the Feed.
	file  audiofile.Playback
	over  bool
	given bool
	// since is how much of the source's audio was heard since it
	// connected or the last roll ended, for the midroll_interval.
	since stream.Timeline
	// setup is the setup data of the source's stream, as it gave it.
	setup *stream.Setup
	// replaced is set once the Output refuses the source's data because
	// another source took over. Nothing after that counts: last then is
	// the last data that listeners received.
	replaced bool
	// last is the data written last, and serial the serial number that
	// the pages of an Ogg stream are given from now on, when renamed is
	// set: the roll's link gets one of its own each time it plays, and so
	// does what is left of the source's link after a roll, since no two
	// links of a chain may have the same.
	last    []byte
	serial  uint32
	renamed bool
	// seam makes the first MP3 frames after a roll safe to play, or is
	// nil once they are.
	seam *mp3.Seam

	// mu guards the fields below. It is taken before the Output's lock.
	mu sync.Mutex
	// live is the metadata of the source's stream, which listeners
	// receive unless covered is set: a roll with a title plays.
	live    *meta.Block
	covered bool
}

// write publishes data, which the source sent, or what of a roll plays in
// its place.
func (r *midroll) write(data []byte, join bool, m stream.Media) {
	switch {
	case r.replaced:
		return
	case r.file.File != nil:
		r.replace(m)
		return
	case r.over && !join:
		return // Nothing can start with it, so it is lost too.
	case r.over:
		r.resume()
	case join:
		if roll := r.due(); roll != nil {
			r.begin(roll, data, m)
			return
		}
	}
	r.since.Add(m)
	switch {
	case r.renamed:
		if p, st := ogg.Parse(data); st == codec.Valid && p.BOS() {
			r.renamed = false // The source started a link of its own.
		}
	case r.seam != nil:
		data = r.seam.Apply(data)
		if r.seam.Done() {
			r.seam = nil
		}
	}
	r.publish(data, join, m)
}

// due returns the roll that is to take the stream's place now, or nil.
func (r *midroll) due() *Roll {
	if roll := r.asked.Load(); roll != nil {
		return r.take(roll)
	}
	every := r.src.mount.settings.Load().cfg.MidrollInterval.Std()
	if every == 0 || r.since.Duration() < every {
		return nil
	}
	// When no file matches, the next try is an interval away.
	r.since = stream.Timeline{}
	m := r.src.mount
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.source != r.src {
		return nil
	}
	roll := r.asked.Load() // Asked for since.
	if roll == nil {
		roll = m.takeMidroll()
	}
	return r.take(roll)
}

// take records that roll, unless it is nil, is about to play, and returns
// it.
func (r *midroll) take(roll *Roll) *Roll {
	if roll != nil {
		r.busy.Store(true)
		r.asked.Store(nil)
	}
	return roll
}

// begin starts roll in the place of data, a chunk that holds media, or,
// when only its last page can end an Ogg link well, after it.
func (r *midroll) begin(roll *Roll, data []byte, media stream.Media) {
	m := r.src.mount
	m.registry.log.Info("A mid-roll takes the place of the source's stream.", "mount", m.path, "midroll_file", roll.File.Name, "length", roll.File.Duration)
	r.file, r.given = audiofile.Playback{File: roll.File}, false
	if r.format == "ogg" {
		data = bytes.Clone(data)
		ogg.SetEOS(data)
		r.publish(data, true, media)
		r.renamed, r.serial = true, freshSerial()
	}
	r.src.feed.MarkBoundary()
	if roll.Metadata != nil {
		r.mu.Lock()
		r.covered = true
		r.src.feed.SetMetadata(roll.Metadata)
		r.mu.Unlock()
	}
	if r.format != "ogg" {
		r.replace(media)
	}
}

// replace plays the part of the roll that takes the place of a chunk that
// holds m.
func (r *midroll) replace(m stream.Media) {
	r.file.Pass(m)
	units, last := r.file.Due()
	for _, u := range units {
		if r.format == "ogg" && !r.given && u.Role != codec.Setup {
			// As from a source, the setup data goes with the audio after
			// it, once its own pages are written.
			r.given = true
			r.src.feed.SetSetup(r.renameSetup(stream.NewSetup(r.file.File.Setup...)))
		}
		r.publish(u.Data, u.Role == codec.Join, u.Media)
	}
	r.file.Take(len(units))
	if last {
		r.file, r.over = audiofile.Playback{}, true
	}
}

// resume goes on with the source's stream after a roll.
func (r *midroll) resume() {
	r.over, r.since = false, stream.Timeline{}
	feed := r.src.feed
	feed.MarkBoundary()
	r.mu.Lock()
	if r.covered {
		r.covered = false
		feed.SetMetadata(r.live)
	}
	r.mu.Unlock()
	setup := r.setup
	switch r.format {
	case "mpeg":
		r.seam = new(mp3.Seam)
	case "ogg":
		r.serial = freshSerial()
		setup = r.renameSetup(setup)
		if setup != nil {
			for _, page := range setup.Parts() {
				r.emit(page, false, stream.Media{})
			}
		}
	}
	feed.SetSetup(setup)
	r.busy.Store(false)
	m := r.src.mount
	m.registry.log.Info("The mid-roll has ended, so listeners receive the source's stream again.", "mount", m.path)
}

// startStream makes what the source writes from now on another stream,
// whose key is key, and returns the fields in which it differs from the
// one listeners received, which then ended. A roll goes on otherwise.
func (r *midroll) startStream(key string) []codec.Mismatch {
	m := r.src.mount
	// PlayMidroll chooses a roll for the running stream's key under it.
	m.mu.Lock()
	differ := r.src.feed.StartStream(key)
	if len(differ) > 0 {
		r.asked.Store(nil)
	}
	m.mu.Unlock()
	if len(differ) == 0 || r.file.File == nil && !r.over {
		return differ
	}
	if r.file.File != nil {
		m.registry.log.Info("The source began another stream that a mid-roll cannot be played in, so the mid-roll stopped.", "mount", m.path, "midroll_file", r.file.File.Name)
	}
	r.file, r.over, r.since = audiofile.Playback{}, false, stream.Timeline{}
	r.uncover()
	r.busy.Store(false)
	return differ
}

// setSetup sets the setup data of the source's stream.
func (r *midroll) setSetup(setup *stream.Setup) {
	r.setup = setup
	if r.file.File == nil && !r.over {
		r.src.feed.SetSetup(setup)
	}
}

// setMetadata sets the metadata of the source's stream.
func (r *midroll) setMetadata(b *meta.Block) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.live = b
	if !r.covered {
		r.src.feed.SetMetadata(b)
	}
}

// metadata returns the metadata of the source's stream.
func (r *midroll) metadata() *meta.Block {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.live
}

// uncover gives the source's Feed the source's own metadata again, when
// a roll with a title covers it, so that the mount does not show the
// roll's title while it waits for the source to come back. It runs as
// the source leaves, while its Feed is still the one shown.
func (r *midroll) uncover() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.covered {
		r.covered = false
		r.src.feed.SetMetadata(r.live)
	}
}

// end returns what ends the stream that listeners receive, when end is
// what ends the source's. The source has left, so a roll that plays stops
// where it is.
func (r *midroll) end(end []byte) []byte {
	switch {
	case r.file.File != nil || r.over:
		if m := r.src.mount; r.file.File != nil {
			m.registry.log.Info("The source left while a mid-roll took the place of its stream, so the mid-roll stopped.", "mount", m.path, "midroll_file", r.file.File.Name)
		}
		if r.format != "ogg" {
			return nil
		}
		return ogg.EndAfter(r.last, r.src.feed.Key())
	case r.renamed && r.replaced:
		// What ends the source's stream follows pages that were refused,
		// and so may the serial number.
		return ogg.EndAfter(r.last, r.src.feed.Key())
	case r.renamed && len(end) > 0:
		return r.rename(end)
	}
	return end
}

// publish writes data, a page of the roll's or the source's, to the
// source's Feed.
func (r *midroll) publish(data []byte, join bool, m stream.Media) {
	if r.renamed {
		data = r.rename(data)
	}
	r.emit(data, join, m)
}

// emit writes data to the source's Feed, and records whether it was kept.
func (r *midroll) emit(data []byte, join bool, m stream.Media) {
	switch {
	case !r.src.feed.WriteMedia(data, join, m):
		r.replaced = true
	case r.format == "ogg":
		r.last = data
	}
}

// rename returns a copy of page, a whole Ogg page, with the serial number
// serial.
func (r *midroll) rename(page []byte) []byte {
	page = bytes.Clone(page)
	ogg.SetSerial(page, r.serial)
	return page
}

// renameSetup returns a copy of setup, an Ogg link's header pages, with
// the serial number serial.
func (r *midroll) renameSetup(setup *stream.Setup) *stream.Setup {
	if setup == nil {
		return nil
	}
	var pages [][]byte
	for _, page := range setup.Parts() {
		pages = append(pages, r.rename(page))
	}
	return stream.NewSetup(pages...)
}

// freshSerial returns a serial number for a link of an Ogg chain. It is
// random, so that no link a player still knows has it.
func freshSerial() uint32 {
	return rand.Uint32() //nolint:gosec // A serial number needs no secure randomness.
}
