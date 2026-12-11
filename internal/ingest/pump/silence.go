// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package pump

import (
	"fmt"
	"time"

	"github.com/xogium/skywave/internal/observe"
)

// addSilence counts samples at rate Hz, a unit's audio, into the run of
// digital silence when silent is set and ends the run otherwise. When
// the run reaches the mount's silence_warning it warns once, and when
// audio that is not silent follows a warned run it says so. A unit with
// no audio changes nothing, so that pages without packets or setup data
// neither extend nor end a run.
func (st *streamer) addSilence(silent bool, samples int64, rate int) {
	if samples <= 0 || rate <= 0 {
		return
	}
	if !silent {
		if st.silenceWarned {
			msg := fmt.Sprintf("The source's audio is no longer silent, after %s of digital silence.", st.silence.Round(time.Second))
			st.log.Info(msg, "silence", st.silence.Round(time.Millisecond))
			st.notify(observe.EventSourceAudible, msg, observe.Field{Name: "silence", Value: st.silence.Round(time.Millisecond).String()})
		}
		st.silence, st.silenceWarned = 0, false
		return
	}
	st.silence += time.Duration(samples) * time.Second / time.Duration(rate)
	if st.silenceLimit > 0 && !st.silenceWarned && st.silence >= st.silenceLimit {
		st.silenceWarned = true
		const msg = "The source has sent nothing but digital silence for longer than silence_warning; the program feeding its encoder may have stopped playing."
		st.log.Warn(msg, observe.ID("SW-SOURCE-SILENCE"), "silence", st.silence.Round(time.Millisecond), "silence_warning", st.silenceLimit)
		st.notify(observe.EventSourceSilent, msg, observe.Field{Name: "silence", Value: st.silence.Round(time.Millisecond).String()})
	}
}
