// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package httpstream

import (
	"bytes"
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
	roll := l.mount.Postroll(l.reader)
	if l.format == "ogg" {
		// Nothing when the stream's source ended the link itself.
		if page := l.endLink(); page != nil {
			if roll != nil {
				if last := l.lastPage(life); last != nil {
					page = last
				}
			}
			l.vec = append(l.vec, page)
		}
	}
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

// endLink returns the page that ends the Ogg link the listener was sent,
// or nil when the link has ended.
func (l *listener) endLink() []byte {
	key, _ := l.reader.Key()
	return ogg.EndAfter(l.last, key)
}

// lastPageWait is how long the next page of an Ogg stream is waited for,
// to end its link with.
const lastPageWait = time.Second

// lastPage returns the stream's next page, marked as its link's last, so
// that the link ends with audio, as ogg.SetEOS describes. It returns nil
// when no page of the link comes soon, as when the stream has ended.
func (l *listener) lastPage(life context.Context) []byte {
	if l.roll != nil {
		return nil // The link is the pre-roll's.
	}
	timer := time.NewTimer(lastPageWait)
	defer timer.Stop()
	for {
		wait := l.reader.Wait()
		c, ok, err := l.reader.Next()
		switch {
		case err != nil || c.Boundary:
			return nil
		case ok:
			if last, next := ogg.Serials(l.last), ogg.Serials(c.Data); len(next) != 1 || len(last) == 0 || next[0] != last[len(last)-1] {
				return nil
			}
			page := bytes.Clone(c.Data)
			ogg.SetEOS(page)
			return page
		}
		select {
		case <-wait:
		case <-timer.C:
			return nil
		case <-life.Done():
			return nil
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
