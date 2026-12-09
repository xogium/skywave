// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package pump moves a source's stream into its mount, whatever protocol
// brought it: it splits the stream into frames where it can, keeps the
// setup data joiners need, paces and measures the source, feeds the
// mount's de-jitter buffer, and logs and reports how the stream ended.
package pump

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/formats"
	"github.com/xogium/skywave/internal/codec/ogg"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/ingest/pace"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/stream"
)

const (
	// readSize is the most a source read takes at once.
	readSize = 16 << 10
	// frameBufferSize holds a framed source's bytes until they make
	// whole frames: enough for several of the largest frames, the most a
	// splitter keeps while it confirms a sync word.
	frameBufferSize = 64 << 10
	// NoFramesLimit is how much data a framed source may send without a
	// whole frame before it is disconnected.
	NoFramesLimit = 64 << 10
	// NoAudioLimit is how much data dropped on purpose, such as ID3v2
	// tags or FLAC metadata blocks other than STREAMINFO, a framed source
	// may send without a whole frame before it is disconnected: enough
	// for a tag that carries cover art, but not so much that a source
	// sending no audio keeps its mount without end.
	NoAudioLimit = 16 << 20
	// MaxSetup is the most setup data, such as FLAC's marker and
	// STREAMINFO or Ogg's header pages, a stream may send before its
	// first audio: every listener that joins receives it first. It is
	// the limit Ogg links already have.
	MaxSetup = ogg.MaxSetup
	// resyncLogInterval is the least time between two warnings about a
	// source's stream losing its frames.
	resyncLogInterval = time.Minute
)

// errNoFrames reports a framed source that sent NoFramesLimit bytes
// without a whole frame.
var errNoFrames = errors.New("the source sent no whole frames of its declared format")

// errNoAudio reports a framed source that sent NoAudioLimit bytes of
// units that are dropped, such as tags, without a whole frame.
var errNoAudio = errors.New("the source sent only data that is not audio, such as tags")

// errUnpaced ends a source that sent audio too far ahead of real time on
// a mount whose unpaced_source is refuse.
var errUnpaced = errors.New("the source sent audio too far ahead of real time")

// Pump moves sources' streams into their mounts.
type Pump struct {
	counters *observe.Counters
	events   observe.Emitter
}

// New returns a Pump that counts sources and their bytes in counters and
// tells events when a source connects, ends, drifts or is throttled.
func New(counters *observe.Counters, events observe.Emitter) *Pump {
	return &Pump{counters: counters, events: events}
}

// Conn is a source connection whose Source has just been attached to its
// mount.
type Conn struct {
	// Source is the attached Source.
	Source *mount.Source
	// ContentType is the stream's content type.
	ContentType string
	// Remote is the source's address and UserAgent the program it says
	// it is.
	Remote, UserAgent string
	// Log is the connection's logger, which already names the mount and
	// the source's address.
	Log *slog.Logger
	// Info is what the source declares about its stream, such as the
	// station's name, from its headers.
	Info meta.StreamInfo
	// Attrs are added first to the log line saying the source
	// connected, such as the request method.
	Attrs []any
	// ConnectBurst, when set, is how long after the start the audio
	// that arrives counts as a burst sent on connect, which servers send
	// to relays: it is added to the mount's unpaced_allowance for this
	// connection instead of being throttled or refused.
	ConnectBurst time.Duration
}

// Stopped is a cause a source's context may end with to say why Skywave
// itself ended the stream, such as a relay removed from the
// configuration. Finish logs its Message and gives its Reason to the
// source_ended event.
type Stopped struct {
	// Reason is the source_ended event's reason, in snake case.
	Reason string
	// Message is the log line and event message, a full sentence.
	Message string
}

// Error returns the message.
func (s *Stopped) Error() string { return s.Message }

// Run is the stream of one source connection.
type Run struct {
	ctx context.Context
	src *mount.Source
	m   *mount.Mount
	log *slog.Logger
	st  *streamer
	jb  *jitter
}

// Start logs that c's source connected, tells the events, and prepares
// its stream. ctx ends when the source is to be disconnected: at
// shutdown, when another source takes the mount over, or when an
// administrator disconnects it. The caller must call Close once the
// stream is over, and Finish before it when the stream was read.
func (p *Pump) Start(ctx context.Context, c Conn) *Run {
	src, log, contentType := c.Source, c.Log, c.ContentType
	src.Identify(c.Remote, c.UserAgent)
	src.SetInfo(c.Info)
	p.counters.SourceConnections.Add(1)
	// Another source may have created the same mount in the meantime.
	m := src.Mount()
	format, framed := formats.ByContentType(contentType)
	formatName := format.Name
	if !framed {
		formatName = "passthrough"
	}
	msg := "A source connected."
	switch {
	case src.CreatedMount():
		msg = "A source connected and created the mount on the fly with the settings in mount_defaults."
	case src.ReplacedAnother():
		msg = "A source connected and took over the mount from the source that was connected."
	case src.FromFallback():
		msg = "A source connected to the mount while its listeners were receiving its fallback's stream."
	case src.Resumed():
		msg = "A source connected to the mount within its reconnect_grace, so its listeners, still connected, now receive its stream."
	}
	log.Info(msg, append(c.Attrs, "content_type", contentType, "format", formatName, "user_agent", c.UserAgent)...)
	if !framed {
		log.Warn("Skywave cannot split the source's format into frames, so it passes the stream through as it arrives; listeners may start mid-frame.",
			observe.ID("SW-SOURCE-PASSTHROUGH"), "content_type", contentType)
	}
	st := &streamer{
		ctx: ctx, src: src, log: log, received: &p.counters.SourceReceivedBytes, contentType: contentType, describe: format.Describe, stats: copyStats{since: time.Now()},
		events: p.events, mount: m.Path(), remote: c.Remote, sink: src,
	}
	st.notify(observe.EventSourceConnected, msg,
		observe.Field{Name: "user_agent", Value: c.UserAgent}, observe.Field{Name: "content_type", Value: contentType},
		observe.Field{Name: "format", Value: formatName})
	if src.ReplacedAnother() || src.Resumed() {
		// It returns once the source's Feed is published or closed, and
		// the caller's Close always closes it.
		go reportTakeover(src, log)
	}
	if framed {
		parse := format.Parse
		if format.New != nil {
			parse, st.track = format.New()
		}
		st.split = codec.NewSplitter(parse)
		st.bufSize = max(frameBufferSize, codec.ConfirmFrames*format.MaxUnit+readSize)
		st.meter = pace.New(driftWindow)
		st.driftLimit = float64(m.Config().DriftWarningPPM)
		st.allowance = m.Config().UnpacedAllowance.Std()
		st.refuseUnpaced = m.Config().UnpacedSource == config.UnpacedRefuse
		st.burstWindow = c.ConnectBurst
	}
	var jb *jitter
	if depth := m.Config().DejitterBuffer.Std(); depth > 0 {
		if framed {
			jb = newJitter(ctx, src, depth, log)
			st.sink = jb
			st.perFrame = true
			src.SetDejitter(jb.status)
			src.RouteMetadata(jb.setMetadata)
		} else {
			log.Info("The mount's dejitter_buffer does not apply to this source, because Skywave passes its stream through as it arrives, without the frame lengths it needs.",
				"dejitter_buffer", depth)
		}
	}
	return &Run{ctx: ctx, src: src, m: m, log: log, st: st, jb: jb}
}

// Copy reads the stream from body into the mount until it ends, as
// streamer.copy describes, with the mount's source_timeout as the read
// deadline.
func (r *Run) Copy(body io.Reader, setDeadline func(time.Time) error, afterFirst func() error) error {
	return r.st.copy(body, setDeadline, r.m.Config().SourceTimeout.Std(), afterFirst)
}

// Finish logs why the stream ended, err being what ended Copy, tells the
// events, and waits for the de-jitter buffer, if any, to play out or
// drop what it holds.
func (r *Run) Finish(err error) {
	logEnd(r.ctx, r.log, r.m, r.st, err)
	if r.jb != nil {
		r.jb.finish()
	}
}

// SetMetadata sets the source's metadata, after the audio it has sent so
// far when the mount has a de-jitter buffer.
func (r *Run) SetMetadata(b *meta.Block) { r.st.sink.SetMetadata(b) }

// Close closes the source, ending its stream cleanly where it stopped.
func (r *Run) Close() { r.src.CloseWithEnd(r.st.end()) }

// copyStats describes a finished source connection.
type copyStats struct {
	bytes int64
	since time.Time
}

// streamer moves a source's stream into its mount's ring. For a format
// it can split, it buffers the stream until it makes whole frames and
// writes only those; otherwise it writes each read as it arrives.
type streamer struct {
	// received counts the bytes read from every source.
	received *atomic.Uint64
	// ctx ends when the source is disconnected; a throttled source's
	// wait ends with it.
	ctx context.Context
	src *mount.Source
	// sink is what the stream is published through: src, or a jitter
	// buffer in front of it.
	sink sink
	// perFrame is set when sink is a jitter buffer: each frame of a
	// format without a tracker is then written on its own.
	perFrame    bool
	log         *slog.Logger
	contentType string
	stats       copyStats
	// events, when set, is told about the source as notify describes,
	// with the mount's path and the source's address.
	events        observe.Emitter
	mount, remote string
	// describe gives the codec key fields of a frame header Key, for
	// formats without a tracker.
	describe func(uint32) string
	// key is the stream's key last given to the source: from a tracker
	// that is a codec.Keyer, or else from the frame headers.
	key string

	// split is nil for a stream passed through as it arrives.
	split *codec.Splitter
	// track, when set, gives each whole unit's role; setup collects the
	// units of the stream's setup data until the audio after them.
	track codec.Tracker
	setup [][]byte
	// setupBytes is the size of setup.
	setupBytes int
	// buf holds the framed stream's bytes not yet written, buf[:filled];
	// bufSize is its size.
	buf     []byte
	bufSize int
	filled  int
	// reportedLost is split.Lost when the last warning was logged, at
	// lastReport.
	reportedLost int64
	lastReport   time.Time

	// meter follows the framed stream's audio against real time, on the
	// monotonic clock since stats.since; it is nil for a stream passed
	// through. driftLimit is the mount's drift_warning_ppm, and
	// drifting is set while the drift is beyond it; lastEstimate is
	// when the drift was last estimated.
	meter        *pace.Meter
	driftLimit   float64
	drifting     bool
	lastEstimate time.Duration
	// allowance is how far ahead of real time the source may send
	// audio; beyond it the source is refused when refuseUnpaced is set
	// and otherwise throttled, which throttled records once it has been.
	allowance     time.Duration
	refuseUnpaced bool
	throttled     bool
	// burstWindow, while not zero, is the time since the start before
	// which audio counts as a connect burst; see Conn.ConnectBurst.
	burstWindow time.Duration
}

// pace applies the mount's unpaced_source policy after a read: when the
// audio received is more than the allowance ahead of real time, it
// returns errUnpaced, or waits until the source is back within it, so
// that the next read comes at real-time pace and TCP slows the sender.
func (st *streamer) pace() error {
	if st.meter == nil {
		return nil
	}
	now := st.now()
	if st.burstWindow > 0 {
		if now < st.burstWindow {
			return nil
		}
		// What the source is ahead by now is the burst it sent on
		// connect; from here on it must keep real-time pace.
		st.allowance += max(0, st.meter.Lead(now))
		st.burstWindow = 0
	}
	wait := st.meter.Lead(now) - st.allowance
	if wait <= 0 {
		return nil
	}
	if st.refuseUnpaced {
		return errUnpaced
	}
	if !st.throttled {
		st.throttled = true
		const msg = "The source sends audio faster than real time, more than unpaced_allowance ahead, so Skywave now reads it at real-time pace."
		speed := math.Round(st.meter.Speed(now)*10) / 10
		st.log.Warn(msg, observe.ID("SW-SOURCE-UNPACED"), "speed", speed, "unpaced_allowance", st.allowance)
		st.notify(observe.EventSourceUnpaced, msg, observe.Field{Name: "speed", Value: strconv.FormatFloat(speed, 'f', -1, 64)})
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-st.ctx.Done():
		return st.ctx.Err()
	case <-timer.C:
		return nil
	}
}

// notify tells st.events, if set, about the source: an event named name
// with the sentence msg and fields after the source's address.
func (st *streamer) notify(name, msg string, fields ...observe.Field) {
	if st.events == nil {
		return
	}
	st.events.Emit(observe.Event{
		Name: name, Mount: st.mount, Message: msg,
		Fields: append([]observe.Field{{Name: "remote", Value: st.remote}}, fields...),
	})
}

// driftWindow is the span of audio the drift is estimated over.
const driftWindow = 5 * time.Minute

// now returns the time on the monotonic clock since the source
// connected.
func (st *streamer) now() time.Duration { return time.Since(st.stats.since) }

// addMedia counts the audio of units just written.
func (st *streamer) addMedia(samples int64, rate int) {
	if st.meter != nil && rate > 0 {
		st.meter.Add(st.now(), samples, rate)
	}
}

// checkDrift estimates the source's drift, at most once a second,
// records the measurement on the source for the administration
// interfaces, and warns when the drift goes beyond the mount's
// drift_warning_ppm, then says when it is back within four fifths of it.
func (st *streamer) checkDrift() {
	if st.meter == nil {
		return
	}
	now := st.now()
	if now-st.lastEstimate < time.Second {
		return
	}
	st.lastEstimate = now
	ppm, jitter, ok := st.meter.Estimate()
	t := mount.Timing{Audio: st.meter.Media(), Speed: st.meter.Speed(now), Burst: st.meter.Burst(), PeakBurst: st.meter.PeakBurst()}
	if ok {
		t.Estimated, t.DriftPPM, t.Jitter = true, ppm, jitter
	}
	st.src.SetTiming(t)
	st.reportDrift(ppm, jitter, ok)
}

// reportDrift logs a drift estimate that crosses the mount's
// drift_warning_ppm, as checkDrift describes; ok is false when there
// is no estimate yet.
func (st *streamer) reportDrift(ppm float64, jitter time.Duration, ok bool) {
	if !ok {
		return
	}
	switch {
	case !st.drifting && math.Abs(ppm) > st.driftLimit:
		st.drifting = true
		direction := "faster"
		if ppm < 0 {
			direction = "slower"
		}
		msg := fmt.Sprintf("The source's clock drifts from real time by more than drift_warning_ppm: it sends audio %s than real time, about %.1f seconds per hour.",
			direction, math.Abs(ppm)*3600/1e6)
		st.log.Warn(msg, observe.ID("SW-SOURCE-DRIFT"), "drift_ppm", math.Round(ppm), "drift_warning_ppm", st.driftLimit, "jitter", jitter.Round(time.Millisecond))
		st.notify(observe.EventSourceDrift, msg,
			observe.Field{Name: "drift_ppm", Value: strconv.FormatFloat(math.Round(ppm), 'f', -1, 64)},
			observe.Field{Name: "jitter", Value: jitter.Round(time.Millisecond).String()})
	case st.drifting && math.Abs(ppm) < st.driftLimit*0.8:
		st.drifting = false
		st.log.Info("The source's clock is back within drift_warning_ppm of real time.", "drift_ppm", math.Round(ppm))
	}
}

// DeadlineGuard sets read deadlines on a connection until its context
// ends; from then on every deadline it sets is in the past, so a pending
// or later read fails at once and a per-read deadline cannot undo the
// stop. mu orders the two writers; it guards no network I/O.
type DeadlineGuard struct {
	mu       sync.Mutex
	stopped  bool
	setRaw   func(time.Time) error
	cancelFn func() bool
}

// NewDeadlineGuard returns a guard that sets deadlines through set
// until ctx ends. Stop releases it.
func NewDeadlineGuard(ctx context.Context, set func(time.Time) error) *DeadlineGuard {
	g := &DeadlineGuard{setRaw: set}
	g.cancelFn = context.AfterFunc(ctx, func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.stopped = true
		_ = g.setRaw(time.Now()) // Best effort: the connection may already be closed.
	})
	return g
}

// Set sets the read deadline to t, or to now once the context has ended.
func (g *DeadlineGuard) Set(t time.Time) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.stopped {
		t = time.Now()
	}
	return g.setRaw(t)
}

// Stop releases the guard's context hook.
func (g *DeadlineGuard) Stop() { g.cancelFn() }

// copy reads from body into the mount until EOF or an error, setting a
// read deadline of timeout before every read. afterFirst, if set, runs
// after the first successful read. When the stream ends, an incomplete
// frame at its end is dropped.
func (st *streamer) copy(body io.Reader, setDeadline func(time.Time) error, timeout time.Duration, afterFirst func() error) error {
	if st.split != nil {
		st.buf = make([]byte, st.bufSize)
	} else {
		st.buf = make([]byte, readSize)
	}
	first := true
	for {
		if err := setDeadline(time.Now().Add(timeout)); err != nil {
			return fmt.Errorf("could not set a read deadline: %w", err)
		}
		n, err := body.Read(st.buf[st.filled:])
		if n > 0 {
			st.stats.bytes += int64(n)
			st.received.Add(uint64(n))
			if perr := st.push(n); perr != nil {
				return perr
			}
			st.checkDrift()
			if perr := st.pace(); perr != nil {
				return perr
			}
			if first && afterFirst != nil {
				first = false
				if err := afterFirst(); err != nil {
					return err
				}
			}
		}
		if err != nil {
			return err
		}
	}
}

// push handles n new bytes read into the buffer after buf[:filled].
func (st *streamer) push(n int) error {
	if st.split == nil {
		// The ring keeps the chunk, so it gets its own exact-size copy;
		// buf is reused for the next read.
		st.sink.WriteMedia(append([]byte(nil), st.buf[:n]...), true, stream.Media{})
		return nil
	}
	st.filled += n
	off := 0
	for {
		skip, frames := st.split.Split(st.buf[off:st.filled])
		off += skip
		if frames > 0 {
			if err := st.write(st.buf[off : off+frames]); err != nil {
				return err
			}
			off += frames
		}
		if skip == 0 && frames == 0 {
			break
		}
	}
	st.filled = copy(st.buf, st.buf[off:st.filled])
	st.reportLost()
	if st.split.Unsynced() >= NoFramesLimit {
		return errNoFrames
	}
	if st.split.Skipped() >= NoAudioLimit {
		return errNoAudio
	}
	return nil
}

// write publishes run, whole frames found by the splitter. Without a
// tracker, the run becomes one chunk of the ring, so every chunk, and
// every listener's first byte, starts a frame. With one, each unit is a
// chunk of its own, marked as a place a listener may start or not.
// Setup units of both kinds are collected into the setup data that new
// listeners receive first; Setup units are also chunks, which listeners
// already connected receive, and SetupOnce units are not.
func (st *streamer) write(run []byte) error {
	if st.track == nil {
		// Frames of one run share the parameters their headers' Key
		// holds, such as the codec version, sample rate and channels,
		// so a stream can continue another only when they match.
		if st.describe != nil {
			st.setKey(st.describe(st.split.Key()))
		}
		samples, rate := st.split.Media()
		if st.perFrame {
			// A de-jitter buffer releases what it is given as a whole,
			// so a burst of frames read at once goes to it frame by
			// frame, to be released at the pace of the audio.
			for i, n := range st.split.Units() {
				st.sink.WriteMedia(append([]byte(nil), run[:n]...), true, stream.Media{Samples: st.split.UnitSamples()[i], Rate: rate})
				run = run[n:]
			}
		} else {
			st.sink.WriteMedia(append([]byte(nil), run...), true, stream.Media{Samples: samples, Rate: rate})
		}
		st.addMedia(samples, rate)
		return nil
	}
	timer, _ := st.track.(codec.Timer)
	for _, n := range st.split.Units() {
		unit := append([]byte(nil), run[:n]...)
		run = run[n:]
		role, err := st.track.Next(unit)
		if err != nil {
			return &streamError{err: err}
		}
		var media stream.Media
		if timer != nil {
			media.Samples, media.Rate = timer.TakeMedia()
			st.addMedia(media.Samples, media.Rate)
		}
		if keyer, ok := st.track.(codec.Keyer); ok {
			st.setKey(keyer.Key())
		}
		if tagger, ok := st.track.(codec.Tagger); ok {
			if tags, ok := tagger.TakeTags(); ok {
				block, err := tagsBlock(tags)
				if err != nil {
					return &streamError{err: err}
				}
				st.sink.SetMetadata(block)
				st.log.Info("The source's stream set the mount's title.", block.LogAttrs()...)
			}
		}
		if role == codec.Setup || role == codec.SetupOnce {
			if st.setupBytes += len(unit); st.setupBytes > MaxSetup {
				return &streamError{err: fmt.Errorf("the stream's setup data before its first audio takes more than %d bytes", MaxSetup)}
			}
		}
		switch role {
		case codec.Setup:
			st.setup = append(st.setup, unit)
			st.sink.WriteMedia(unit, false, media)
			continue
		case codec.SetupOnce:
			// Only new listeners receive it, through the setup data.
			st.setup = append(st.setup, unit)
			continue
		}
		if st.setup != nil {
			st.sink.SetSetup(stream.NewSetup(st.setup...))
			st.setup, st.setupBytes = nil, 0
		}
		st.sink.WriteMedia(unit, role == codec.Join, media)
	}
	return nil
}

// end returns what the stream needs to end cleanly where it stopped, from
// a tracker that is a codec.Ender, or nil.
func (st *streamer) end() []byte {
	if ender, ok := st.track.(codec.Ender); ok {
		return ender.End()
	}
	return nil
}

// setKey gives the source key, when it is set and differs from the last.
func (st *streamer) setKey(key string) {
	if key != "" && key != st.key {
		st.key = key
		st.sink.SetKey(key)
	}
}

// reportTakeover waits until the first data of src, a source that took
// its mount over or connected while its listeners waited for one, has
// been published, and logs whether the mount's
// listeners kept playing. It logs nothing if src closes first.
func reportTakeover(src *mount.Source, log *slog.Logger) {
	<-src.Settled()
	switch src.Outcome() {
	case stream.Continued:
		log.Info("The new source's stream continues the one the mount's listeners were playing, so they stayed connected.")
	case stream.Restarted:
		log.Warn("The new source's stream cannot continue the one the mount's listeners were playing, so they received the end of that stream and were disconnected; new listeners receive the new one.",
			observe.ID("SW-SOURCE-INCOMPATIBLE"), "differences", codec.Describe(src.Mismatches()))
	}
}

// streamError reports a stream that cannot be served, from a tracker.
type streamError struct{ err error }

func (e *streamError) Error() string { return e.err.Error() }
func (e *streamError) Unwrap() error { return e.err }

// reportLost warns when the splitter has lost track of the frames since
// the last warning, at most once per resyncLogInterval.
func (st *streamer) reportLost() {
	lost := st.split.Lost - st.reportedLost
	if lost == 0 || time.Since(st.lastReport) < resyncLogInterval {
		return
	}
	st.log.Warn("The source's stream contained data that was not part of a frame; Skywave dropped it and continued at the next whole frame.",
		observe.ID("SW-SOURCE-RESYNC"), "times", lost, "dropped_bytes", st.split.Garbage)
	st.reportedLost, st.lastReport = st.split.Lost, time.Now()
}

// logEnd logs why a source connection ended and tells st's events.
func logEnd(ctx context.Context, log *slog.Logger, m *mount.Mount, st *streamer, err error) {
	duration := time.Since(st.stats.since).Round(time.Millisecond)
	attrs := []any{"bytes", st.stats.bytes, "duration", duration}
	if st.meter != nil {
		attrs = append(attrs, "audio", st.meter.Media().Round(time.Millisecond), "peak_burst", st.meter.PeakBurst().Round(time.Millisecond))
		if ppm, jitter, ok := st.meter.Estimate(); ok {
			attrs = append(attrs, "drift_ppm", math.Round(ppm), "jitter", jitter.Round(time.Millisecond))
		}
	}
	if st.split != nil && st.split.Garbage > 0 {
		attrs = append(attrs, "dropped_bytes", st.split.Garbage, "lost_sync", st.split.Lost)
	}
	var reason, msg string
	var netErr net.Error
	var stopped *Stopped
	switch {
	case errors.As(err, new(*streamError)):
		reason, msg = "stream_refused", "The source was disconnected because Skywave cannot follow the structure of its stream."
		log.Warn(msg, append([]any{observe.ID("SW-SOURCE-STREAM-REFUSED"), "reason", err.Error()}, attrs...)...)
	case errors.Is(err, errUnpaced):
		now := st.now()
		reason, msg = "unpaced", "The source was disconnected because it sent audio faster than real time, more than unpaced_allowance ahead, and the mount's unpaced_source is refuse."
		log.Warn(msg, append([]any{observe.ID("SW-SOURCE-UNPACED"), "speed", math.Round(st.meter.Speed(now)*10) / 10, "unpaced_allowance", st.allowance}, attrs...)...)
	case errors.Is(err, errNoFrames):
		reason, msg = "no_frames", "The source was disconnected because it sent no whole frames of its declared format."
		log.Warn(msg, append([]any{observe.ID("SW-SOURCE-NO-FRAMES"), "content_type", st.contentType, "limit", NoFramesLimit}, attrs...)...)
	case errors.Is(err, errNoAudio):
		reason, msg = "no_frames", "The source was disconnected because it sent only data that is not audio, such as tags or metadata blocks, and no whole frames of its declared format."
		log.Warn(msg, append([]any{observe.ID("SW-SOURCE-NO-FRAMES"), "content_type", st.contentType, "skipped_limit", NoAudioLimit}, attrs...)...)
	case err == nil || errors.Is(err, io.EOF):
		reason, msg = "ended", "The source ended its stream."
		log.Info(msg, attrs...)
	case errors.Is(context.Cause(ctx), mount.ErrReplaced):
		reason, msg = "replaced", "The source was disconnected because another source took over the mount."
		log.Info(msg, attrs...)
	case errors.As(context.Cause(ctx), &stopped):
		reason, msg = stopped.Reason, stopped.Message
		log.Info(msg, attrs...)
	case errors.Is(context.Cause(ctx), mount.ErrKilled):
		reason, msg = "killed", "The source was disconnected by an administrator."
		log.Info(msg, attrs...)
	case ctx.Err() != nil:
		reason, msg = "shutdown", "The source was disconnected because Skywave is shutting down."
		log.Info(msg, attrs...)
	case errors.Is(err, os.ErrDeadlineExceeded) || errors.As(err, &netErr) && netErr.Timeout():
		reason, msg = "timeout", "The source sent no data within source_timeout and was disconnected."
		log.Warn(msg, append([]any{observe.ID("SW-SOURCE-TIMEOUT"), "timeout", m.Config().SourceTimeout.Std()}, attrs...)...)
	default:
		reason, msg = "connection_lost", "The connection to the source was lost."
		log.Warn(msg, append([]any{observe.ID("SW-SOURCE-CONNECTION-LOST"), "error", err}, attrs...)...)
	}
	st.notify(observe.EventSourceEnded, msg,
		observe.Field{Name: "reason", Value: reason}, observe.Field{Name: "bytes", Value: strconv.FormatInt(st.stats.bytes, 10)},
		observe.Field{Name: "duration", Value: duration.String()})
}

// tagsBlock returns the metadata tags give: the song, "Artist - Title",
// and the fields artist, title, album, year, from the four digits that
// start the date, genre, isrc and label. Its names are fixed and valid,
// so it fails only if meta's limits change below seven fields.
func tagsBlock(tags codec.Tags) (*meta.Block, error) {
	var f meta.Fields
	year := ""
	if len(tags.Date) >= 4 && strings.Trim(tags.Date[:4], "0123456789") == "" {
		year = tags.Date[:4]
	}
	for _, kv := range [...][2]string{
		{meta.FieldArtist, tags.Artist}, {meta.FieldTitle, tags.Title}, {"album", tags.Album},
		{"year", year}, {"genre", tags.Genre}, {"isrc", tags.ISRC}, {"label", tags.Label},
	} {
		if kv[1] == "" {
			continue
		}
		if err := f.Set(kv[0], kv[1]); err != nil {
			return nil, fmt.Errorf("the stream's tags could not be kept: %w", err)
		}
	}
	song, _ := tags.Song() // Empty when neither artist nor title is given.
	return meta.NewEntry(song, &f), nil
}
