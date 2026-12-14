// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package mount

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/codec/mp3/mp3test"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/stream"
)

// FuzzMountEvents turns its input into a sequence of events on a
// registry, and checks the streaming core's invariants after each one.
// The registry has /live, whose fallback is /auto, /auto itself, mounts
// created on the fly at /fly, and /file, which has a fallback_file and
// midroll_files, all with on_source_conflict set to replace. Every write
// is one frame of eight bytes that names its source and a sequence
// number, so a listener can tell where each chunk came from and whether
// it is whole.
func FuzzMountEvents(f *testing.F) {
	for _, seed := range [][]byte{
		// Two sources racing to attach to /live, then to /fly.
		{opRace, 0, opWrite, 0, opJoin, 0, opRead, 0, opRace, 2, opWrite, 2, opJoin, 2, opRead, 2},
		// A takeover while the old source is in the middle of writing.
		{opAttach, 0, opJoin, 0, opWrite, 0, opTakeoverWhileWriting, 0, opRead, 0, opWrite, 0, opRead, 0},
		// The fallback switching in while the live source is still
		// writing, then the live source returning.
		{opAttach, 1, opWrite, 1, opAttach, 0, opJoin, 0, opWrite, 0, opCloseWhileWriting, 0, opWrite, 1, opRead, 0, opAttach, 0, opWrite, 0, opRead, 0},
		// /fly expiring at the moment a new source attaches to it.
		{opAttach, 2, opJoin, 2, opWrite, 2, opExpireWhileAttaching, 2, opWrite, 2, opJoin, 2, opRead, 2, opRead, 2},
		// A slow listener falling behind while others keep up.
		{opAttach, 1, opJoin, 1, opStall, 0, opJoin, 1, opFlood, 1, opRead, 1, opMetadata, 1, opClose, 1},
		// Metadata from a source that was replaced.
		{opAttach, 0, opMetadata, 0, opJoin, 0, opWrite, 0, opAttach, 0, opStaleMetadata, 0, opWrite, 0, opRead, 0},
		// A fallback file playing from startup, giving way to a source
		// and coming back while the source is still writing.
		{opJoin, 3, opRead, 3, opAttach, 3, opWrite, 3, opRead, 3, opCloseWhileWriting, 3, opRead, 3, opRace, 3, opWrite, 3, opRead, 3, opClose, 3, opRead, 3},
		// A mid-roll over a source that is writing, replaced meanwhile by
		// another, which gets one too.
		{opAttach, 3, opWrite, 3, opJoin, 3, opMidroll, 3, opWrite, 3, opRead, 3, opMetadata, 3, opAttach, 3, opWrite, 3, opMidroll, 3, opFlood, 3, opRead, 3},
	} {
		f.Add(seed)
	}
	dir := f.TempDir()
	file := filepath.Join(dir, "x.mp3")
	if err := os.WriteFile(file, bytes.Repeat(fileFrame(), 50), 0o600); err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, input []byte) {
		if len(input) > 128 {
			input = input[:128]
		}
		h := newEventHarness(t, file)
		defer h.shutdown()
		for i := 0; i+1 < len(input); i += 2 {
			start := time.Now()
			h.event(input[i]%opCount, input[i+1])
			if d := time.Since(start); d > 5*time.Second {
				t.Fatalf("event %d took %s: something blocked", input[i]%opCount, d)
			}
			h.check()
		}
	})
}

// Events, each followed by a byte that picks a path or a listener.
const (
	opAttach = iota
	opWrite
	opClose
	opJoin
	opRead
	opLeave
	opStall
	opMetadata
	opStaleMetadata
	opFlood
	opRace
	opTakeoverWhileWriting
	opCloseWhileWriting
	opExpireWhileAttaching
	opMidroll
	opCount
)

var eventPaths = [...]string{"/live", "/auto", "/fly", "/file"}

// Frames: a marker, the source's number, a flag set on data written
// after the source stopped being current, the sequence number, a check
// byte and an end marker.
const (
	frameLen   = 8
	frameStart = 0xA5
	frameEnd   = 0x5A
	forbidden  = 1
)

// fileFrame returns the frame that the fallback file of /file repeats: one
// that needs nothing of the frames before it, so that loading the file
// changes nothing in it.
func fileFrame() []byte {
	f := mp3test.Frame(1)
	f[4], f[5] = 0, 0
	return f
}

// frame returns a frame of source src with a 24-bit sequence number.
func frame(src uint8, flags byte, seq uint32) []byte {
	s := binary.BigEndian.AppendUint32(nil, seq)
	return []byte{frameStart, src, flags, s[1], s[2], s[3], src ^ s[3] ^ flags, frameEnd}
}

// parseFrame returns a frame's source, flags and sequence number, and
// false if it is not one whole, intact frame.
func parseFrame(b []byte) (src uint8, flags byte, seq uint32, ok bool) {
	if len(b) != frameLen || b[0] != frameStart || b[frameLen-1] != frameEnd {
		return 0, 0, 0, false
	}
	src, flags = b[1], b[2]
	seq = uint32(b[3])<<16 | uint32(b[4])<<8 | uint32(b[5])
	if b[6] != src^b[5]^flags {
		return 0, 0, 0, false
	}
	return src, flags, seq, true
}

// eventSource is a source the harness attached.
type eventSource struct {
	id   uint8
	path string
	src  *Source
	seq  atomic.Uint32
	// inactive is set once the source has been replaced or closed:
	// what it writes from then on is flagged forbidden.
	inactive atomic.Bool
	closed   bool
}

func (s *eventSource) write() {
	var flags byte
	if s.inactive.Load() {
		flags = forbidden
	}
	// Sources of /file say how much audio they send, which is what moves a
	// mid-roll on.
	var m stream.Media
	if s.path == "/file" {
		m = stream.Media{Samples: 1152, Rate: 44100}
	}
	s.src.WriteMedia(frame(s.id, flags, s.seq.Add(1)&0xFFFFFF), true, m)
}

// eventListener is a listener the harness joined.
type eventListener struct {
	path    string
	rd      *stream.Reader
	stalled bool
	done    bool
	// last is the source of the last chunk received and its sequence
	// number.
	last    uint8
	lastSeq uint32
	have    bool
	// got keeps every chunk received, to check that none changes.
	got     [][]byte
	gotCopy [][]byte
}

type eventHarness struct {
	t      *testing.T
	reg    *Registry
	cancel context.CancelFunc

	sources   []*eventSource
	current   map[string]*eventSource
	listeners []*eventListener
}

func newEventHarness(t *testing.T, file string) *eventHarness {
	live, auto, filed := testMount("/live"), testMount("/auto"), testMount("/file")
	live.Fallback, filed.FallbackFile, filed.MidrollFiles = "/auto", file, []string{file}
	defaults := testMount("").MountSettings
	for _, s := range []*config.MountSettings{&live.MountSettings, &auto.MountSettings, &filed.MountSettings, &defaults} {
		s.OnSourceConflict = config.ConflictReplace
		s.BufferSize = 4096
	}
	reg, err := NewRegistry(defaults, []config.Mount{live, auto, filed}, 4)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	reg.Start(ctx, slog.New(slog.DiscardHandler), observe.NoEvents{})
	return &eventHarness{t: t, reg: reg, cancel: cancel, current: make(map[string]*eventSource)}
}

func (h *eventHarness) mountFor(path string) *Mount {
	if path == "/fly" {
		return h.reg.ForSource(path)
	}
	return h.reg.Lookup(path)
}

// attach attaches a new source to path and records it as current,
// marking the source it replaced, if any, inactive.
func (h *eventHarness) attach(path string) *eventSource {
	s := h.newSource(path)
	if err := h.attachSource(s); err != nil {
		return nil
	}
	h.settle(s)
	return s
}

func (h *eventHarness) newSource(path string) *eventSource {
	if len(h.sources) >= 250 {
		h.t.Skip("too many sources for one input")
	}
	s := &eventSource{id: uint8(len(h.sources) + 1), path: path} //nolint:gosec // Fewer than 251 sources.
	h.sources = append(h.sources, s)
	return s
}

func (h *eventHarness) attachSource(s *eventSource) error {
	m := h.mountFor(s.path)
	if m == nil {
		return errors.New("no mount")
	}
	src, err := m.Attach("audio/x-test", noStop)
	if err != nil {
		if errors.Is(err, ErrTooManyMounts) {
			return err
		}
		h.t.Fatalf("attaching a source to %s: %v", s.path, err)
	}
	if s.path == "/file" {
		// So that the file can continue the source's stream and the
		// source the file's.
		src.SetKey(stereoKey)
	}
	s.src = src
	return nil
}

// settle records s, attached last on its path, as the current source
// there.
func (h *eventHarness) settle(s *eventSource) {
	if old := h.current[s.path]; old != nil && old != s {
		old.inactive.Store(true)
	}
	h.current[s.path] = s
}

func (h *eventHarness) close(s *eventSource) {
	if s == nil || s.closed {
		return
	}
	s.src.Close()
	// Only writes that start after Close has returned must be refused.
	s.inactive.Store(true)
	s.closed = true
	if h.current[s.path] == s {
		delete(h.current, s.path)
	}
}

// writeLoop writes through s on another goroutine until stop is closed.
func writeLoop(s *eventSource, stop <-chan struct{}, wg *sync.WaitGroup) {
	wg.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
				s.write()
			}
		}
	})
}

func (h *eventHarness) event(op, arg byte) {
	path := eventPaths[int(arg)%len(eventPaths)]
	cur := h.current[path]
	switch op {
	case opAttach:
		h.attach(path)
	case opWrite:
		if cur != nil {
			cur.write()
		}
	case opClose:
		h.close(cur)
	case opJoin:
		if m := h.reg.Lookup(path); m != nil && len(h.listeners) < 32 {
			if rd, _, ok := m.Output().Join(int(arg) * 4); ok {
				h.listeners = append(h.listeners, &eventListener{path: path, rd: rd})
			}
		}
	case opRead:
		for _, l := range h.listeners {
			if l.path == path {
				h.read(l)
			}
		}
	case opLeave:
		if l := h.listener(arg); l != nil {
			l.done = true
		}
	case opStall:
		if l := h.listener(arg); l != nil {
			l.stalled = true
		}
	case opMetadata:
		if cur != nil {
			cur.src.SetMetadata(meta.NewBlock(fmt.Sprintf("title %d", cur.id)))
		}
	case opMidroll:
		if m := h.reg.Lookup(path); m != nil {
			_, _ = m.PlayMidroll()
		}
	case opStaleMetadata:
		for _, s := range h.sources {
			if s.inactive.Load() && s.src != nil {
				s.src.SetMetadata(meta.NewBlock(fmt.Sprintf("forbidden %d", s.id)))
			}
		}
	case opFlood:
		if cur != nil {
			for range 2000 {
				cur.write()
			}
		}
	case opRace:
		// Two sources attach to the same path at once.
		a, b := h.newSource(path), h.newSource(path)
		var wg sync.WaitGroup
		var errA, errB error
		wg.Go(func() { errA = h.attachSource(a) })
		wg.Go(func() { errB = h.attachSource(b) })
		wg.Wait()
		switch {
		case errA != nil && errB != nil:
		case errA != nil:
			h.settle(b)
		case errB != nil:
			h.settle(a)
		default:
			// The one whose Feed the mount has attached last.
			winner, loser := a, b
			if m := b.src.Mount(); m.Feed() == b.src.feed {
				winner, loser = b, a
			}
			loser.inactive.Store(true)
			h.settle(winner)
		}
	case opTakeoverWhileWriting:
		if cur == nil {
			return
		}
		stop := make(chan struct{})
		var wg sync.WaitGroup
		writeLoop(cur, stop, &wg)
		time.Sleep(time.Millisecond)
		h.attach(path) // Marks cur inactive once Attach has returned.
		time.Sleep(time.Millisecond)
		close(stop)
		wg.Wait()
	case opCloseWhileWriting:
		// The live source leaves while it is still writing, as its
		// fallback, if any, switches in.
		if cur == nil {
			return
		}
		stop := make(chan struct{})
		var wg sync.WaitGroup
		writeLoop(cur, stop, &wg)
		if fb := h.current["/auto"]; fb != nil && path == "/live" {
			writeLoop(fb, stop, &wg)
		}
		time.Sleep(time.Millisecond)
		h.close(cur)
		time.Sleep(2 * time.Millisecond)
		close(stop)
		wg.Wait()
	case opExpireWhileAttaching:
		// The source of a mount created on the fly leaves, which removes
		// the mount, as a new source attaches to the same path.
		next := h.newSource("/fly")
		var wg sync.WaitGroup
		var err error
		old := h.current["/fly"]
		wg.Go(func() {
			if old != nil {
				old.src.Close()
				old.inactive.Store(true)
			}
		})
		wg.Go(func() { err = h.attachSource(next) })
		wg.Wait()
		if old != nil {
			old.closed = true
			if h.current["/fly"] == old {
				delete(h.current, "/fly")
			}
		}
		if err == nil {
			h.settle(next)
		}
	}
}

func (h *eventHarness) listener(arg byte) *eventListener {
	if len(h.listeners) == 0 {
		return nil
	}
	return h.listeners[int(arg)%len(h.listeners)]
}

// read reads what l has available and checks each chunk.
func (h *eventHarness) read(l *eventListener) {
	if l.done || l.stalled {
		return
	}
	for {
		c, ok, err := l.rd.Next()
		if err != nil {
			if !errors.Is(err, stream.ErrEnded) && !errors.Is(err, stream.ErrLagged) {
				h.t.Fatalf("a listener of %s read %v", l.path, err)
			}
			l.done = true
			return
		}
		if !ok {
			return
		}
		if l.path == "/file" && bytes.Equal(c.Data, fileFrame()) {
			continue // A whole frame of the file.
		}
		src, flags, seq, whole := parseFrame(c.Data)
		switch {
		case !whole:
			h.t.Fatalf("a listener of %s received %x, which is not one whole frame", l.path, c.Data)
		case flags&forbidden != 0:
			h.t.Fatalf("a listener of %s received frame %d of source %d, written after that source was replaced or closed", l.path, seq, src)
		case l.have && src == l.last && seq <= l.lastSeq:
			h.t.Fatalf("a listener of %s received frame %d of source %d after frame %d", l.path, seq, src, l.lastSeq)
		}
		l.last, l.lastSeq, l.have = src, seq, true
		if len(l.got) < 256 {
			l.got = append(l.got, c.Data)
			l.gotCopy = append(l.gotCopy, append([]byte(nil), c.Data...))
		}
	}
}

// check checks the invariants that hold between events.
func (h *eventHarness) check() {
	for path, s := range h.current {
		m := h.reg.Lookup(path)
		if m == nil {
			h.t.Fatalf("the mount at %s, where source %d is current, cannot be found", path, s.id)
		}
		if m != s.src.Mount() {
			h.t.Fatalf("source %d is attached to a mount at %s that listeners cannot reach", s.id, path)
		}
		if f := m.Feed(); f != s.src.feed {
			h.t.Fatalf("the mount at %s has another source's Feed than its current source %d", path, s.id)
		}
	}
	for _, p := range eventPaths {
		if m := h.reg.Lookup(p); m != nil {
			if b := m.Output().Metadata(); b != nil && strings.HasPrefix(b.Title(), "forbidden") {
				h.t.Fatalf("the mount at %s shows the title %q, set by a source that was replaced or closed", p, b.Title())
			}
		}
	}
	for _, l := range h.listeners {
		for i := range l.got {
			if string(l.got[i]) != string(l.gotCopy[i]) {
				h.t.Fatalf("a chunk a listener of %s received changed from %x to %x", l.path, l.gotCopy[i], l.got[i])
			}
		}
	}
}

// shutdown closes every source, ends the registry's work and checks
// that every listener's stream ends and nothing is left running.
func (h *eventHarness) shutdown() {
	for _, s := range h.sources {
		if s.src != nil {
			h.close(s)
		}
	}
	h.cancel()
	done := make(chan struct{})
	go func() {
		h.reg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		h.t.Fatal("the registry's work did not end after shutdown")
	}
	for _, l := range h.listeners {
		l.stalled = false
		deadline := time.Now().Add(5 * time.Second)
		for !l.done {
			wait := l.rd.Wait()
			h.read(l)
			if l.done {
				break
			}
			select {
			case <-wait:
			case <-time.After(time.Until(deadline)):
				h.t.Fatalf("a listener of %s was neither ended nor given data after shutdown", l.path)
			}
		}
	}
	for _, p := range eventPaths {
		if m := h.reg.Lookup(p); m != nil {
			if _, _, ok := m.Output().Join(0); ok {
				h.t.Errorf("the mount at %s still runs a stream after shutdown", p)
			}
		}
	}
}
