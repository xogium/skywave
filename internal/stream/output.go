// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package stream

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/xogium/skywave/internal/codec"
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
// left and then its end, and starts a new Ring. A Feed publishes nothing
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
	// tap receives the Output's streams as they are published, or is
	// nil; guarded by mu.
	tap Tap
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
}

// NewOutput returns an Output whose streams are each held in a Ring of
// at most maxBytes in at most slots chunks, waking waiting listeners at
// most once per interval, as NewRing does.
func NewOutput(maxBytes, slots int, interval time.Duration) *Output {
	o := &Output{maxBytes: maxBytes, slots: slots, interval: interval, history: meta.NewHistory(0)}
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

// record gives the history b, the metadata of a chunk being published,
// when it is not the block it was last given. o.mu is held.
func (o *Output) record(b *meta.Block) {
	if b == o.recorded {
		return
	}
	o.recorded = b
	o.history.Record(b, time.Now())
}

// Changed returns a channel that is closed when a stream starts, a Feed
// publishes its first data, or the running stream ends. Take it before looking at the Output, so that a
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

// Feed is the handle one source writes to an Output through. Only one
// goroutine may write through it; its metadata may be read and set from
// any.
type Feed struct {
	out         *Output
	contentType string
	// metadata is the Feed's current ICY block, nil until a title is set.
	metadata atomic.Pointer[meta.Block]
	// info is what the Feed's source declares about its stream, nil
	// until SetInfo is called.
	info atomic.Pointer[meta.StreamInfo]

	// The fields below are guarded by out.mu.
	key   string
	setup *Setup
	// meta is the metadata of the data the Feed writes from now on.
	meta *meta.Block
	// pending holds what the Feed wrote before it was published, and
	// pendingBytes its size; ready is set once it holds a chunk a
	// listener may start at.
	pending      []pending
	pendingBytes int
	ready        bool
	closed       bool
	// outcome says what publishing the Feed did to the stream that was
	// running.
	outcome Outcome
	// settled is closed once outcome is final.
	settled chan struct{}
	// mismatches are the fields in which the Feed's key differed from
	// the running stream's, when its outcome is Restarted.
	mismatches []codec.Mismatch
}

// pending is a chunk a Feed wrote before it was published.
type pending struct {
	data  []byte
	join  bool
	setup *Setup
	meta  *meta.Block
	media Media
}

// Outcome says what a Feed's first data did to the stream that was
// running when it was published.
type Outcome int

// Outcomes of publishing a Feed.
const (
	// Unpublished means the Feed has published nothing yet.
	Unpublished Outcome = iota
	// Started means no stream was running: the Feed started one.
	Started
	// Continued means the Feed continued the running stream after a
	// boundary, so its listeners kept playing.
	Continued
	// Restarted means the Feed's stream could not continue the running
	// one, which ended, and the Feed started a new one.
	Restarted
)

// SetKey sets the key that says which streams the Feed's stream can
// continue: a running stream whose key has no codec.Mismatches with it.
// It applies until the Feed publishes its first data.
func (f *Feed) SetKey(key string) {
	f.out.mu.Lock()
	f.key = key
	f.out.mu.Unlock()
}

// SetSetup sets the setup data that new listeners starting at data the
// Feed writes from now on receive first.
func (f *Feed) SetSetup(s *Setup) {
	f.out.mu.Lock()
	f.setup = s
	f.out.mu.Unlock()
}

// Write publishes data as a chunk a new listener may start at, as
// Ring.Append does. The Output takes ownership of data. Data from a Feed
// that is no longer the newest is discarded.
func (f *Feed) Write(data []byte) { f.WriteMedia(data, true, Media{}) }

// WriteContinuation publishes data like Write, as a chunk a new listener
// may not start at, as Ring.AppendContinuation does.
func (f *Feed) WriteContinuation(data []byte) { f.WriteMedia(data, false, Media{}) }

// WriteMedia publishes data like Write when join is set, or like
// WriteContinuation when it is not, as a chunk holding m audio, which
// the Output's timeline counts once the chunk is published. It reports
// whether the Feed is still the newest, so that the data was kept.
func (f *Feed) WriteMedia(data []byte, join bool, m Media) bool {
	o := f.out
	o.mu.Lock()
	defer o.mu.Unlock()
	switch {
	case f != o.active:
		return false // Replaced: discarded.
	case len(data) == 0:
	case f == o.writer:
		o.append(f, data, join, m)
	default:
		f.pending = append(f.pending, pending{data: data, join: join, setup: f.setup, meta: f.meta, media: m})
		f.pendingBytes += len(data)
		f.ready = f.ready || join
		o.publish(f)
	}
	return true
}

// append writes a chunk of f to the running Ring. o.mu is held.
func (o *Output) append(f *Feed, data []byte, join bool, m Media) {
	o.run.ring.SetSetup(f.setup)
	o.run.ring.SetMetadata(f.meta)
	o.run.ring.AppendMedia(data, join, m)
	o.timeline.Add(m)
	o.record(f.meta)
	if o.tap != nil {
		o.tap.Chunk(data, join, m, f.setup, f.meta)
	}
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
		o.run.key = f.key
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
	for _, p := range f.pending {
		o.run.ring.SetSetup(p.setup)
		o.run.ring.SetMetadata(p.meta)
		o.run.ring.AppendMedia(p.data, p.join, p.media)
		o.timeline.Add(p.media)
		o.record(p.meta)
		if o.tap != nil {
			o.tap.Chunk(p.data, p.join, p.media, p.setup, p.meta)
		}
	}
	f.pending, f.pendingBytes = nil, 0
	o.writer = f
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

// newRun starts a stream for f. o.mu is held.
func (o *Output) newRun(f *Feed) {
	o.run = &run{ring: NewRing(o.maxBytes, o.slots, o.interval), contentType: f.contentType, key: f.key}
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
		o.run.ring.Close()
		o.run = nil
		o.current.Store(nil)
		o.notifyChanged()
		if o.tap != nil {
			o.tap.End()
		}
	}
	o.writer, o.active = nil, nil
	o.shown.Store(nil)
	o.notifyMetadata()
}

// Close ends the Feed. end, which may be nil, is what the Feed's stream
// needs to end cleanly, such as the last pages of an Ogg stream cut off
// in the middle; it is written after the Feed's data if listeners are
// receiving that data. When no newer Feed has replaced it, the running
// stream ends; otherwise the newer Feed may now publish. A Feed that
// never published discards what it held.
func (f *Feed) Close(end []byte) {
	o := f.out
	o.mu.Lock()
	defer o.mu.Unlock()
	if f.closed {
		return
	}
	f.closed = true
	if f.outcome == Unpublished {
		close(f.settled)
	}
	f.pending, f.pendingBytes = nil, 0
	switch f {
	case o.writer:
		if len(end) > 0 {
			o.append(f, end, false, Media{})
		}
		if o.active == f || o.active == nil {
			o.endRun()
		} else {
			o.publish(o.active)
		}
	case o.active:
		o.active = nil
		if o.writer == nil || o.writer.closed {
			o.endRun()
		}
	}
}

// Outcome returns what publishing the Feed did to the stream that was
// running, or Unpublished if it has published nothing yet.
func (f *Feed) Outcome() Outcome {
	f.out.mu.Lock()
	defer f.out.mu.Unlock()
	return f.outcome
}

// Mismatches returns the fields in which the Feed's stream could not
// continue the running one, when its Outcome is Restarted, and nil
// otherwise.
func (f *Feed) Mismatches() []codec.Mismatch {
	f.out.mu.Lock()
	defer f.out.mu.Unlock()
	return f.mismatches
}

// Key returns the Feed's key, as SetKey last set it.
func (f *Feed) Key() string {
	f.out.mu.Lock()
	defer f.out.mu.Unlock()
	return f.key
}

// Settled returns a channel that is closed once the Feed's Outcome is
// final: when the Feed is published, or when it closes unpublished.
func (f *Feed) Settled() <-chan struct{} { return f.settled }

// SetInfo sets what the Feed's source declares about its stream, such
// as the station's name, which listeners are told when they connect
// while the Feed is shown.
func (f *Feed) SetInfo(info meta.StreamInfo) { f.info.Store(&info) }

// Info returns what SetInfo last set, or nothing.
func (f *Feed) Info() meta.StreamInfo {
	if p := f.info.Load(); p != nil {
		return *p
	}
	return meta.StreamInfo{}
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

// Metadata returns the Feed's current metadata, or nil if none has been
// set. A new Feed starts without any.
func (f *Feed) Metadata() *meta.Block { return f.metadata.Load() }

// SetMetadata replaces the Feed's metadata from the data it writes next
// on: a listener sends the new block once it is sending that data, so
// each listener receives the title of the audio it is receiving, however
// far behind the newest data it is. A Feed that has closed or been
// replaced keeps the metadata it had, so a source that is being replaced
// cannot change the title of what listeners receive from it.
func (f *Feed) SetMetadata(b *meta.Block) {
	o := f.out
	o.mu.Lock()
	defer o.mu.Unlock()
	if f != o.active || f.closed {
		return
	}
	f.metadata.Store(b)
	f.meta = b
	if o.shown.Load() == f {
		o.notifyMetadata()
	}
}
