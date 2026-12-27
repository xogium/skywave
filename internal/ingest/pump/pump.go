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
	"net"
	"sync/atomic"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/formats"
	"github.com/xogium/skywave/internal/codec/mp3"
	"github.com/xogium/skywave/internal/codec/ogg"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/ingest/pace"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/netx"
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
	// NoJoinLimit is the most a stream may send before its first chunk
	// a listener can start at: until then the mount holds all of it,
	// since it cannot publish a stream nobody can join. It leaves room
	// for the largest setup data, MaxSetup, and several seconds of
	// audio at any bitrate, while an Ogg stream that never starts a
	// packet, or whose other logical stream never ends its headers, is
	// disconnected instead of growing in memory without end.
	NoJoinLimit = 1 << 20
	// resyncLogInterval is the least time between two warnings about a
	// source's stream losing its frames.
	resyncLogInterval = time.Minute
)

// batchInterval is how often a source's connection is read. An encoder
// sends most frames on their own, 40 or so a second, and waking up for each
// of them, on every mount, costs several times what handling them does.
const batchInterval = 100 * time.Millisecond

// minBatchTimeout is the shortest source_timeout with which a source is
// read in batches, so that waiting for the next batch is never taken for a
// source that sends nothing.
const minBatchTimeout = time.Second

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
	// beat is when the sources that ReadInBatches applies to are read,
	// all of them together.
	beat *netx.Beat
}

// New returns a Pump that counts sources and their bytes in counters and
// tells events when a source connects, ends, drifts or is throttled.
func New(counters *observe.Counters, events observe.Emitter) *Pump {
	return &Pump{counters: counters, events: events, beat: netx.NewBeat(batchInterval)}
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
	// Login, when set, is how the source logged in.
	Login *auth.SourceLogin
	// Log is the connection's logger, which already names the mount and
	// the source's address.
	Log *slog.Logger
	// Info is what the source declares about its stream, such as the
	// station's name, from its headers.
	Info meta.StreamInfo
	// Attrs are added first to the log line saying the source
	// connected, such as the request method.
	Attrs []any
	// Link, when set, describes the source's SRT link, for the
	// administration interfaces and the log line saying the stream
	// ended.
	Link func() mount.Link
	// ConnectBurst, when set, is how long after the start the audio
	// that arrives counts as a burst sent on connect, which servers send
	// to relays: up to maxConnectBurst of it is added to the mount's
	// unpaced_allowance for this connection instead of being throttled
	// or refused.
	ConnectBurst time.Duration
}

// maxConnectBurst is the most audio a connect burst adds to a source's
// unpaced_allowance, far more than servers send new listeners, so that
// an upstream cannot send hours ahead in its first seconds and stay
// that far ahead.
const maxConnectBurst = time.Minute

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
	// beat is the Pump's.
	beat *netx.Beat
	// reported is closed once the takeover report, if any, is logged.
	reported chan struct{}
}

// Start logs that c's source connected, tells the events, and prepares
// its stream. ctx ends when the source is to be disconnected: at
// shutdown, when another source takes the mount over, or when an
// administrator disconnects it. The caller must call Close once the
// stream is over, and Finish before it when the stream was read.
func (p *Pump) Start(ctx context.Context, c Conn) *Run {
	src, log, contentType := c.Source, c.Log, c.ContentType
	src.Identify(c.Remote, c.UserAgent)
	if c.Login != nil {
		src.LoggedIn(*c.Login)
	}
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
		m.CheckFiles(contentType, log)
	}
	st := &streamer{
		ctx: ctx, src: src, log: log, received: &p.counters.SourceReceivedBytes, contentType: contentType, describe: format.Describe, stats: copyStats{since: time.Now()},
		events: p.events, mount: m.Path(), remote: c.Remote, sink: direct{src, log}, link: c.Link,
	}
	if c.Link != nil {
		src.SetLink(c.Link)
	}
	st.notify(observe.EventSourceConnected, msg,
		observe.Field{Name: "user_agent", Value: c.UserAgent}, observe.Field{Name: "content_type", Value: contentType},
		observe.Field{Name: "format", Value: formatName})
	reported := make(chan struct{})
	if src.ReplacedAnother() || src.Resumed() {
		// It returns once the source's Feed is published or closed, and
		// Close, which the caller always calls, closes it and waits.
		go func() {
			defer close(reported)
			reportTakeover(src, log)
		}()
	} else {
		close(reported)
	}
	if framed {
		parse := format.Parse
		if format.New != nil {
			parse, st.track = format.New()
		}
		st.split = codec.NewSplitter(parse)
		if format.Name == "mpeg" {
			st.seam = new(mp3.Seam)
		}
		st.bufSize = max(frameBufferSize, codec.ConfirmFrames*format.MaxUnit+readSize)
		st.meter = pace.New(driftWindow)
		st.driftLimit = float64(m.Config().DriftWarningPPM)
		st.allowance = m.Config().UnpacedAllowance.Std()
		st.refuseUnpaced = m.Config().UnpacedSource == config.UnpacedRefuse
		st.burstWindow = c.ConnectBurst
		st.silent = format.Silent
		st.silenceLimit = m.Config().SilenceWarning.Std()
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
	return &Run{ctx: ctx, src: src, m: m, log: log, st: st, jb: jb, beat: p.beat, reported: reported}
}

// ReadInBatches makes Copy, whose body must come from c, take what has
// arrived every batchInterval, at the same moments as the Pump's other
// sources. Call stop on the same goroutine once Copy has returned. It does
// nothing on a mount with a de-jitter buffer, which follows the moments
// frames arrive at, or with a source_timeout shorter than minBatchTimeout.
func (r *Run) ReadInBatches(c net.Conn) (stop func()) {
	if r.jb != nil || r.m.Config().SourceTimeout.Std() < minBatchTimeout {
		return func() {}
	}
	return netx.ReadInBatches(c, r.beat)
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

// Close closes the source, ending its stream cleanly where it stopped,
// and waits for the takeover report, so that no line of the source's is
// logged after its handler returned.
func (r *Run) Close() {
	r.src.CloseWithEnd(r.st.end())
	<-r.reported
}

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
	// link, when set, describes the source's SRT link.
	link func() mount.Link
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
	// seam makes the first frames of an MP3 stream that begins partway, as
	// a relay's does, safe to play after what the mount's listeners
	// received before, or is nil once they are, and for other formats.
	seam *mp3.Seam
	// joined is set once the stream has written a chunk a listener can
	// start at; until then, unjoined counts the bytes written.
	joined   bool
	unjoined int
	// another is set from the setup data of another stream on the same
	// connection until that stream's first audio.
	another bool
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
	// guard measures how far ahead of real time the source is without
	// its clock's drift, and allowance is how far it may be; beyond it the source is refused when refuseUnpaced is set
	// and otherwise throttled, which throttled records once it has been.
	guard         pace.Guard
	allowance     time.Duration
	refuseUnpaced bool
	throttled     bool
	// burstWindow, while not zero, is the time since the start before
	// which audio counts as a connect burst; see Conn.ConnectBurst.
	burstWindow time.Duration

	// silent, when set, tells a frame of digital silence, for formats
	// without a tracker. silence is the run of silent audio up to the
	// latest frame, silenceLimit the mount's silence_warning, and
	// silenceWarned is set once the run has been warned about.
	silent        func(frame []byte) bool
	silence       time.Duration
	silenceLimit  time.Duration
	silenceWarned bool
}

// driftWindow is the span of audio the drift is estimated over.
const driftWindow = 5 * time.Minute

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
		if st.silent != nil {
			frames := run
			for i, n := range st.split.Units() {
				st.addSilence(st.silent(frames[:n]), st.split.UnitSamples()[i], rate)
				frames = frames[n:]
			}
		}
		if st.perFrame {
			// A de-jitter buffer releases what it is given as a whole,
			// so a burst of frames read at once goes to it frame by
			// frame, to be released at the pace of the audio.
			for i, n := range st.split.Units() {
				st.sink.WriteMedia(st.own(run[:n]), true, stream.Media{Samples: st.split.UnitSamples()[i], Rate: rate})
				run = run[n:]
			}
		} else {
			st.sink.WriteMedia(st.own(run), true, stream.Media{Samples: samples, Rate: rate})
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
			if silencer, ok := st.track.(codec.Silencer); ok {
				st.addSilence(silencer.Silent(), media.Samples, media.Rate)
			}
		}
		if role == codec.SetupOnce && st.joined {
			// A stream carries it once, at its start, so what follows is
			// another stream.
			st.another = true
		}
		if keyer, ok := st.track.(codec.Keyer); ok {
			if st.another && role == codec.Join {
				st.another = false
				st.key = keyer.Key()
				st.sink.StartStream(st.key)
				st.checkFiles()
			}
			st.setKey(keyer.Key())
		}
		if tagger, ok := st.track.(codec.Tagger); ok {
			if tags, ok := tagger.TakeTags(); ok {
				block, err := meta.FromTags(tags)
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
		if role != codec.SetupOnce {
			if err := st.countJoin(len(unit), role == codec.Join); err != nil {
				return err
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

// own returns a copy of frames for the ring to keep, safe to play after
// another stream.
func (st *streamer) own(frames []byte) []byte {
	frames = append([]byte(nil), frames...)
	if st.seam != nil {
		frames = st.seam.Apply(frames)
		if st.seam.Done() {
			st.seam = nil
		}
	}
	return frames
}

// countJoin counts n bytes of a unit about to be written, a chunk a
// listener can start at when join is set, and refuses the stream once
// NoJoinLimit bytes came before the first such chunk.
func (st *streamer) countJoin(n int, join bool) error {
	if st.joined {
		return nil
	}
	if join {
		st.joined = true
		return nil
	}
	if st.unjoined += n; st.unjoined > NoJoinLimit {
		return &streamError{err: fmt.Errorf("the stream sent more than %d bytes without a point where a listener could start playing it", NoJoinLimit)}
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
		st.checkFiles()
	}
}

// checkFiles warns of the mount's files that cannot follow or continue a
// stream whose key is st.key.
func (st *streamer) checkFiles() {
	if st.src != nil {
		st.src.Mount().CheckFiles(st.key, st.log)
	}
}
