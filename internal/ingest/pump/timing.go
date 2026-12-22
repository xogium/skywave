// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package pump

import (
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/observe"
)

// pace applies the mount's unpaced_source policy after a read: when the
// audio received is more than the allowance ahead of real time, leaving
// out what a drifting clock gains, it returns errUnpaced, or waits until the source is back within it, so
// that the next read comes at real-time pace and TCP slows the sender.
func (st *streamer) pace() error {
	if st.meter == nil {
		return nil
	}
	now := st.now()
	ahead := st.guard.Ahead(st.meter.Lead(now), now)
	if st.burstWindow > 0 {
		if now < st.burstWindow {
			return nil
		}
		// What the source is ahead by now is the burst it sent on
		// connect, up to maxConnectBurst; from here on it must keep
		// real-time pace.
		st.allowance += min(max(0, ahead), maxConnectBurst)
		st.burstWindow = 0
	}
	wait := ahead - st.allowance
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
	t.Silence = st.silence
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
