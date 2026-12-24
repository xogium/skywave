// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package stream holds a mount's stream data: the ring of recent stream
// data that a source writes and every listener reads.
package stream

import (
	"errors"
	"slices"
	"sync/atomic"
	"time"

	"github.com/xogium/skywave/internal/meta"
)

// Errors returned by Reader.Read.
var (
	// ErrLagged means the reader fell further behind than the ring
	// holds: the data it needed next has been replaced.
	ErrLagged = errors.New("the listener fell behind the oldest data the mount keeps")
	// ErrEnded means the source has ended and the reader has read
	// everything that was written.
	ErrEnded = errors.New("the stream has ended")
)

// chunk is one piece of stream data. Its fields never change after it is
// published, so readers may hand data to the network without copying.
type chunk struct {
	seq  uint64
	data []byte
	// join reports whether a new reader may start at this chunk: whether
	// a decoder can begin with its first byte, given setup.
	join bool
	// setup is what a reader that starts at this chunk receives first,
	// or nil when the format needs nothing.
	setup *Setup
	// boundary reports whether a different stream starts at this chunk,
	// as when another source takes over: what came before belongs to
	// another stream.
	boundary bool
	// meta is the metadata of the chunk's audio, such as its title, or
	// nil when it has none. It is shared by every chunk the writer
	// appended while it applied.
	meta *meta.Block
	// media is the length of the chunk's audio, or zero when unknown.
	media Media
	// position is where the chunk's audio starts on the writer's
	// timeline.
	position time.Duration
}

// Setup is the data a decoder needs before any audio of a stream, such
// as a format's header packets. A reader that starts at a chunk receives
// the chunk's Setup first. A Setup is shared by every reader and never
// changes after it is made.
type Setup struct {
	parts [][]byte
	size  int
}

// NewSetup returns a Setup of parts, sent in order. It takes ownership of
// parts: the caller must not modify them afterwards.
func NewSetup(parts ...[]byte) *Setup {
	s := &Setup{parts: parts}
	for _, p := range parts {
		s.size += len(p)
	}
	return s
}

// Parts returns the setup data's parts, which are shared and must not
// be modified.
func (s *Setup) Parts() [][]byte { return s.parts }

// Len returns the size of the setup data in bytes.
func (s *Setup) Len() int { return s.size }

// Ring keeps the most recent stream data of a mount, up to a byte limit
// and a slot limit. It has a single writer, which calls Append and Close,
// and any number of Readers, which take no locks.
//
// Replaced chunks are not reused: a reader may still be writing one to
// the network, so each is freed by the garbage collector once no reader
// refers to it. Memory per mount stays bounded by the ring's limits plus
// the chunks readers are sending at that moment.
type Ring struct {
	slots    []atomic.Pointer[chunk]
	maxBytes int

	// head is the sequence number the next chunk gets; tail is the
	// oldest sequence number still held. Readers load both atomically.
	head atomic.Uint64
	tail atomic.Uint64
	// ended is set once the writer has closed the ring.
	ended atomic.Bool

	// position is where on the writer's timeline the next chunk's audio
	// starts, in nanoseconds. Readers use it only while the ring has
	// held nothing yet.
	position atomic.Int64

	// held is bytes, for readers other than the writer.
	held atomic.Int64

	// key is the key of the stream the ring holds, once it holds any.
	key atomic.Pointer[string]

	// Writer-only state.
	bytes int // Bytes held between tail and head.
	// quietBytes and quietChunks count what was appended since the ring
	// last woke every reader without waiting for its interval.
	quietBytes, quietChunks int
	// setup is given to every chunk appended from now on.
	setup *Setup
	// boundary is given to the next chunk appended.
	boundary bool
	// meta is given to every chunk appended from now on.
	meta *meta.Block

	// listeners wakes the readers that send to a listener, and
	// forwarders those that pass the data on to another ring.
	listeners, forwarders *bell
}

// forwardInterval is the longest a reader that waits with WaitForward
// sleeps after new data arrives. The readers of the ring it fills wait on
// top of that, and there are few such readers, so they are woken more
// often than listeners.
const forwardInterval = 25 * time.Millisecond

// NewRing returns a ring holding at most maxBytes of data in at most
// slots chunks. Waiting readers are woken at most once per interval
// while data is flowing, or per forwardInterval if that is shorter and
// they wait with WaitForward, and at once when the ring is closed or a
// quarter of it was filled meanwhile.
func NewRing(maxBytes, slots int, interval time.Duration) *Ring {
	return &Ring{
		slots:      make([]atomic.Pointer[chunk], max(slots, 2)),
		maxBytes:   max(maxBytes, 1),
		listeners:  newBell(interval),
		forwarders: newBell(min(interval, forwardInterval)),
	}
}

// SetSetup sets the setup data that readers starting at chunks appended
// from now on receive first; nil means none.
func (r *Ring) SetSetup(s *Setup) { r.setup = s }

// SetMetadata sets the metadata of the audio in chunks appended from now
// on, so that each reader receives a title with the audio it belongs to;
// nil means none. The block is shared, not copied.
func (r *Ring) SetMetadata(b *meta.Block) { r.meta = b }

// SetPosition sets where on the writer's timeline the audio of the next
// chunk appended starts. Chunks keep the position set last.
func (r *Ring) SetPosition(d time.Duration) { r.position.Store(int64(d)) }

// MarkBoundary marks the next chunk appended as the start of a different
// stream, such as another source's. Readers receive it like any other
// chunk, and Reader.Boundary reports it.
func (r *Ring) MarkBoundary() { r.boundary = true }

// Append publishes data as the next chunk, one a new reader may start
// at. The ring takes ownership of data: the caller must not modify it
// afterwards. Empty data is ignored. The oldest chunks are dropped to
// stay within the ring's limits; a single chunk larger than the byte
// limit is still kept on its own.
func (r *Ring) Append(data []byte) { r.AppendMedia(data, true, Media{}) }

// AppendContinuation publishes data as the next chunk, like Append, but
// one a new reader may not start at, because a decoder cannot begin with
// its first byte. A reader that is already reading receives it as usual.
func (r *Ring) AppendContinuation(data []byte) { r.AppendMedia(data, false, Media{}) }

// AppendMedia publishes data as the next chunk, like Append when join is
// set and like AppendContinuation when it is not, holding m audio.
func (r *Ring) AppendMedia(data []byte, join bool, m Media) {
	if len(data) == 0 || r.ended.Load() {
		return
	}
	head := r.head.Load()
	oldTail := r.tail.Load()
	tail := oldTail
	n := uint64(len(r.slots))
	for tail < head && (head-tail >= n || r.bytes+len(data) > r.maxBytes) {
		old := r.slots[tail%n].Load()
		r.bytes -= len(old.data)
		tail++
	}
	// Publish the new tail before the slot is overwritten, so a reader
	// that sees the new chunk in a slot also sees that it lagged.
	r.tail.Store(tail)
	// Empty the slots of the chunks dropped, so that their data is
	// garbage now rather than when the head next reaches their slots:
	// with chunks much larger than minChunk, the ring has far more slots
	// than chunks within maxBytes, and the dropped chunks would keep
	// several times maxBytes alive. Readers take an empty slot, like an
	// overwritten one, as a sign that they lagged.
	for seq := oldTail; seq < tail; seq++ {
		r.slots[seq%n].Store(nil)
	}
	r.slots[head%n].Store(&chunk{seq: head, data: data, join: join, setup: r.setup, boundary: r.boundary, meta: r.meta, media: m, position: time.Duration(r.position.Load())})
	r.boundary = false
	r.bytes += len(data)
	r.held.Store(int64(r.bytes))
	r.head.Store(head + 1)
	// A source that catches up after a stall can fill the ring within an
	// interval. Readers that slept through that would have lost their
	// place in it, so they are woken well before.
	r.quietBytes += len(data)
	r.quietChunks++
	now := r.quietBytes >= r.maxBytes/4 || r.quietChunks >= len(r.slots)/4
	if now {
		r.quietBytes, r.quietChunks = 0, 0
	}
	r.forwarders.ring(now)
	r.listeners.ring(now)
}

// Held returns the bytes of stream data the ring holds.
func (r *Ring) Held() int64 { return r.held.Load() }

// Close marks the end of the stream and wakes every waiting reader.
// Readers still receive the data held, then ErrEnded.
func (r *Ring) Close() {
	if r.ended.Swap(true) {
		return
	}
	r.forwarders.ring(true)
	r.listeners.ring(true)
}

// Reader reads a Ring from its own position. A Reader is used by one
// goroutine.
type Reader struct {
	ring *Ring
	next uint64
	// started is set once the reader has returned data.
	started bool
	// joined is set once the reader has started at a chunk a reader may
	// start at; until then it passes over the others.
	joined bool
	// boundary is set when the data the last Read returned begins a
	// different stream.
	boundary bool
	// meta is the metadata of the data the last Read returned.
	meta *meta.Block
	// omitSetup is set when the reader's first Read must not begin with
	// setup data.
	omitSetup bool
}

// Key returns the key of the stream that rd reads, which says which other
// streams a decoder can play after it, also once it has ended. It reports
// false while nothing of the stream was published.
func (rd *Reader) Key() (string, bool) {
	key := rd.ring.key.Load()
	if key == nil {
		return "", false
	}
	return *key, true
}

// NewReader returns a reader that starts at least burst bytes before the
// newest data, at the start of a chunk a reader may start at, or at the
// oldest such chunk if the ring holds less than that. Its first read
// begins with that chunk's setup data.
func (r *Ring) NewReader(burst int) *Reader {
	head := r.head.Load()
	start := head
	total := 0
	n := uint64(len(r.slots))
	// startJoin reports whether a reader may start at start; at head,
	// which holds nothing yet, Read waits for a chunk it may start at.
	startJoin := true
	for start > r.tail.Load() && (total < burst || !startJoin) {
		c := r.slots[(start-1)%n].Load()
		if c == nil || c.seq != start-1 {
			break // Replaced by the writer meanwhile; Read moves on to a valid start.
		}
		total += len(c.data)
		start--
		startJoin = c.join
	}
	return &Reader{ring: r, next: start}
}

// Position returns where on the writer's timeline the first audio that
// the reader will read starts; call it before the first read. It
// reports false when that audio was replaced meanwhile. A reader that
// waits for its first chunk gets the position of the next one, which is
// not exact when that is a chunk readers may not start at.
func (rd *Reader) Position() (time.Duration, bool) {
	r := rd.ring
	n := uint64(len(r.slots))
	for seq := rd.next; seq < r.head.Load(); seq++ {
		c := r.slots[seq%n].Load()
		if c == nil || c.seq != seq {
			return 0, false
		}
		if c.join {
			return c.position, true
		}
	}
	// It waits for the next chunk, which starts where the newest ends.
	head := r.head.Load()
	if head == 0 {
		return time.Duration(r.position.Load()), true
	}
	c := r.slots[(head-1)%n].Load()
	if c == nil || c.seq != head-1 {
		return 0, false
	}
	return c.position + c.media.Duration(), true
}

// skipDropped moves a reader that has not returned anything yet to the
// oldest chunk of the ring, when the writer dropped the one it was to
// start at: it has lost nothing its listener would miss. It reports false
// for a reader that has started, which lagged.
func (rd *Reader) skipDropped() bool {
	if rd.started {
		return false
	}
	// The writer moves the tail before it empties a slot, so this is
	// always beyond the chunk that was found dropped.
	rd.next = rd.ring.tail.Load()
	return true
}

// maxReadChunks is the most chunks one Read returns. Chunks of real
// streams hold a frame or a page, so maxBytes is reached first; a source
// that sends a few bytes at a time would otherwise make every listener's
// Read return a slice for each of thousands of tiny chunks, which the
// listener keeps until its next write.
const maxReadChunks = 1024

// Read appends to dst the data of every chunk available to the reader,
// up to maxBytes in total and maxReadChunks chunks (always at least one
// chunk), and returns the extended slice. The returned slices are shared and must not be
// modified. When nothing is available it returns dst unchanged and a nil
// error; wait on Wait before reading again. It returns ErrLagged when
// the reader fell behind the ring after it had started, and ErrEnded once the stream has ended
// and everything has been read. A Read never returns data from both
// sides of a boundary: it stops before a chunk that starts a different
// stream, and the next Read begins with it. Likewise all the data a
// Read returns has the same metadata, which Metadata reports: a Read
// stops before a chunk whose metadata differs.
func (rd *Reader) Read(dst [][]byte, maxBytes int) ([][]byte, error) {
	r := rd.ring
	n := uint64(len(r.slots))
	start := len(dst)
	total := 0
	chunks := 0
	rd.boundary = false
	for {
		head := r.head.Load()
		if rd.next >= head {
			if len(dst) == start && r.ended.Load() && rd.next >= r.head.Load() {
				return dst, ErrEnded
			}
			return dst, nil
		}
		c := r.slots[rd.next%n].Load()
		if rd.next < r.tail.Load() || c == nil || c.seq != rd.next {
			if rd.skipDropped() {
				continue
			}
			return dst, ErrLagged
		}
		if !rd.joined {
			if !c.join {
				rd.next++ // Not a valid start; wait for one.
				continue
			}
			rd.joined, rd.started = true, true
			if c.setup != nil && !rd.omitSetup {
				dst = append(dst, c.setup.parts...)
				total += c.setup.size
			}
		} else if c.boundary {
			if total > 0 {
				return dst, nil // The other stream starts with the next Read.
			}
			rd.boundary = true
		} else if total > 0 && (total+len(c.data) > maxBytes || chunks >= maxReadChunks) {
			return dst, nil
		}
		if chunks > 0 && c.meta != rd.meta {
			return dst, nil // The next Read begins with the new metadata.
		}
		rd.meta = c.meta
		chunks++
		dst = append(dst, c.data)
		total += len(c.data)
		rd.next++
	}
}

// Last returns the data of at most the n newest chunks the ring holds,
// oldest first. The slices are shared and must not be modified.
func (r *Ring) Last(n int) [][]byte {
	head := r.head.Load()
	slots := uint64(len(r.slots))
	var out [][]byte
	for seq := head; seq > r.tail.Load() && len(out) < n; seq-- {
		c := r.slots[(seq-1)%slots].Load()
		if c == nil || c.seq != seq-1 {
			break // Replaced by the writer meanwhile.
		}
		out = append(out, c.data)
	}
	slices.Reverse(out)
	return out
}

// Chunk is one chunk of a Ring as Reader.Next returns it. Its data is
// shared and must not be modified.
type Chunk struct {
	Data []byte
	// Join reports whether a new reader may start at the chunk.
	Join bool
	// Setup is what a reader starting at the chunk receives first, or
	// nil.
	Setup *Setup
	// Boundary reports whether a different stream starts at the chunk.
	// A reader's first chunk is never reported as a boundary.
	Boundary bool
	// Metadata is the metadata of the chunk's audio, or nil.
	Metadata *meta.Block
	// Media is the length of the chunk's audio, or zero when unknown.
	Media Media
}

// Next returns the next chunk available to the reader, without its
// setup data, which Chunk.Setup holds; ok is false when none is
// available yet. Its errors are those of Read. Like Read, a reader that
// has not yet started passes over chunks it may not start at. A Reader
// that used Next must call Rejoin before Read.
func (rd *Reader) Next() (c Chunk, ok bool, err error) {
	r := rd.ring
	n := uint64(len(r.slots))
	for {
		head := r.head.Load()
		if rd.next >= head {
			if r.ended.Load() && rd.next >= r.head.Load() {
				return Chunk{}, false, ErrEnded
			}
			return Chunk{}, false, nil
		}
		ch := r.slots[rd.next%n].Load()
		if rd.next < r.tail.Load() || ch == nil || ch.seq != rd.next {
			if rd.skipDropped() {
				continue
			}
			return Chunk{}, false, ErrLagged
		}
		rd.next++
		if !rd.joined && !ch.join {
			continue // Not a valid start; wait for one.
		}
		boundary := rd.joined && ch.boundary
		rd.joined, rd.started = true, true
		return Chunk{Data: ch.data, Join: ch.join, Setup: ch.setup, Boundary: boundary, Metadata: ch.meta, Media: ch.media}, true, nil
	}
}

// Boundary reports whether the data the last Read returned begins a
// different stream, as Ring.MarkBoundary marked it, so that what came
// before it belongs to another stream. A reader's first data is never
// reported as a boundary: the reader starts there.
func (rd *Reader) Boundary() bool { return rd.boundary }

// OmitSetup makes the reader's first Read start with the chunk it starts
// at, without that chunk's setup data: for a reader that continues a
// stream whose setup data the receiving decoder already has, such as a
// native FLAC stream with the same STREAMINFO parameters. Call it before
// the first Read.
func (rd *Reader) OmitSetup() { rd.omitSetup = true }

// Rejoin makes the reader start anew where it is, as if it had just been
// made: its next Read or Next begins with the next chunk a reader may
// start at, and Read gives that chunk's setup data first. It is for a
// reader that passed over data its listener did not receive.
func (rd *Reader) Rejoin() { rd.joined = false }

// Metadata returns the metadata of the data the last Read returned, such
// as the title of its audio, or nil when it has none.
func (rd *Reader) Metadata() *meta.Block { return rd.meta }

// Wait returns a channel that is closed when new data may be available
// or the stream has ended. Take it before calling Read, so that data
// appended in between is not missed.
func (rd *Reader) Wait() <-chan struct{} {
	return rd.ring.listeners.wait()
}

// WaitForward is Wait for a reader that passes the data on to another ring,
// which is woken sooner.
func (rd *Reader) WaitForward() <-chan struct{} {
	return rd.ring.forwarders.wait()
}

// Behind returns how many chunks the reader is behind the newest data.
func (rd *Reader) Behind() uint64 {
	head := rd.ring.head.Load()
	if rd.next >= head {
		return 0
	}
	return head - rd.next
}
