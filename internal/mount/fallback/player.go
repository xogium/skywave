// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package fallback

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/formats"
	"github.com/xogium/skywave/internal/codec/mp3"
	"github.com/xogium/skywave/internal/codec/ogg"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/stream"
)

// player plays the fallback mount's stream on the mount: it reads the
// fallback's Output as a listener does and writes the same chunks,
// shared and not copied, into the mount's Output through a Feed of its
// own. The fallback's Output carries whatever that mount plays,
// including its own fallback, so chains of fallbacks need nothing more.
// While the fallback mount has nothing the mount can play, the player
// plays the mount's fallback file, if it has one.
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
	// grace fires once the mount's reconnect_grace has passed since its
	// source left, and is nil when it has passed or there was no source
	// to wait for. Until then the player keeps the listeners connected
	// when it has nothing they can play, and does not announce the
	// fallback.
	grace <-chan time.Time
}

// holding reports whether the player keeps the mount's listeners
// connected, waiting for a source to come back, rather than ending
// their stream when the fallback has nothing they can play.
func (p *player) holding() bool { return p.grace != nil && p.feed != nil }

// graceOver records that the mount's reconnect_grace has passed and
// announces the fallback if its listeners receive it.
func (p *player) graceOver() {
	p.grace = nil
	var msg string
	var field observe.Field
	announced := p.standby.announce(func(w Played) {
		msg, field = "The mount has no source, so its listeners now receive its fallback's stream.", w.Field()
		if w.File != "" {
			msg = "The mount has no source, so its listeners now receive its fallback_file, played in a loop."
		}
		p.opt.Events.Emit(observe.Event{
			Name: observe.EventFallbackStarted, Mount: p.opt.Mount, Message: msg,
			Fields: []observe.Field{field},
		})
	})
	if announced {
		// Logged without the Standby's lock, which a source that attaches
		// takes: the log may not be writable.
		p.opt.Log.Info(msg, field.Name, field.Value)
	}
}

// playing marks the mount's listeners as receiving w. If that replaces
// something announced, Events is told why: reason, and the sentence msg.
// Once the mount's reconnect_grace has passed, w is announced at once.
func (p *player) playing(w Played, reason, msg string) {
	p.standby.setPlaying(w, func(old Played) { p.emitEnded(old, reason, msg) })
	if p.grace == nil {
		p.graceOver()
	}
}

// emitEnded tells Events that the mount's listeners no longer receive w.
func (p *player) emitEnded(w Played, reason, msg string) {
	p.opt.Events.Emit(observe.Event{
		Name: observe.EventFallbackEnded, Mount: p.opt.Mount, Message: msg,
		Fields: []observe.Field{w.Field(), {Name: "reason", Value: reason}},
	})
}

// sight is what the player finds when it looks at the fallback mount.
type sight struct {
	// out is its Output and key its stream's key, when playable is set:
	// it has a stream and the mount can switch to it. refused is set
	// when it has one the mount cannot switch to, and held when its
	// stream is only kept open for a source while the mount has a file
	// to play.
	out                     *stream.Output
	key                     string
	playable, refused, held bool
	// changed and found are closed when looking again may find
	// something else. They are nil without a fallback mount.
	changed, found <-chan struct{}
}

// look looks at the fallback mount.
func (p *player) look() sight {
	var s sight
	if p.opt.Fallback == "" {
		return s
	}
	s.out, s.found = p.opt.Find(p.opt.Fallback)
	if s.out == nil {
		return s
	}
	s.changed = s.out.Changed()
	var ok bool
	if s.key, ok = s.out.Key(); !ok {
		return s
	}
	s.refused = p.refuse(s.out, s.key)
	s.held = !s.refused && p.opt.File != nil && s.out.Held()
	s.playable = !s.refused && !s.held
	return s
}

// run plays the fallback until ctx ends, following it as its stream
// starts, ends and changes.
func (p *player) run(ctx context.Context) {
	defer p.closeFeed()
	for {
		s := p.look()
		switch {
		case s.playable:
			p.refused = ""
			if !p.play(ctx, s.out, s.key) {
				return
			}
			continue // The fallback's stream ended or was lost: look again.
		case p.opt.File != nil:
			if !p.playFile(ctx, s) {
				return
			}
			continue // The fallback has a stream now: look again.
		case p.holding():
			// Wait for the fallback or the source, as without one.
			p.feed.Hold()
		case s.refused:
			p.end("refused", "The mount's fallback plays a stream the mount cannot switch to, so the mount does not play it and has no stream until one that can is available.")
		default:
			if p.feed != nil {
				p.opt.Log.Info(fallbackGone, "fallback", p.opt.Fallback)
			}
			p.end("no_stream", fallbackGone)
		}
		select {
		case <-ctx.Done():
			return
		case <-s.changed:
		case <-s.found:
		case <-p.grace:
			p.graceOver()
		}
	}
}

// refuse reports whether the mount must not play the fallback's stream,
// whose key is key, and logs why once per refused stream.
func (p *player) refuse(out *stream.Output, key string) bool {
	reason := Unsupported(key)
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
	instead := "has no stream until one that can is available."
	if p.opt.File != nil {
		instead = "plays its fallback_file until one that can is available."
	}
	if reason != "" {
		p.opt.Log.Warn("The mount's fallback plays a stream that a mount cannot switch to between frames, so the mount does not play it and "+instead,
			observe.ID("SW-FALLBACK-REFUSED"), "fallback", p.opt.Fallback, "fallback_content_type", contentType, "reason", reason)
		return true
	}
	p.opt.Log.Warn("The mount's fallback plays a stream that cannot continue the stream the mount's source played last, so the mount does not play it and "+instead,
		observe.ID("SW-FALLBACK-REFUSED"), "fallback", p.opt.Fallback, "fallback_content_type", contentType, "differences", codec.Describe(differences))
	return true
}

// Unsupported returns why a mount cannot switch its listeners to a
// stream whose key is key, such as its fallback's, or "" when it can.
// Ogg streams qualify only with a single logical stream of Opus or FLAC: Skywave writes no Skeleton or
// multiplexed link of its own, and does not switch to Vorbis or Speex,
// whose decoders keep state from the previous link. Formats with no
// codec field are compared by content type alone.
func Unsupported(key string) string {
	if strings.HasPrefix(key, "s1.") {
		return "the Ogg stream carries more than one logical stream"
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
		return "the stream is " + name + ", which a mount does not switch listeners to"
	}
	return ""
}

// play forwards the fallback's running stream, whose key is key, until it
// ends, the player falls behind it, or it is only held while the mount has
// a file to play, then returns true; it returns false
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
	// Listeners connecting meanwhile are told about the stream they
	// receive, the fallback's.
	feed.SetInfo(out.StreamInfo())
	p.closeFeed()
	p.feed, p.track = feed, nil
	format, _ := formats.ByContentType(contentType)
	if format.New != nil {
		_, p.track = format.New()
	}
	var rename renames
	// The fallback's stream is joined partway, after whatever the mount's
	// listeners received before.
	var seam *mp3.Seam
	if format.Name == "mpeg" {
		seam = new(mp3.Seam)
	}
	p.playing(Played{Mount: p.opt.Fallback}, "fallback_available", "The mount's fallback has a stream, so the mount's listeners receive it instead of the mount's fallback_file.")

	started := false
	var setup *stream.Setup
	var shown *meta.Block
	for {
		// Looked at before the chunks are read, so that all of a stream
		// that is then held is forwarded first.
		changed, held := out.Changed(), out.Held()
		wait := rd.WaitForward()
		for {
			c, ok, err := rd.Next()
			if err != nil {
				return true // Ended, or fell behind: join again.
			}
			if !ok {
				break
			}
			// The fallback's source may go on with other parameters,
			// which the mount's listeners must be able to follow too.
			if now, _ := rd.Key(); now != key {
				if p.refuse(out, now) {
					return true
				}
				key = now
				feed.SetKey(key)
			}
			if c.Boundary {
				// Another source of the fallback goes on, with a name
				// and genre of its own.
				feed.SetInfo(out.StreamInfo())
			}
			// The chunk's own title, not the fallback's newest one, so
			// that the mount's listeners receive each title with the
			// audio it belongs to.
			if c.Metadata != shown {
				shown = c.Metadata
				feed.SetMetadata(c.Metadata)
			}
			if !started {
				// A listener of the mount that stays connected needs
				// what the format carries again in a stream, such as the
				// header pages of a new Ogg link; one that joins gets
				// the setup data.
				started = true
				if format.Name == "ogg" {
					rename = oggClashes(p.opt.Output.Last(recentChunks), c)
					if len(rename) > 0 {
						p.opt.Log.Info("The fallback's Ogg stream uses a serial number of the stream the mount's listeners just received, so the mount gives it a new one.",
							"fallback", p.opt.Fallback)
					}
				}
				if c.Setup != nil {
					// These come before the Feed's first chunk a
					// listener may start at, so if one is refused the
					// Feed never published and its Close writes
					// nothing that the tracker would have counted.
					for _, part := range c.Setup.Parts() {
						part = rename.apply(part)
						if p.role(part) == codec.Setup && !feed.WriteMedia(part, false, stream.Media{}) {
							return p.replaced(ctx)
						}
					}
				}
			}
			if c.Setup != setup {
				setup = c.Setup
				feed.SetSetup(rename.setup(setup))
			}
			// The fallback's own source changed: the mount's listeners
			// and HLS segments are told of the change as for one of
			// the mount's own sources.
			if c.Boundary {
				feed.MarkBoundary()
			}
			// The tracker follows only what reached the mount, so the
			// pages that end the stream continue its numbering.
			data := rename.apply(c.Data)
			if seam != nil {
				data = seam.Apply(data)
				if seam.Done() {
					seam = nil
				}
			}
			if !feed.WriteMedia(data, c.Join, c.Media) {
				return p.replaced(ctx)
			}
			p.role(data)
		}
		if held {
			if p.opt.File != nil {
				return true // Look again: the file plays meanwhile.
			}
			feed.Hold()
		}
		select {
		case <-ctx.Done():
			return false
		case <-wait:
		case <-changed:
		case <-p.grace:
			p.graceOver()
		}
	}
}

// recentChunks is how many of the mount's newest chunks are searched for
// the serial numbers of the Ogg link its listeners received last: the
// end pages of each of its logical streams, or its latest pages.
const recentChunks = 32

// renames maps serial numbers of the fallback's Ogg link that clash with
// the link the mount's listeners received last to new ones.
type renames map[uint32]uint32

// oggClashes returns the new serial numbers for the logical streams of
// the fallback's Ogg link, starting at first, whose serial numbers
// appear in recent, the mount's newest chunks, or nil when none do, so
// that a player never sees a new link start with a serial number of the
// link that just ended.
func oggClashes(recent [][]byte, first stream.Chunk) renames {
	taken := make(map[uint32]bool)
	for _, d := range recent {
		for _, s := range ogg.Serials(d) {
			taken[s] = true
		}
	}
	var link []uint32
	if first.Setup != nil {
		for _, part := range first.Setup.Parts() {
			link = append(link, ogg.Serials(part)...)
		}
	}
	link = append(link, ogg.Serials(first.Data)...)
	var clash []uint32
	recentOnly := maps.Clone(taken)
	for _, s := range link {
		if recentOnly[s] && !slices.Contains(clash, s) {
			clash = append(clash, s)
		}
		taken[s] = true
	}
	var r renames
	for _, s := range clash {
		if _, done := r[s]; done {
			continue
		}
		n := s + 1
		for taken[n] {
			n++
		}
		taken[n] = true
		if r == nil {
			r = make(renames)
		}
		r[s] = n
	}
	return r
}

// apply returns data, whole Ogg pages, with the serial numbers r maps
// changed, in a copy when any is; data itself is shared and unchanged.
func (r renames) apply(data []byte) []byte {
	if len(r) == 0 {
		return data
	}
	var out []byte
	for off := 0; off < len(data); {
		p, st := ogg.Parse(data[off:])
		if st != codec.Valid {
			break
		}
		if n, ok := r[p.Serial]; ok {
			if out == nil {
				out = append([]byte(nil), data...)
			}
			ogg.SetSerial(out[off:off+p.Length], n)
		}
		off += p.Length
	}
	if out == nil {
		return data
	}
	return out
}

// setup returns s with the serial numbers r maps changed, as apply does.
func (r renames) setup(s *stream.Setup) *stream.Setup {
	if len(r) == 0 || s == nil {
		return s
	}
	parts := make([][]byte, len(s.Parts()))
	for i, part := range s.Parts() {
		parts[i] = r.apply(part)
	}
	return stream.NewSetup(parts...)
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

// fallbackGone says that the fallback's stream ended.
const fallbackGone = "The mount's fallback has no stream, so the mount's stream ended; it resumes when the fallback has one."

// end ends the mount's stream, if the player's Feed holds it. If the
// mount's listeners were receiving the fallback, it tells Events why
// they no longer are: reason, and the sentence msg.
func (p *player) end(reason, msg string) {
	p.closeFeed()
	if w, announced := p.standby.stopPlaying(); announced {
		p.emitEnded(w, reason, msg)
	}
}
