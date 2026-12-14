// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package httpstream

import (
	"hash/maphash"
	"net/netip"
	"sync"
	"time"

	"github.com/xogium/skywave/internal/codec/formats"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/netx"
	"github.com/xogium/skywave/internal/stream"
)

// preroll plays a mount's preroll_file to one listener. The file takes
// the place of as much live audio as it lasts: the listener's reader goes
// through the stream all the while, and each part of the file is sent
// once the live audio it replaces has gone by. The listener's player thus
// buffers what it would have buffered of the stream, the burst on
// connecting included, and no delay builds up.
type preroll struct {
	roll *mount.Roll
	// format is the name of the file's and the stream's format.
	format string
	// next is the index of the file's unit to send next.
	next int
	// passed is the live audio that went by, since the time since, when
	// the first of it did, and step the length of the last chunk of it.
	passed stream.Timeline
	since  time.Time
	step   time.Duration
	// live is the metadata of that chunk.
	live *meta.Block
	// guest is told when the listener has heard the file.
	guest *guest
}

// newPreroll returns the preroll of a listener that reads m's stream with
// rd, or nil when it hears none, and its guest, which must leave once the
// listener has gone, or nil when the mount does not remember listeners.
func (h *Handler) newPreroll(m *mount.Mount, rd *stream.Reader, remote, agent string) (*preroll, *guest) {
	roll := m.Preroll(rd)
	if roll == nil {
		return nil, nil
	}
	var g *guest
	if after := m.Config().PrerollRepeatAfter.Std(); after > 0 {
		g = h.guests.arrive(m.Path(), remote, agent, after)
		if g != nil && g.heard {
			return nil, g
		}
	}
	format, _ := formats.ByContentType(roll.File.ContentType)
	return &preroll{roll: roll, format: format.Name, guest: g}, g
}

// read passes over the live audio that rd has, and appends to dst the
// parts of the file that replace it, up to maxBytes in total but always
// at least one. done is set once the whole file was appended and all the
// audio it replaces has gone by. Its errors are those of stream.Reader.
func (p *preroll) read(dst [][]byte, rd *stream.Reader, maxBytes int) (out [][]byte, done bool, err error) {
	units := p.roll.File.Units
	total := 0
	for {
		gone := p.passed.Duration()
		if gone == 0 && !p.since.IsZero() {
			// The stream does not say how long its audio is.
			gone = time.Since(p.since)
		}
		// The next chunk is left for the listener when that comes
		// closer to the file's end than passing over it too.
		over := gone > 0 && gone+p.step/2 >= p.roll.File.Duration
		for ; p.next < len(units) && (over || units[p.next].Start < gone); p.next++ {
			data := units[p.next].Data
			if total > 0 && total+len(data) > maxBytes {
				return dst, false, nil
			}
			dst = append(dst, data)
			total += len(data)
		}
		if over {
			return dst, true, nil
		}
		c, ok, err := rd.Next()
		if err != nil || !ok {
			return dst, false, err
		}
		if p.since.IsZero() {
			p.since = time.Now()
			if p.format == "flac" && c.Setup != nil {
				// The decoder keeps the stream's STREAMINFO: its frames
				// may be larger than the file's.
				dst = append(dst, c.Setup.Parts()...)
				total += c.Setup.Len()
			}
		}
		p.passed.Add(c.Media)
		p.step, p.live = c.Media.Duration(), c.Metadata
	}
}

// metadata returns what the listener is told while the file plays: the
// file's title, or the stream's when it has none.
func (p *preroll) metadata() *meta.Block {
	if p.roll.Metadata != nil {
		return p.roll.Metadata
	}
	return p.live
}

// maxGuests is the most listeners remembered at once, so that connections
// from many addresses cannot fill the memory.
const maxGuests = 1 << 16

// guestKey names a listener across its connections: by its address, an
// IPv6 one by its /64, and the program it plays the mount with.
type guestKey struct {
	mount string
	addr  netip.Prefix
	agent uint64
}

// guests remembers who has heard which mount's preroll_file.
type guests struct {
	seed maphash.Seed
	mu   sync.Mutex
	// known holds the listeners who heard the file and are connected, or
	// left less than the mount's preroll_repeat_after ago, or longer ago
	// and not yet forgotten.
	known map[guestKey]*visits
}

// visits are the connections of one listener who has heard the file.
type visits struct {
	// here is how many are open, and until when the listener is
	// forgotten once none is.
	here  int
	until time.Time
}

// guest is one connection's entry in guests. It is used by one goroutine.
type guest struct {
	guests *guests
	key    guestKey
	after  time.Duration
	// heard is set once the connection counts among the listener's
	// visits: from the start, when the listener had heard the file
	// before, or once it has.
	heard bool
}

// arrive returns the guest at remote that plays the mount at path with
// agent, whom a pre-roll it has heard is not played to until it has been
// away for after. It returns nil when remote is not an address.
func (gs *guests) arrive(path, remote, agent string, after time.Duration) *guest {
	addr, ok := netx.Group(netx.RemoteAddr(remote))
	if !ok {
		return nil
	}
	g := &guest{guests: gs, key: guestKey{mount: path, addr: addr, agent: maphash.String(gs.seed, agent)}, after: after}
	gs.mu.Lock()
	defer gs.mu.Unlock()
	if v := gs.known[g.key]; v != nil && (v.here > 0 || time.Now().Before(v.until)) {
		v.here++
		g.heard = true
	}
	return g
}

// hear records that the guest has heard the whole file.
func (g *guest) hear() {
	if g == nil || g.heard {
		return
	}
	gs := g.guests
	gs.mu.Lock()
	defer gs.mu.Unlock()
	v := gs.known[g.key]
	if v == nil {
		if !gs.makeRoom(time.Now()) {
			return
		}
		v = &visits{}
		gs.known[g.key] = v
	}
	v.here++
	g.heard = true
}

// makeRoom forgets some of the listeners who have been away long enough,
// looking at a few each time so that nobody waits, and reports whether
// another can be remembered. When the table is full it forgets one who is
// away early. gs.mu is held.
func (gs *guests) makeRoom(now time.Time) bool {
	looked := 0
	for k, v := range gs.known {
		if v.here == 0 && (len(gs.known) >= maxGuests || !now.Before(v.until)) {
			delete(gs.known, k)
		}
		if looked++; looked == 16 {
			break
		}
	}
	return len(gs.known) < maxGuests
}

// leave records that the guest's connection has ended.
func (g *guest) leave() {
	if g == nil || !g.heard {
		return
	}
	gs := g.guests
	gs.mu.Lock()
	defer gs.mu.Unlock()
	v := gs.known[g.key]
	v.here--
	v.until = time.Now().Add(g.after)
}
