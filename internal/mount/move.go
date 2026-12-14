// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package mount

import (
	"fmt"
	"slices"

	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/formats"
	"github.com/xogium/skywave/internal/codec/ogg"
	"github.com/xogium/skywave/internal/mount/fallback"
)

// recentChunks is how many of a stream's newest chunks are compared for
// Ogg serial numbers before a move.
const recentChunks = 16

// MoveError says why listeners cannot be moved between two mounts.
type MoveError struct {
	// Reason is a sentence saying why.
	Reason string
	// Conflict is set when the mounts' current streams are the reason,
	// which may change, and clear when the request itself is wrong, as
	// with a move of a mount to itself.
	Conflict bool
}

func (e *MoveError) Error() string { return e.Reason }

// MoveResult says what a move did.
type MoveResult struct {
	// Moved is how many listeners were moved; Stayed, how many stayed
	// because the destination reached its max_listeners; StayedHLS, how
	// many stayed because they cannot switch streams, as HLS sessions,
	// whose playlists name their mount, cannot.
	Moved, Stayed, StayedHLS int
}

// MoveListeners moves the mount's listeners to dest, in the order they
// connected, until dest reaches its max_listeners; the rest stay, as do
// listeners that StayOnMount marked. Each
// moved listener belongs to dest at once and switches its stream to
// dest's between two chunks, once it has finished the write it is
// making, when its Moved channel fires.
//
// A move needs both mounts to be playing streams that can continue each
// other, by the rules fallback switches follow: the same parameters,
// and for Ogg a single logical stream of Opus or FLAC. Two Ogg streams
// whose newest pages share a serial number cannot be chained, and are
// refused too. A refused move moves nobody and returns a *MoveError.
func (m *Mount) MoveListeners(dest *Mount) (MoveResult, error) {
	if dest == m {
		return MoveResult{}, &MoveError{Reason: fmt.Sprintf("The listeners of %s cannot be moved to the same mount.", m.Path())}
	}
	key, err := m.canMoveTo(dest)
	if err != nil {
		return MoveResult{}, err
	}
	var res MoveResult
	for _, l := range m.listeners.all() {
		l.mu.Lock()
		switch {
		case l.mount != m:
			// Left or moved meanwhile.
		case l.stays:
			res.StayedHLS++
		case !dest.listeners.reserve(dest.Config().MaxListeners):
			res.Stayed++
		default:
			m.listeners.remove(l)
			dest.listeners.insert(l)
			if l.target == nil {
				l.targetKey = key // Otherwise it still receives the stream before.
			}
			l.mount, l.target = dest, dest
			select {
			case l.moved <- struct{}{}:
			default: // Already signaled; TakeMove returns the newest target.
			}
			res.Moved++
		}
		l.mu.Unlock()
	}
	return res, nil
}

// conflict returns a *MoveError about the mounts' current streams.
func conflict(format string, args ...any) error {
	return &MoveError{Reason: fmt.Sprintf(format, args...), Conflict: true}
}

// canMoveTo returns a *MoveError when the mount's listeners cannot switch
// to dest's stream, or the key of the stream they are receiving.
func (m *Mount) canMoveTo(dest *Mount) (string, error) {
	key, ok := m.out.Key()
	if !ok {
		return "", conflict("The mount %s is not playing a stream, so its listeners cannot be moved.", m.Path())
	}
	var mine []uint32
	contentType, _ := m.out.ContentType()
	if f, _ := formats.ByContentType(contentType); f.Name == "ogg" {
		mine = serials(m.out.Last(recentChunks))
	}
	return key, dest.CanContinue(m, key, mine)
}

// CanContinue returns a *MoveError when the mount's stream cannot go
// on from one of the mount from that has the key key and, for Ogg, the
// serial numbers mine, or nil. A listener that was moved asks again when
// it switches, since the stream that MoveListeners checked may have made
// way for another by then.
func (m *Mount) CanContinue(from *Mount, key string, mine []uint32) error {
	destKey, ok := m.out.Key()
	if !ok {
		return conflict("The mount %s is not playing a stream, so listeners cannot be moved to it.", m.Path())
	}
	if reason := fallback.Unsupported(destKey); reason != "" {
		return conflict("The listeners of %s cannot be moved to %s: %s.", from.Path(), m.Path(), reason)
	}
	if diff := codec.Mismatches(key, destKey); len(diff) > 0 {
		return conflict("The stream of %s cannot continue the stream of %s, so its listeners cannot be moved: %s.", m.Path(), from.Path(), codec.Describe(diff))
	}
	if len(mine) == 0 {
		return nil
	}
	theirs := serials(m.out.Last(recentChunks))
	for _, s := range mine {
		if slices.Contains(theirs, s) {
			return conflict("The Ogg streams of %s and %s use the same serial number, %d, so a listener's player could not tell them apart; its listeners cannot be moved.", from.Path(), m.Path(), s)
		}
	}
	return nil
}

// serials returns the serial numbers of the Ogg pages in chunks.
func serials(chunks [][]byte) []uint32 {
	var out []uint32
	for _, c := range chunks {
		out = append(out, ogg.Serials(c)...)
	}
	return out
}
