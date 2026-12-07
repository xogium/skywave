// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package fallback

import (
	"context"
	"strings"

	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/formats"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/stream"
)

// player plays the fallback mount's stream on the mount: it reads the
// fallback's Output as a listener does and writes the same chunks,
// shared and not copied, into the mount's Output through a Feed of its
// own. The fallback's Output carries whatever that mount plays,
// including its own fallback, so chains of fallbacks need nothing more.
type player struct {
	opt     Options
	standby *Standby
	// feed is the player's Feed on the mount's Output, or nil; track
	// follows the stream written through it, for the data that ends it.
	feed  *stream.Feed
	track codec.Tracker
	// refused is the key of the fallback's stream last refused, so that
	// a refusal is logged once per stream.
	refused string
}

// run plays the fallback until ctx ends, following it as its stream
// starts, ends and changes.
func (p *player) run(ctx context.Context) {
	defer p.closeFeed()
	for {
		out, found := p.opt.Find(p.opt.Fallback)
		var changed <-chan struct{}
		key, ok := "", false
		if out != nil {
			changed = out.Changed()
			key, ok = out.Key()
		}
		switch {
		case !ok:
			if p.feed != nil {
				p.opt.Log.Info("The mount's fallback has no stream, so the mount's stream ended; it resumes when the fallback has one.",
					"fallback", p.opt.Fallback)
			}
			p.end()
		case p.refuse(out, key):
			p.end()
		default:
			p.refused = ""
			if !p.play(ctx, out, key) {
				return
			}
			continue // The fallback's stream ended or was lost: look again.
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-found:
		}
	}
}

// refuse reports whether the mount must not play the fallback's stream,
// whose key is key, and logs why once per refused stream.
func (p *player) refuse(out *stream.Output, key string) bool {
	reason := unsupported(key)
	var differences []codec.Mismatch
	if reason == "" {
		differences = p.opt.Accept(key)
		if differences == nil {
			return false
		}
	}
	if key == p.refused {
		return true
	}
	p.refused = key
	contentType, _ := out.ContentType()
	if reason != "" {
		p.opt.Log.Warn("The mount's fallback plays a stream that a mount cannot switch to between frames, so the mount does not play it and has no stream until one that can is available.",
			observe.ID("SW-FALLBACK-REFUSED"), "fallback", p.opt.Fallback, "fallback_content_type", contentType, "reason", reason)
		return true
	}
	p.opt.Log.Warn("The mount's fallback plays a stream that cannot continue the stream the mount's source played last, so the mount does not play it and has no stream until one that can is available.",
		observe.ID("SW-FALLBACK-REFUSED"), "fallback", p.opt.Fallback, "fallback_content_type", contentType, "differences", codec.Describe(differences))
	return true
}

// unsupported returns why a mount cannot switch to a fallback stream
// whose key is key, or "" when it can. Ogg streams qualify only with a
// single logical stream of Opus or FLAC: Skywave writes no Skeleton or
// multiplexed link of its own, and does not switch to Vorbis or Speex,
// whose decoders keep state from the previous link. Formats with no
// codec field are compared by content type alone.
func unsupported(key string) string {
	if strings.HasPrefix(key, "s1.") {
		return "the fallback's Ogg stream carries more than one logical stream"
	}
	for f := range strings.FieldsSeq(key) {
		name, ok := strings.CutPrefix(f, "codec=")
		if !ok {
			continue
		}
		switch name {
		case "mpeg", "aac", "opus", "flac":
			return ""
		}
		return "the fallback's stream is " + name + ", which a mount does not switch to"
	}
	return ""
}

// play forwards the fallback's running stream, whose key is key, until it
// ends or the player falls behind it, then returns true; it returns false
// once ctx ends or a source's Feed has replaced the player's.
func (p *player) play(ctx context.Context, out *stream.Output, key string) bool {
	rd, contentType, ok := out.Join(0)
	if !ok {
		return true
	}
	feed := p.opt.StartFeed(p.standby, contentType)
	if feed == nil {
		return p.replaced(ctx) // Stopped: a source has the mount.
	}
	feed.SetKey(key)
	p.closeFeed()
	p.feed, p.track = feed, nil
	if format, ok := formats.ByContentType(contentType); ok && format.New != nil {
		_, p.track = format.New()
	}
	if !p.standby.playing.Swap(true) {
		p.opt.Log.Info("The mount has no source, so its listeners now receive its fallback's stream.", "fallback", p.opt.Fallback)
	}

	started := false
	var setup *stream.Setup
	var shown *meta.Block
	for {
		wait := rd.Wait()
		for {
			c, ok, err := rd.Next()
			if err != nil {
				return true // Ended, or fell behind: join again.
			}
			if !ok {
				break
			}
			if b := out.Metadata(); b != shown {
				shown = b
				feed.SetMetadata(b)
			}
			if !started {
				// A listener of the mount that stays connected needs
				// what the format carries again in a stream, such as the
				// header pages of a new Ogg link; one that joins gets
				// the setup data.
				started = true
				if c.Setup != nil {
					// These come before the Feed's first chunk a
					// listener may start at, so if one is refused the
					// Feed never published and its Close writes
					// nothing that the tracker would have counted.
					for _, part := range c.Setup.Parts() {
						if p.role(part) == codec.Setup && !feed.Forward(part, false) {
							return p.replaced(ctx)
						}
					}
				}
			}
			if c.Setup != setup {
				setup = c.Setup
				feed.SetSetup(setup)
			}
			// The tracker follows only what reached the mount, so the
			// pages that end the stream continue its numbering.
			if !feed.Forward(c.Data, c.Join) {
				return p.replaced(ctx)
			}
			p.role(c.Data)
		}
		select {
		case <-ctx.Done():
			return false
		case <-wait:
		}
	}
}

// role returns the role of a unit forwarded to the mount, following it
// with the player's tracker, or codec.Join when there is no tracker. A
// tracker that cannot follow the stream is dropped: it is only used for
// the data that ends the stream, which the fallback's own source checked.
func (p *player) role(unit []byte) codec.Role {
	if p.track == nil {
		return codec.Join
	}
	// A Tracker may change the unit; the forwarded one is shared.
	role, err := p.track.Next(append([]byte(nil), unit...))
	if err != nil {
		p.track = nil
		return codec.Join
	}
	return role
}

// replaced waits for ctx, which ends once the source whose Feed replaced
// the player's has stopped the Standby, and returns false.
func (p *player) replaced(ctx context.Context) bool {
	<-ctx.Done()
	return false
}

// closeFeed closes the player's Feed, if any, with what its stream needs
// to end cleanly.
func (p *player) closeFeed() {
	if p.feed == nil {
		return
	}
	var end []byte
	if ender, ok := p.track.(codec.Ender); ok {
		end = ender.End()
	}
	p.feed.Close(end)
	p.feed, p.track = nil, nil
}

// end ends the mount's stream, if the player's Feed holds it.
func (p *player) end() {
	p.closeFeed()
	p.standby.playing.Store(false)
}
