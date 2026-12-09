// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package icecast accepts sources that stream to a mount with HTTP PUT or
// with the older SOURCE method, authenticated with HTTP Basic auth.
package icecast

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xogium/skywave/internal/auth"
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
	// responseTimeout bounds writing the response that accepts a source.
	responseTimeout = 10 * time.Second
	// defaultContentType is used when a source declares none.
	defaultContentType = "application/octet-stream"
	// frameBufferSize holds a framed source's bytes until they make
	// whole frames: enough for several of the largest frames, the most a
	// splitter keeps while it confirms a sync word.
	frameBufferSize = 64 << 10
	// noFramesLimit is how much data a framed source may send without a
	// whole frame before it is disconnected.
	noFramesLimit = 64 << 10
	// noAudioLimit is how much data dropped on purpose, such as ID3v2
	// tags or FLAC metadata blocks other than STREAMINFO, a framed source
	// may send without a whole frame before it is disconnected: enough
	// for a tag that carries cover art, but not so much that a source
	// sending no audio keeps its mount without end.
	noAudioLimit = 16 << 20
	// maxSetup is the most setup data, such as FLAC's marker and
	// STREAMINFO or Ogg's header pages, a stream may send before its
	// first audio: every listener that joins receives it first. It is
	// the limit Ogg links already have.
	maxSetup = ogg.MaxSetup
	// resyncLogInterval is the least time between two warnings about a
	// source's stream losing its frames.
	resyncLogInterval = time.Minute
)

// errNoFrames reports a framed source that sent noFramesLimit bytes
// without a whole frame.
var errNoFrames = errors.New("the source sent no whole frames of its declared format")

// errNoAudio reports a framed source that sent noAudioLimit bytes of
// units that are dropped, such as tags, without a whole frame.
var errNoAudio = errors.New("the source sent only data that is not audio, such as tags")

// errUnpaced ends a source that sent audio too far ahead of real time on
// a mount whose unpaced_source is refuse.
var errUnpaced = errors.New("the source sent audio too far ahead of real time")

// Handler accepts sources for mounts.
type Handler struct {
	verifier *auth.Verifier
	counters *observe.Counters
	events   observe.Emitter
	log      *slog.Logger
}

// NewHandler returns a Handler that checks passwords with verifier,
// counts sources and their bytes in counters, and tells events when a
// source connects, ends, drifts or is throttled.
func NewHandler(verifier *auth.Verifier, counters *observe.Counters, events observe.Emitter, log *slog.Logger) *Handler {
	return &Handler{verifier: verifier, counters: counters, events: events, log: log}
}

// IsSourceMethod reports whether method is one sources use to stream.
func IsSourceMethod(method string) bool {
	return method == http.MethodPut || method == "SOURCE"
}

// Serve handles a PUT or SOURCE request for m: it authenticates the
// source, attaches it to the mount, creating the mount if m is one made
// on the fly, and copies the stream into the
// mount's ring until the source ends, falls silent for longer than the
// mount's source_timeout, another source takes the mount over, or life
// ends. life is the server's lifetime
// context: the request's own context cannot serve, because net/http
// cancels it when a connection is taken over.
func (h *Handler) Serve(life context.Context, w http.ResponseWriter, r *http.Request, m *mount.Mount) {
	log := h.log.With("mount", m.Path(), "remote", r.RemoteAddr)
	// The request's context, not life, bounds the check: it ends when the
	// source disconnects while waiting, and the connection is not taken
	// over until the check has passed.
	out := h.verifier.Authenticate(r.Context(), auth.Check{ //nolint:contextcheck // See above.
		Request: r, Client: auth.ClientAddr(r), Mount: m.Path(), User: m.Config().SourceUser, Hash: m.SourceHash(),
		Log: log, Subject: "A source", ID: observe.NewMessageID("SW-SOURCE-AUTH-FAILED"),
	})
	switch {
	case out.RetryAfter > 0:
		// Logged once per backoff by Authenticate, not per request.
		w.Header().Set("Retry-After", strconv.Itoa(out.RetryAfterSeconds()))
		http.Error(w, auth.BackedOffReply(out.RetryAfterSeconds()), http.StatusTooManyRequests)
		return
	case !out.Accepted:
		w.Header().Set("WWW-Authenticate", `Basic realm="Skywave", charset="UTF-8"`)
		http.Error(w, "The user name or password is wrong.", http.StatusUnauthorized)
		return
	}
	contentType := r.Header.Get("Content-Type")
	if contentType == "" {
		contentType = defaultContentType
	}
	if !formats.Streamable(contentType) {
		log.Warn("A source was refused because its Content-Type is not an audio, video or Ogg type that listeners may receive.",
			observe.ID("SW-SOURCE-TYPE-REFUSED"), "content_type", contentType)
		http.Error(w, "Skywave streams only audio, video, Ogg and application/octet-stream content types.", http.StatusUnsupportedMediaType)
		return
	}
	// ctx ends at shutdown and when another source takes the mount over.
	ctx, stop := context.WithCancelCause(life)
	defer stop(nil)
	src, err := m.Attach(contentType, stop)
	if errors.Is(err, mount.ErrBusy) {
		log.Warn("A source was refused because the mount already has a source and its on_source_conflict is reject.", observe.ID("SW-SOURCE-BUSY"))
		http.Error(w, "This mount already has a source.", http.StatusForbidden)
		return
	}
	if errors.Is(err, mount.ErrTooManyMounts) {
		log.Warn("A source was refused because creating its mount would exceed server.max_mounts.", observe.ID("SW-MOUNT-LIMIT"))
		http.Error(w, "The server cannot create more mounts.", http.StatusServiceUnavailable)
		return
	}
	if err != nil {
		log.Error("A source could not be attached to its mount.", observe.ID("SW-SOURCE-ATTACH-FAILED"), "error", err)
		http.Error(w, "The source could not be attached.", http.StatusInternalServerError)
		return
	}
	src.Identify(r.RemoteAddr, r.UserAgent())
	h.counters.SourceConnections.Add(1)
	var st *streamer
	defer func() {
		var end []byte
		if st != nil {
			end = st.end()
		}
		src.CloseWithEnd(end)
	}()
	// Another source may have created the same mount in the meantime.
	m = src.Mount()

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
	log.Info(msg, "method", r.Method, "content_type", contentType, "format", formatName, "user_agent", r.UserAgent())
	if !framed {
		log.Warn("Skywave cannot split the source's format into frames, so it passes the stream through as it arrives; listeners may start mid-frame.",
			observe.ID("SW-SOURCE-PASSTHROUGH"), "content_type", contentType)
	}
	st = &streamer{
		ctx: ctx, src: src, log: log, received: &h.counters.SourceReceivedBytes, contentType: contentType, describe: format.Describe, stats: copyStats{since: time.Now()},
		events: h.events, mount: m.Path(), remote: r.RemoteAddr, sink: src,
	}
	st.notify(observe.EventSourceConnected, msg,
		observe.Field{Name: "user_agent", Value: r.UserAgent()}, observe.Field{Name: "content_type", Value: contentType},
		observe.Field{Name: "format", Value: formatName})
	if src.ReplacedAnother() || src.Resumed() {
		// It returns once the source's Feed is published or closed, and
		// the deferred close above always closes it.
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
	var copyErr error
	// HTTP/2 frames every request body, so only an HTTP/1 request can
	// carry a stream without a declared length.
	if r.ProtoMajor < 2 && (r.Method == "SOURCE" || !declaresBody(r)) {
		copyErr = h.serveRaw(ctx, w, r, m, st)
	} else {
		copyErr = h.servePut(ctx, w, r, m, st)
	}
	h.logEnd(ctx, log, m, st, copyErr)
	if jb != nil {
		jb.finish()
	}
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

// servePut streams the body of a PUT request. The 200 response is sent
// while the body is still arriving, so full-duplex mode is enabled. A
// source that asked for 100 Continue gets it from net/http on the first
// read, before the 200; any other source gets the 200 first.
func (h *Handler) servePut(ctx context.Context, w http.ResponseWriter, r *http.Request, m *mount.Mount, st *streamer) error {
	rc := http.NewResponseController(w)
	if err := rc.EnableFullDuplex(); err != nil {
		return fmt.Errorf("could not stream the response alongside the request body: %w", err)
	}
	accept := func() error {
		if err := rc.SetWriteDeadline(time.Now().Add(responseTimeout)); err != nil {
			return fmt.Errorf("could not set a write deadline: %w", err)
		}
		// The body is the stream, read to its end; the connection's
		// fate does not need settling in advance.
		w.Header().Del("Connection")
		w.WriteHeader(http.StatusOK)
		if err := rc.Flush(); err != nil {
			return fmt.Errorf("could not send the response accepting the source: %w", err)
		}
		return nil
	}
	expectContinue := strings.EqualFold(r.Header.Get("Expect"), "100-continue")
	if !expectContinue {
		if err := accept(); err != nil {
			return err
		}
	}
	guard := newDeadlineGuard(ctx, rc.SetReadDeadline)
	defer guard.stop()
	return st.copy(r.Body, guard.set, m.Config().SourceTimeout.Std(), func() error {
		if expectContinue {
			expectContinue = false
			return accept()
		}
		return nil
	})
}

// declaresBody reports whether a PUT request framed its body with a
// Content-Length or Transfer-Encoding header. Sources such as ffmpeg send
// PUT with neither and stream until they close the connection.
func declaresBody(r *http.Request) bool {
	return len(r.TransferEncoding) > 0 || r.Header.Get("Content-Length") != ""
}

// serveRaw streams a request whose body has no declared length: a SOURCE
// request, or a PUT without Content-Length or Transfer-Encoding. net/http
// treats such a request as having no body, so the connection is taken over
// once the head has been read, and the stream is read from it directly. A
// source that asked for 100 Continue gets it just before the 200.
func (h *Handler) serveRaw(ctx context.Context, w http.ResponseWriter, r *http.Request, m *mount.Mount, st *streamer) error {
	conn, brw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return fmt.Errorf("could not take over the connection: %w", err)
	}
	defer conn.Close() //nolint:errcheck // The stream has ended; nothing is left to send.
	if err := conn.SetWriteDeadline(time.Now().Add(responseTimeout)); err != nil {
		return fmt.Errorf("could not set a write deadline: %w", err)
	}
	head := r.Proto + " 200 OK\r\n\r\n"
	if strings.EqualFold(r.Header.Get("Expect"), "100-continue") {
		head = r.Proto + " 100 Continue\r\n\r\n" + head
	}
	if _, err := io.WriteString(conn, head); err != nil {
		return fmt.Errorf("could not send the response accepting the source: %w", err)
	}
	guard := newDeadlineGuard(ctx, conn.SetReadDeadline)
	defer guard.stop()
	return st.copy(brw.Reader, guard.set, m.Config().SourceTimeout.Std(), nil)
}

// deadlineGuard sets read deadlines on a connection until its context
// ends; from then on every deadline it sets is in the past, so a pending
// or later read fails at once and a per-read deadline cannot undo the
// stop. mu orders the two writers; it guards no network I/O.
type deadlineGuard struct {
	mu       sync.Mutex
	stopped  bool
	setRaw   func(time.Time) error
	cancelFn func() bool
}

func newDeadlineGuard(ctx context.Context, set func(time.Time) error) *deadlineGuard {
	g := &deadlineGuard{setRaw: set}
	g.cancelFn = context.AfterFunc(ctx, func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.stopped = true
		_ = g.setRaw(time.Now()) // Best effort: the connection may already be closed.
	})
	return g
}

// set sets the read deadline to t, or to now once the context has ended.
func (g *deadlineGuard) set(t time.Time) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.stopped {
		t = time.Now()
	}
	return g.setRaw(t)
}

// stop releases the guard's context hook.
func (g *deadlineGuard) stop() { g.cancelFn() }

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
	if st.split.Unsynced() >= noFramesLimit {
		return errNoFrames
	}
	if st.split.Skipped() >= noAudioLimit {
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
			if st.setupBytes += len(unit); st.setupBytes > maxSetup {
				return &streamError{err: fmt.Errorf("the stream's setup data before its first audio takes more than %d bytes", maxSetup)}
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
func (h *Handler) logEnd(ctx context.Context, log *slog.Logger, m *mount.Mount, st *streamer, err error) {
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
		log.Warn(msg, append([]any{observe.ID("SW-SOURCE-NO-FRAMES"), "content_type", st.contentType, "limit", noFramesLimit}, attrs...)...)
	case errors.Is(err, errNoAudio):
		reason, msg = "no_frames", "The source was disconnected because it sent only data that is not audio, such as tags or metadata blocks, and no whole frames of its declared format."
		log.Warn(msg, append([]any{observe.ID("SW-SOURCE-NO-FRAMES"), "content_type", st.contentType, "skipped_limit", noAudioLimit}, attrs...)...)
	case err == nil || errors.Is(err, io.EOF):
		reason, msg = "ended", "The source ended its stream."
		log.Info(msg, attrs...)
	case errors.Is(context.Cause(ctx), mount.ErrReplaced):
		reason, msg = "replaced", "The source was disconnected because another source took over the mount."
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
