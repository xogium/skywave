// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package fallback

import (
	"bytes"
	"context"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/xogium/skywave/internal/audiofile"
	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/formats"
	"github.com/xogium/skywave/internal/codec/ogg"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/stream"
)

// maxLate is how far behind real time the player of a file may fall, as
// when the machine was suspended, before it goes on from now instead of
// sending what it missed at once.
const maxLate = time.Second

// playFile plays the mount's fallback file from its start, again and
// again, until the fallback mount, as s saw it, has a stream the mount
// can play, then returns true; it returns false once ctx ends or a
// source's Feed has replaced the player's.
func (p *player) playFile(ctx context.Context, s sight) bool {
	f := p.opt.File
	feed := p.opt.StartFeed(p.standby, f.ContentType)
	if feed == nil {
		return p.replaced(ctx) // Stopped: a source has the mount.
	}
	feed.SetKey(f.Key)
	feed.SetMetadata(fileTitle(f, p.opt.Title))
	p.closeFeed()
	p.feed, p.track = feed, nil
	format, _ := formats.ByContentType(f.ContentType)
	if format.New != nil {
		// It follows what is written, for the data that ends it.
		_, p.track = format.New()
	}
	reason, msg := "no_stream", "The mount's fallback has no stream, so the mount's listeners receive its fallback_file instead."
	if s.refused {
		reason, msg = "refused", "The mount's fallback plays a stream the mount cannot switch to, so the mount's listeners receive its fallback_file instead."
	}
	p.playing(Played{File: f.Name}, reason, msg)

	timer := time.NewTimer(0)
	defer timer.Stop()
	// start is when the current pass started, on the monotonic clock.
	for start := time.Now(); ; start = start.Add(f.Duration) {
		setup, own := f.Setup, func(page []byte) []byte { return page }
		if format.Name == "ogg" {
			// Each pass is a new link of the chain, whose serial number
			// must not be that of the link before it.
			serial := p.freshSerial()
			own = func(page []byte) []byte {
				page = bytes.Clone(page)
				ogg.SetSerial(page, serial)
				return page
			}
			setup = make([][]byte, len(f.Setup))
			for i, page := range f.Setup {
				setup[i] = own(page)
			}
		}
		given := len(setup) == 0
		for _, u := range f.Units {
			for {
				wait := time.Until(start.Add(u.Start))
				if wait <= 0 {
					if -wait > maxLate {
						start = start.Add(-wait)
					}
					break
				}
				timer.Reset(wait)
				select {
				case <-timer.C:
				case <-ctx.Done():
					return false
				case <-s.changed:
					if s = p.look(); s.playable {
						return true
					}
				case <-s.found:
					if s = p.look(); s.playable {
						return true
					}
				case <-p.grace:
					p.graceOver()
				}
			}
			if !given && u.Role != codec.Setup {
				// As from a source, the setup data goes with the audio
				// after it, once its own pages are written.
				given = true
				feed.SetSetup(stream.NewSetup(setup...))
			}
			data := own(u.Data)
			if !feed.WriteMedia(data, u.Role == codec.Join, u.Media) {
				return p.replaced(ctx)
			}
			p.role(data)
		}
	}
}

// freshSerial returns a random serial number that no page of the mount's
// newest chunks has. It is random rather than the next number because a
// mount that falls back to this one may have given its own copy of a
// link another number, the next one up, and goes on doing so.
func (p *player) freshSerial() uint32 {
	var taken []uint32
	for _, d := range p.opt.Output.Last(recentChunks) {
		taken = append(taken, ogg.Serials(d)...)
	}
	for {
		n := rand.Uint32() //nolint:gosec // A serial number needs no secure randomness.
		if !slices.Contains(taken, n) {
			return n
		}
	}
}

// fileTitle returns the metadata listeners receive while f plays: title,
// or what the file's own comment header says, or nil for neither.
func fileTitle(f *audiofile.File, title string) *meta.Block {
	if title != "" {
		return meta.NewEntry(title, &meta.Fields{})
	}
	if !f.Tagged {
		return nil
	}
	b, err := meta.FromTags(f.Tags)
	if err != nil {
		return nil // Only if the limits on fields became too low for tags.
	}
	return b
}
