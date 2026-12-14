// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package httpstream

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"sync/atomic"
	"time"

	"github.com/xogium/skywave/internal/codec/formats"
	"github.com/xogium/skywave/internal/codec/mp3"
	"github.com/xogium/skywave/internal/codec/ogg"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/netx"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/stream"
)

// listener is one connected listener. It is used by one goroutine.
type listener struct {
	// sent counts the bytes written to every listener.
	sent *observe.Counter
	conn net.Conn
	// timeout holds the write timeout in nanoseconds, the Handler's,
	// read before each write.
	timeout *atomic.Int64
	since   time.Time
	bytes   int64
	// rec is the listener's record on its mount, or nil for a HEAD
	// request.
	rec *mount.Listener
	// mount is the mount whose stream the listener receives, which a
	// move changes.
	mount *mount.Mount
	// last is the last stream data the listener was sent, shared with
	// the ring and not copied; a move to another Ogg stream ends the
	// link it belongs to.
	last []byte
	log  *slog.Logger
	// roll is the pre-roll the listener hears before the stream, or nil
	// once it has ended. seam makes the stream's first MP3 frames after
	// it safe to play, or is nil once they are.
	roll *preroll
	seam *mp3.Seam

	// vec holds the slices of the next write. It is reused, and
	// cleared after every write so that sent chunks can be freed; one
	// grown past keepSlices by a burst is dropped instead, see keep.
	vec [][]byte
	// bufs is the net.Buffers that vec is written through; keeping it
	// in the listener avoids an allocation per write.
	bufs net.Buffers
	// flush, when set, sends what a write put in a response that is not
	// written to its connection directly.
	flush func() error

	// icy interleaves ICY metadata, or is nil when the listener did not
	// ask for it. spare is the slice list that what changes the list of
	// slices to send, such as the metadata blocks, puts the new one
	// together in; it and vec then swap.
	icy   *icyState
	spare [][]byte
}

// run sends head and then the stream from reader, or only head when
// reader is nil.
func (l *listener) run(life context.Context, sendBuffer int, head []byte, reader *stream.Reader) error {
	if sendBuffer > 0 {
		if tc := netx.SocketConn(l.conn); tc != nil {
			if err := tc.SetWriteBuffer(sendBuffer); err != nil {
				return fmt.Errorf("could not set the socket send buffer: %w", err)
			}
		}
	}
	l.vec = append(l.vec[:0], head)
	if reader == nil {
		if err := l.write(); err != nil {
			return err
		}
		return errHeadOnly
	}
	var moved <-chan struct{}
	if l.rec != nil {
		moved = l.rec.Moved()
	}
	// end is data that must precede the next stream data after a move,
	// such as the page ending an Ogg link.
	var end []byte
	switchMount := func() error {
		next, e, err := l.move()
		if next != nil {
			l.endRoll()
			reader, end = next, e
		}
		return err
	}
	for {
		select {
		case <-moved:
			if err := switchMount(); err != nil {
				return err
			}
		default:
		}
		before := len(l.vec)
		if len(end) > 0 {
			l.vec = append(l.vec, end)
			end = nil
		}
		wait := reader.Wait()
		var readErr error
		var rolled bool
		var title *meta.Block
		if l.roll != nil {
			l.vec, rolled, readErr = l.roll.read(l.vec, reader, maxWrite)
			title = l.roll.metadata()
		} else {
			l.vec, readErr = reader.Read(l.vec, maxWrite)
			title = reader.Metadata()
		}
		gotData := len(l.vec) > before
		if gotData {
			l.last = l.vec[len(l.vec)-1]
		}
		if l.roll != nil && l.roll.format == "ogg" && errors.Is(readErr, stream.ErrEnded) {
			if page := ogg.EndAfter(l.last); page != nil {
				l.vec, gotData = append(l.vec, page), true
			}
		}
		if gotData && l.seam != nil && l.roll == nil {
			l.spare = append(l.spare[:0], l.vec[:before]...)
			for _, data := range l.vec[before:] {
				l.spare = l.seam.Next(l.spare, data)
			}
			l.swap()
			if l.seam.Done() {
				l.seam = nil
			}
		}
		if gotData && l.icy != nil {
			l.icy.title = title
			l.spare = l.icy.splice(append(l.spare[:0], l.vec[:before]...), l.vec[before:])
			l.swap()
		}
		if len(l.vec) > 0 {
			if err := l.write(); err != nil {
				return err
			}
		}
		if readErr != nil {
			return readErr
		}
		if rolled {
			l.roll.guest.hear()
			reader.Rejoin()
			if l.roll.format == "flac" {
				reader.OmitSetup() // The pre-roll began with it.
			}
			l.endRoll()
			continue
		}
		if !gotData {
			select {
			case <-wait:
			case <-moved:
				if err := switchMount(); err != nil {
					return err
				}
			case <-life.Done():
				return life.Err()
			}
		}
	}
}

// swap makes spare, which holds what vec is to become, the next write.
func (l *listener) swap() {
	clear(l.vec)
	l.vec, l.spare = l.spare, keep(l.vec)
}

// endRoll ends the pre-roll, if any: what the listener is sent next is a
// stream joined partway.
func (l *listener) endRoll() {
	if l.roll != nil && l.roll.format == "mpeg" {
		l.seam = new(mp3.Seam)
	}
	l.roll = nil
}

// keepSlices is the most slices a listener's slice lists keep room for
// between writes. A write in the steady state holds a few chunks, but
// the burst on connecting, or catching up after a stall, can hold
// hundreds when each chunk is one small page or frame: keeping room for
// them for the rest of the connection would cost every listener of such
// a mount more than its memory budget.
const keepSlices = 64

// keep returns v emptied for reuse, or nil when it has room for more
// than keepSlices slices. v must already be cleared.
func keep(v [][]byte) [][]byte {
	if cap(v) > keepSlices {
		return nil
	}
	return v[:0]
}

// write sends every slice in vec with one vectored write, then empties
// vec. The slices are shared ring data and are not copied.
func (l *listener) write() error {
	if err := l.conn.SetWriteDeadline(time.Now().Add(time.Duration(l.timeout.Load()))); err != nil {
		return fmt.Errorf("could not set a write deadline: %w", err)
	}
	l.bufs = l.vec
	n, err := l.bufs.WriteTo(l.conn)
	if err == nil && l.flush != nil {
		err = l.flush()
	}
	l.bytes += n
	var hint uint64
	if l.rec != nil {
		l.rec.AddSent(n)
		hint = l.rec.ID()
	}
	l.sent.Add(hint, uint64(n)) //nolint:gosec // WriteTo never returns a negative count.
	clear(l.vec)
	l.vec = keep(l.vec)
	l.bufs = nil
	if err != nil && isTimeout(err) {
		return errStalled
	}
	return err
}

// isTimeout reports whether err is a deadline expiry. It is a separate
// function because the error target escapes to the heap; inlined into
// write, it would cost an allocation on every successful write.
func isTimeout(err error) bool {
	var netErr net.Error
	return errors.Is(err, os.ErrDeadlineExceeded) || errors.As(err, &netErr) && netErr.Timeout()
}

// move switches the listener to the mount its record was moved to, if
// any. It returns a reader of that mount's stream, starting at its next
// chunk a listener may start at, and the data to send before it: for an
// Ogg stream, the page that ends the link the listener was receiving, so
// that the new stream's header pages start a new link of the chain. A
// native FLAC listener already has the STREAMINFO, which a move requires
// to match, so the new reader omits it.
func (l *listener) move() (*stream.Reader, []byte, error) {
	dest := l.rec.TakeMove()
	if dest == nil {
		return nil, nil, nil
	}
	from := l.mount
	l.mount = dest
	rd, contentType, ok := dest.Output().Join(0)
	if !ok {
		return nil, nil, errMovedToNothing
	}
	var end []byte
	switch f, _ := formats.ByContentType(contentType); f.Name {
	case "flac":
		rd.OmitSetup()
	case "ogg":
		end = ogg.EndAfter(l.last)
	}
	l.log.Info("A listener was moved to another mount.", "mount", from.Path(), "destination", dest.Path(), "remote", l.rec.Remote(), "listener", l.rec.ID())
	return rd, end, nil
}
