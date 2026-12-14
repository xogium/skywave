// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package httpstream

import (
	"context"
	"time"

	"github.com/xogium/skywave/internal/codec/ogg"
)

// postrollLead is how far ahead of real time a postroll_file is sent, so
// that a player whose buffer ran out while the mount waited for its source
// to come back fills it again.
const postrollLead = 2 * time.Second

// playPostroll ends what the listener was sent and plays the mount's
// postroll_file after it, when there is one that the stream allows. It is
// sent as fast as it plays, so that the listener stays connected, and
// counted, for as long as it listens.
func (l *listener) playPostroll(life context.Context) error {
	if l.last == nil {
		return nil // Its decoder has received nothing the file could follow.
	}
	if l.format == "ogg" {
		// Nothing when the stream's source ended the link itself.
		if page := ogg.EndAfter(l.last); page != nil {
			l.vec = append(l.vec, page)
		}
	}
	roll := l.mount.Postroll(l.reader)
	if roll == nil {
		return l.sendRoll()
	}
	l.postroll = roll.File.Name
	if l.icy != nil && roll.Metadata != nil {
		l.icy.title = roll.Metadata
	}
	start := time.Now()
	timer := time.NewTimer(0)
	defer timer.Stop()
	units := roll.File.Units
	for next := 0; ; {
		due := time.Since(start) + postrollLead
		for total := 0; next < len(units) && units[next].Start <= due && total < maxWrite; next++ {
			l.vec = append(l.vec, units[next].Data)
			total += len(units[next].Data)
		}
		if err := l.sendRoll(); err != nil || next == len(units) {
			return err
		}
		timer.Reset(units[next].Start - postrollLead - time.Since(start))
		select {
		case <-timer.C:
		case <-life.Done():
			return life.Err()
		}
	}
}

// sendRoll writes vec, which holds stream data alone, with its metadata
// blocks.
func (l *listener) sendRoll() error {
	if len(l.vec) == 0 {
		return nil
	}
	if l.icy != nil {
		l.spare = l.icy.splice(l.spare[:0], l.vec)
		l.swap()
	}
	return l.write()
}
