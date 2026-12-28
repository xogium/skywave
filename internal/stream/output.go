// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package stream

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/flac"
	"github.com/xogium/skywave/internal/codec/ogg"
	"github.com/xogium/skywave/internal/meta"
)

// Output is the stream a mount's listeners play. It belongs to the mount
// and outlives the sources that write to it, each through a Feed of its
// own; one Feed at a time, the newest started, may write.
//
// The data is held in a Ring for as long as one stream runs. A new Feed
// whose stream can continue the running one, as its key says, carries on
// in the same Ring after a boundary, so that listeners keep playing; one
// that cannot ends the running stream, whose listeners receive what is
// left and then its end, and starts a new Ring. A Feed started with
// StartNext instead waits behind the newest one, which goes on writing,
// until Activate puts it in its place. A Feed publishes nothing
// until its first chunk a listener may start at, and not before the Feed
// it replaces has closed, so that the switch falls between whole frames
// of both and after anything the old Feed needed to end its stream.
//
// Listeners take no lock: they read the running stream's Ring through an
// atomic pointer.
type Output struct {
	maxBytes, slots int
	interval        time.Duration

	// mu guards the fields below it and every write to the running
	// Ring. It is taken after a mount's lock, never before, and before
	// a Ring's own; it is never held during network I/O.
	mu sync.Mutex
	// run is the running stream, or nil when there is none.
	run *run
	// writer is the Feed whose data the run's Ring holds last, or nil.
	writer *Feed
	// active is the newest Feed started that has not closed, or nil.
	active *Feed
	// next is the Feed StartNext started last, until Activate is called
	// for it or it closes, or nil. While it is set, the running stream
	// does not end, so that listeners wait for it.
	next *Feed
	// held says that the running stream has no audio until another Feed
	// publishes or the newest writes again, as Held describes.
	held bool

	// current is run, for listeners.
	current atomic.Pointer[run]
	// changed is closed and replaced whenever a stream starts or ends.
	changed atomic.Pointer[chan struct{}]
	// metaChanged is closed and replaced whenever what Metadata returns
	// may have changed.
	metaChanged atomic.Pointer[chan struct{}]
	// shown is the Feed whose metadata listeners receive.
	shown atomic.Pointer[Feed]
	// timeline is the audio of every chunk published, from any Feed
	// and any stream, guarded by mu.
	timeline Timeline
	// history records the metadata of the chunks published, and
	// recorded is the block it was last given, guarded by mu.
	history  *meta.History
	recorded *meta.Block
	// songs is the log of the songs published, guarded by mu.
	songs meta.SongLog
	// timelineID names the timeline, so that a position on it is never
	// taken for one on another Output's.
	timelineID string
	// tap receives the Output's streams as they are published, or is
	// nil; guarded by mu.
	tap Tap
	// largerBlocks, when set, is told when FLAC in Ogg goes on with
	// larger blocks, as OnLargerBlocks describes; guarded by mu.
	largerBlocks func(before, after int)
}

// OnLargerBlocks makes the Output call f, on a goroutine of its own, when
// the running stream is FLAC in Ogg and goes on with a link whose largest
// block, in samples, is larger than that of the link before. Correct
// players follow; those built on ffmpeg play nothing of the new link.
func (o *Output) OnLargerBlocks(f func(before, after int)) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.largerBlocks = f
}

// Tap receives every stream an Output publishes, as it publishes it:
// Start when a stream starts, Chunk for each chunk in order, and End when
// it ends. A stream that replaces another may start without the other's
// End. Boundary comes before the first chunk of a Feed that continues
// the running stream, such as a fallback, a source that took over or one
// that reconnected: the data that follows comes from another encoder.
// Chunk's setup is the setup data a listener starting at that chunk
// receives first, or nil, and md the metadata of its audio, or nil; both
// are shared and must not be modified. Its
// methods are called with the Output's lock held, so they must be quick
// and must not call the Output.
type Tap interface {
	Start(contentType string)
	Chunk(data []byte, join bool, m Media, setup *Setup, md *meta.Block)
	Boundary()
	End()
}

// SetTap makes t receive the streams the Output publishes from now on,
// starting with the running one, if any, as if it had just started.
// A nil t receives nothing.
func (o *Output) SetTap(t Tap) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.tap = t
	if t != nil && o.run != nil {
		t.Start(o.run.contentType)
	}
}

// run is one stream that listeners play from its start to its end.
type run struct {
	ring        *Ring
	contentType string
	key         string
	// widened is given, the setup data last appended with, as widen
	// makes it for the key givenKey.
	given, widened *Setup
	givenKey       string
	// oggSetup is the setup data last appended with that is not nil, and
	// block the largest FLAC block its pages give, 0 for other formats.
	oggSetup *Setup
	block    int
}

// followBlocks notes the largest FLAC block that setup, which comes with
// the next chunk, gives in Ogg pages, and tells f when it has grown
// within the stream. o.mu is held.
func (r *run) followBlocks(setup *Setup, f func(before, after int)) {
	if setup == nil || setup == r.oggSetup {
		return
	}
	r.oggSetup = setup
	before := r.block
	r.block = 0
	for _, part := range setup.Parts() {
		r.block = max(r.block, ogg.LargestFLACBlock(part))
	}
	if f != nil && before > 0 && r.block > before {
		go f(before, r.block)
	}
}

// NewOutput returns an Output whose streams are each held in a Ring of
// at most maxBytes in at most slots chunks, waking waiting listeners at
// most once per interval, as NewRing does.
func NewOutput(maxBytes, slots int, interval time.Duration) *Output {
	o := &Output{maxBytes: maxBytes, slots: slots, interval: interval, history: meta.NewHistory(0),
		timelineID: fmt.Sprintf("%016x", rand.Uint64())} //nolint:gosec // An identifier needs no secure randomness.
	ch := make(chan struct{})
	o.changed.Store(&ch)
	mc := make(chan struct{})
	o.metaChanged.Store(&mc)
	return o
}

// MediaTime returns the length of the audio the Output has published,
// from every Feed and every stream since it was made: its timeline,
// which continues across takeovers, fallback switches and gaps without
// a stream.
func (o *Output) MediaTime() time.Duration {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.timeline.Duration()
}

// History returns the record of the metadata listeners have received:
// each distinct block, from any Feed and any stream, from when the
// first chunk carrying it was published. It keeps no entries until its
// size is set.
func (o *Output) History() *meta.History { return o.history }

// SetSongLog makes the Output log the songs it publishes and keep those
// that ended less than keep ago; 0 turns the log off and empties it.
func (o *Output) SetSongLog(keep time.Duration) {
	o.mu.Lock()
	defer o.mu.Unlock()
	on := o.songs.On()
	now := time.Now()
	o.songs.SetKeep(keep, now)
	if !on && o.run != nil {
		// The song that plays already is logged from here on.
		o.songs.Play(o.recorded, o.timeline.Duration(), now)
	}
}

// SongLog is what an Output's song log holds at one moment.
type SongLog struct {
	// TimelineID names the timeline the positions are on, and Position
	// is the end of the newest audio on it.
	TimelineID string
	Position   time.Duration
	// Songs holds the songs, newest first.
	Songs []meta.Song
}

// Songs returns the Output's song log, and false when it is off.
func (o *Output) Songs() (SongLog, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.songs.On() {
		return SongLog{}, false
	}
	return SongLog{TimelineID: o.timelineID, Position: o.timeline.Duration(), Songs: o.songs.Songs(time.Now())}, true
}

// TimelineID returns the name of the Output's timeline, which song logs
// and the positions of readers are on.
func (o *Output) TimelineID() string { return o.timelineID }

// record gives the history and the song log b, the metadata of a chunk
// being published whose audio starts at position, when it is not the
// block they were last given. An unlisted block is left out: the song
// before it goes on. o.mu is held.
func (o *Output) record(b *meta.Block, position time.Duration) {
	if b == o.recorded || b.Unlisted() {
		return
	}
	o.recorded = b
	now := time.Now()
	o.history.Record(b, now)
	o.songs.Play(b, position, now)
}

// appendTo writes a chunk to the running Ring and records it. o.mu is
// held.
func (o *Output) appendTo(data []byte, join bool, m Media, setup *Setup, md *meta.Block) {
	position := o.timeline.Duration()
	setup = o.run.widen(setup)
	o.run.followBlocks(setup, o.largerBlocks)
	o.run.ring.SetSetup(setup)
	o.run.ring.SetMetadata(md)
	o.run.ring.SetPosition(position)
	o.run.ring.AppendMedia(data, join, m)
	o.timeline.Add(m)
	o.record(md, position)
	if o.tap != nil {
		o.tap.Chunk(data, join, m, setup, md)
	}
}

// Changed returns a channel that is closed when a stream starts, a Feed
// publishes its first data, the running stream's key changes, the
// running stream is held or goes on after it was, or the running stream
// ends. Take it before looking at the Output, so that a
// change in between is not missed.
func (o *Output) Changed() <-chan struct{} { return *o.changed.Load() }

// MetadataChanged returns a channel that is closed when what Metadata
// returns may have changed: the shown Feed set new metadata, or another
// Feed, or none, is shown. Take it before calling Metadata, so that a
// change in between is not missed.
func (o *Output) MetadataChanged() <-chan struct{} { return *o.metaChanged.Load() }

// notifyMetadata wakes those waiting on MetadataChanged.
func (o *Output) notifyMetadata() {
	ch := make(chan struct{})
	close(*o.metaChanged.Swap(&ch))
}

// notifyChanged wakes those waiting on Changed. o.mu is held.
func (o *Output) notifyChanged() {
	ch := make(chan struct{})
	close(*o.changed.Swap(&ch))
}

// Key returns the running stream's key, which says which streams can
// continue it, and false when no stream is running or no Feed has
// published to it yet, so that its key is not known.
func (o *Output) Key() (string, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.run == nil || o.writer == nil {
		return "", false
	}
	return o.run.key, true
}

// Held reports whether the running stream is only kept open: nothing
// writes to it, and its listeners wait for a source that may come back or
// has yet to send its first audio.
func (o *Output) Held() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.held
}

// setHeld sets held, and tells those waiting on Changed when it was not
// so already. o.mu is held.
func (o *Output) setHeld(held bool) {
	if o.held != held {
		o.held = held
		o.notifyChanged()
	}
}

// Join returns a reader of the running stream that starts at least burst
// bytes before its newest data, as Ring.NewReader does, with the stream's
// content type. It reports false when no stream is running.
func (o *Output) Join(burst int) (*Reader, string, bool) {
	r := o.current.Load()
	if r == nil {
		return nil, "", false
	}
	return r.ring.NewReader(burst), r.contentType, true
}

// Last returns the data of at most the n newest chunks of the running
// stream, oldest first, or nil when no stream is running. The slices are
// shared and must not be modified.
func (o *Output) Last(n int) [][]byte {
	r := o.current.Load()
	if r == nil {
		return nil
	}
	return r.ring.Last(n)
}

// Buffered returns the bytes of the running stream the output's ring
// holds, or 0 when no stream is running.
func (o *Output) Buffered() int64 {
	r := o.current.Load()
	if r == nil {
		return 0
	}
	return r.ring.Held()
}

// ContentType returns the running stream's content type, and false when
// no stream is running.
func (o *Output) ContentType() (string, bool) {
	r := o.current.Load()
	if r == nil {
		return "", false
	}
	return r.contentType, true
}

// Metadata returns the newest metadata of the Feed whose data listeners
// are receiving, or nil when it has none or no stream is running. A
// listener behind the newest data sends the metadata of the data it is
// sending instead, which Reader.Metadata reports.
func (o *Output) Metadata() *meta.Block {
	f := o.shown.Load()
	if f == nil {
		return nil
	}
	return f.Metadata()
}

// Start returns a new Feed for a stream of contentType, which becomes the
// one Feed that may write: from now on, writes from the Feed it replaces
// are discarded. The Feed's key, which says which running streams it can
// continue, is contentType until SetKey changes it. When no stream is
// running, a stream of contentType starts at once, so that listeners can
// connect and wait for its first data.
func (o *Output) Start(contentType string) *Feed {
	f := &Feed{out: o, contentType: contentType, key: contentType, settled: make(chan struct{})}
	o.mu.Lock()
	o.active = f
	if o.run == nil {
		o.newRun(f)
	}
	o.mu.Unlock()
	return f
}

// StartNext returns a new Feed for a stream of contentType as Start does,
// but which waits behind the newest Feed: that one goes on writing, and
// others may be started in its place, until Activate is called. What the
// Feed writes meanwhile is kept, and ready, when set, is called once it
// holds a chunk a listener may start at, on the goroutine that writes it
// and with no lock of the Output's held. StartNext takes the place of a
// Feed it started before, whose writes are discarded from now on.
func (o *Output) StartNext(contentType string, ready func()) *Feed {
	f := &Feed{out: o, contentType: contentType, key: contentType, settled: make(chan struct{}), onReady: ready}
	o.mu.Lock()
	o.next = f
	if o.run == nil {
		o.newRun(f)
	}
	o.mu.Unlock()
	return f
}

// Activate makes f, the Feed StartNext returned last, the one Feed that
// may write, as Start does for the Feed it returns. It does nothing when
// f has closed or been replaced.
func (o *Output) Activate(f *Feed) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if f != o.next {
		return
	}
	o.next, o.active = nil, f
	o.publish(f)
}

// append writes a chunk of f to the running Ring. o.mu is held.
func (o *Output) append(f *Feed, data []byte, join bool, m Media) {
	o.appendTo(data, join, m, f.setup, f.meta)
}

// publish publishes f's pending chunks if f is the newest Feed, holds a
// chunk a listener may start at, and the Feed whose data the running
// stream holds last has closed. While that Feed has not, f waits, unless
// what it holds reaches the Output's byte limit. o.mu is held.
func (o *Output) publish(f *Feed) {
	if f != o.active || !f.ready {
		return
	}
	if w := o.writer; w != nil && !w.closed && f.pendingBytes < o.maxBytes {
		return
	}
	switch {
	case o.run == nil:
		f.outcome = Started
		o.newRun(f)
	case o.writer == nil && o.run.contentType == f.contentType:
		// A stream that started for a Feed and holds nothing yet.
		f.outcome = Started
		o.setRunKey(f.key)
	case o.writer == nil:
		f.outcome = Started
		o.run.ring.Close()
		o.newRun(f)
	default:
		f.mismatches = codec.Mismatches(o.run.key, f.key)
		if len(f.mismatches) == 0 {
			f.outcome = Continued
			o.run.ring.MarkBoundary()
			if o.tap != nil {
				o.tap.Boundary()
			}
			break
		}
		f.outcome = Restarted
		o.run.ring.Close()
		o.newRun(f)
	}
	o.setRunKey(o.run.key)
	for _, p := range f.pending {
		o.appendTo(p.data, p.join, p.media, p.setup, p.meta)
	}
	f.pending, f.pendingBytes = nil, 0
	o.writer, o.held = f, false
	o.shown.Store(f)
	close(f.settled)
	o.notifyChanged()
	o.notifyMetadata()
}

// SetLimits sets the limits of the Ring of each stream that starts from
// now on, as NewOutput's maxBytes and slots. The running stream keeps
// its Ring, since listeners read it in place. SetLimits reports whether
// a stream is running whose Ring has other limits, so that the new ones
// are pending until the next stream starts.
func (o *Output) SetLimits(maxBytes, slots int) (pending bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.maxBytes, o.slots = maxBytes, slots
	if o.run == nil {
		return false
	}
	r := o.run.ring
	return r.maxBytes != max(maxBytes, 1) || len(r.slots) != max(slots, 2)
}

// setRunKey sets the running stream's key, for the Output and for the
// readers of its Ring. o.mu is held.
func (o *Output) setRunKey(key string) {
	o.run.key = key
	o.run.ring.key.Store(&key)
}

// widen returns setup with the maximums of the run's key in place of
// smaller ones, as flac.Widen describes: the data that follows may be up
// to that large, whichever Feed writes it. The Output's mu is held.
func (r *run) widen(setup *Setup) *Setup {
	if setup == nil {
		return nil
	}
	if setup == r.given && r.key == r.givenKey {
		return r.widened
	}
	r.given, r.givenKey, r.widened = setup, r.key, setup
	var parts [][]byte
	for i, part := range setup.Parts() {
		wide := flac.Widen(part, r.key)
		if &wide[0] == &part[0] {
			continue
		}
		if parts == nil {
			parts = slices.Clone(setup.Parts())
		}
		parts[i] = wide
	}
	if parts != nil {
		r.widened = NewSetup(parts...)
	}
	return r.widened
}

// newRun starts a stream for f. o.mu is held.
func (o *Output) newRun(f *Feed) {
	o.run = &run{ring: NewRing(o.maxBytes, o.slots, o.interval), contentType: f.contentType, key: f.key}
	o.run.ring.SetPosition(o.timeline.Duration())
	o.current.Store(o.run)
	o.notifyChanged()
	if o.tap != nil {
		o.tap.Start(f.contentType)
	}
}

// endRun ends the running stream: its listeners receive what is left,
// then its end. o.mu is held.
func (o *Output) endRun() {
	if o.run != nil {
		// Listeners that see the end must not find the stream running:
		// they would take it for another that follows.
		o.current.Store(nil)
		o.run.ring.Close()
		o.run = nil
		o.notifyChanged()
		o.recorded = nil
		o.songs.Stop(o.timeline.Duration(), time.Now())
		if o.tap != nil {
			o.tap.End()
		}
	}
	o.writer, o.active, o.held = nil, nil, false
	o.shown.Store(nil)
	o.notifyMetadata()
}

// StreamInfo describes the stream that listeners receive now: what the
// shown Feed's source declares, with the sample rate and channels the
// Feed's key gives in place of the declared ones. It is empty while no
// Feed is shown.
func (o *Output) StreamInfo() meta.StreamInfo {
	f := o.shown.Load()
	if f == nil {
		return meta.StreamInfo{}
	}
	info := f.Info()
	rate, channels := codec.Audio(f.Key())
	if rate > 0 {
		info.SampleRate = rate
	}
	if channels > 0 {
		info.Channels = channels
	}
	return info
}

// Probe returns once it has taken the Output's lock, which every write
// and every Feed's start and end take, and released it, which shows that
// nothing holds it.
func (o *Output) Probe() {
	o.mu.Lock()
	defer o.mu.Unlock()
}
