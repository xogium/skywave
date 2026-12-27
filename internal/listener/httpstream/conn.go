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
	// once it has ended. seam makes the first MP3 frames of a stream that
	// follows it, or that the listener was moved to, safe to play, or is
	// nil once they are.
	roll *preroll
	seam *mp3.Seam
	// reader reads the stream the listener receives, whose format is
	// format.
	reader *stream.Reader
	format string
	// limit delivers once the listener's time is up, which then ends its
	// stream with limitErr. It is nil without a limit.
	limit    <-chan time.Time
	limitErr error
	// postroll names the postroll_file the listener was sent, if any.
	postroll string
	// lastPages is the Handler's, shared by its listeners.
	lastPages *lastPages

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
	// resp is the response written to when the connection could not be
	// taken over, as an HTTP/2 stream's cannot, and nil otherwise.
	resp *responseConn

	// icy interleaves ICY metadata, or is nil when the listener did not
	// ask for it. spare is the slice list that what changes the list of
	// slices to send, such as the metadata blocks, puts the new one
	// together in; it and vec then swap.
	icy   *icyState
	spare [][]byte
}

// run sends head and then the stream from l.reader, with the files the
// mount plays around it, or only head when l.reader is nil.
func (l *listener) run(life context.Context, sendBuffer int, head []byte) error {
	if sendBuffer > 0 {
		if tc := netx.SocketConn(l.conn); tc != nil {
			if err := tc.SetWriteBuffer(sendBuffer); err != nil {
				return fmt.Errorf("could not set the socket send buffer: %w", err)
			}
		}
	}
	l.vec = append(l.vec[:0], head)
	if l.reader == nil {
		if err := l.write(); err != nil {
			return err
		}
		return errHeadOnly
	}
	err := l.play(life)
	if err == nil || !errors.Is(err, stream.ErrEnded) && !errors.Is(err, l.limitErr) {
		return err
	}
	if _, next := l.mount.Output().ContentType(); next && errors.Is(err, stream.ErrEnded) {
		// Another stream, in a format that cannot follow, has taken the
		// mount: a player that connects again receives it at once.
		return err
	}
	if perr := l.playPostroll(life); perr != nil {
		return perr
	}
	return err
}

// play sends the stream until it ends, with stream.ErrEnded, the
// listener's time is up, with l.limitErr, or life ends.
func (l *listener) play(life context.Context) error {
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
			if l.format == "mpeg" && l.last != nil {
				l.seam = new(mp3.Seam)
			}
			l.reader, end = next, e
		}
		return err
	}
	for {
		select {
		case <-moved:
			if err := switchMount(); err != nil {
				return err
			}
		case <-l.limit:
			return l.limitErr
		default:
		}
		before := len(l.vec)
		if len(end) > 0 {
			l.vec = append(l.vec, end)
			end = nil
		}
		wait := l.reader.Wait()
		var readErr error
		var rolled bool
		var title *meta.Block
		if l.roll != nil {
			l.vec, rolled, readErr = l.roll.read(l.vec, l.reader, maxWrite)
			title = l.roll.metadata()
		} else {
			l.vec, readErr = l.reader.Read(l.vec, maxWrite)
			title = l.reader.Metadata()
		}
		gotData := len(l.vec) > before
		if gotData {
			l.last = l.vec[len(l.vec)-1]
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
			l.reader.Rejoin()
			if l.format == "flac" {
				l.reader.OmitSetup() // The pre-roll began with it.
			}
			l.endRoll()
			continue
		}
		if !gotData {
			var quiet <-chan time.Time
			if l.resp != nil {
				quiet = l.resp.quiet()
			}
			select {
			case <-quiet:
				// The wait is long: its write deadline must not pass
				// while nothing is being written.
				if err := l.resp.settle(); err != nil {
					return err
				}
			case <-wait:
			case <-moved:
				if err := switchMount(); err != nil {
					return err
				}
			case <-l.limit:
				return l.limitErr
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
	if l.roll != nil && l.format == "mpeg" {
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

// writeSlices is the most slices sent with one vectored write. The net
// package keeps, for as long as a connection is open, room for as many
// slices as its largest write had, 16 bytes each, so the burst on
// connecting must not go out in one write of hundreds. A write in the
// steady state holds a few.
const writeSlices = 32

// write sends every slice in vec with as few vectored writes as
// writeSlices allows, all within one write timeout, then empties vec. The
// slices are shared ring data and are not copied.
func (l *listener) write() error {
	if err := l.conn.SetWriteDeadline(time.Now().Add(time.Duration(l.timeout.Load()))); err != nil {
		return fmt.Errorf("could not set a write deadline: %w", err)
	}
	var n int64
	var err error
	for rest := l.vec; len(rest) > 0 && err == nil; {
		next := min(len(rest), writeSlices)
		l.bufs = rest[:next]
		rest = rest[next:]
		var sent int64
		sent, err = l.bufs.WriteTo(l.conn)
		n += sent
	}
	if err == nil && l.flush != nil {
		err = l.flush()
	}
	l.bytes += n
	var hint uint64
	if l.rec != nil {
		l.rec.AddSent(n)
		hint = l.rec.ID()
	}
	l.sent.Add(hint, uint64(n))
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
// native FLAC listener that was sent anything already has the STREAMINFO,
// which a move requires to match, so the new reader omits it.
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
	// The streams that the move was checked with may have made way for
	// others since, while this listener was in a write.
	key, ok := l.reader.Key()
	if !ok {
		key, _ = dest.Output().Key() // It received nothing yet, so anything may follow.
	}
	if err := dest.CanContinue(from, key, ogg.Serials(l.last)); err != nil {
		return nil, nil, fmt.Errorf("the stream of the mount the listener was moved from or to changed before it could switch: %w", err)
	}
	var end []byte
	f, _ := formats.ByContentType(contentType)
	l.format = f.Name
	switch f.Name {
	case "flac":
		if l.last != nil {
			rd.OmitSetup()
		}
	case "ogg":
		end = l.endLink()
	}
	l.log.Info("A listener was moved to another mount.", "mount", from.Path(), "destination", dest.Path(), "remote", l.rec.Remote(), "listener", l.rec.ID())
	return rd, end, nil
}
