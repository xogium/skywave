// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package pump

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"math"
	"net"
	"os"
	"strconv"
	"time"

	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/stream"
)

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

// startStream makes what src writes from now on another stream, whose key
// is key, and logs whether the mount's listeners kept playing.
func startStream(src *mount.Source, key string, log *slog.Logger) {
	differ := src.StartStream(key)
	if len(differ) == 0 {
		log.Info("The source began another stream on the same connection.")
		return
	}
	log.Warn("The source began another stream on the same connection, which cannot continue the one the mount's listeners were playing, so they received the end of that stream and were disconnected; new listeners receive the new one.",
		observe.ID("SW-SOURCE-NEW-STREAM"), "differences", codec.Describe(differ))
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
	if st.silenceWarned {
		attrs = append(attrs, "silence", st.silence.Round(time.Millisecond))
	}
	if st.split != nil && st.split.Garbage > 0 {
		attrs = append(attrs, "dropped_bytes", st.split.Garbage, "lost_sync", st.split.Lost)
	}
	if st.link != nil {
		l := st.link()
		attrs = append(attrs, "srt_rtt", l.RTT.Round(100*time.Microsecond), "srt_latency", l.Latency, "srt_packets", l.Received,
			"srt_lost", l.Lost, "srt_retransmitted", l.Retransmitted, "srt_dropped", l.Dropped)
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
