// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package mount

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/stream"
)

const testHash = "$argon2id$v=19$m=64,t=1,p=1$c2FsdHNhbHRzYWx0c2FsdA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

func testMount(path string) config.Mount {
	m := config.Mount{MountSettings: config.DefaultMountSettings()}
	m.Path, m.SourcePasswordHash = path, testHash
	m.ReconnectGrace = 0
	return m
}

// waitFor fails the test if cond does not become true within a second.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestRegistry(t *testing.T) {
	reg, err := NewRegistry(testMount("").MountSettings, []config.Mount{testMount("/a"), testMount("/b")}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if reg.Lookup("/a") == nil || reg.Lookup("/b").Path() != "/b" || reg.Lookup("/c") != nil {
		t.Error("Lookup does not return the configured mounts")
	}
	bad := testMount("/x")
	bad.SourcePasswordHash = "nope"
	if _, err := NewRegistry(testMount("").MountSettings, []config.Mount{bad}, 0); err == nil {
		t.Error("NewRegistry accepted an invalid hash")
	}
}

func TestAttachOneSourceAtATime(t *testing.T) {
	reg, _ := NewRegistry(testMount("").MountSettings, []config.Mount{testMount("/live")}, 0)
	m := reg.Lookup("/live")
	if m.Feed() != nil {
		t.Fatal("a fresh mount has a source")
	}
	if _, ok := m.Output().ContentType(); ok {
		t.Fatal("a fresh mount has a stream running")
	}
	src, err := m.Attach("audio/mpeg", noStop)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Attach("audio/mpeg", noStop); !errors.Is(err, ErrBusy) {
		t.Errorf("second Attach = %v, want ErrBusy", err)
	}
	if m.Feed() == nil {
		t.Fatal("Feed() = nil with a source attached")
	}
	src.Write([]byte("abc"))
	rd, ct, ok := m.Output().Join(0)
	if !ok || ct != "audio/mpeg" {
		t.Fatalf("Join = %v, %q, want a stream of audio/mpeg", ok, ct)
	}
	src.Write([]byte("def"))
	src.Close()
	if m.Feed() != nil {
		t.Error("the mount still has a source after it closed")
	}
	if _, ok := m.Output().ContentType(); ok {
		t.Error("the stream outlived its only source")
	}
	bufs, _ := rd.Read(nil, 100)
	if string(bytes.Join(bufs, nil)) != "def" {
		t.Errorf("listener read %q after the source closed, want the buffered data", bufs)
	}
	if _, err := rd.Read(nil, 100); !errors.Is(err, stream.ErrEnded) {
		t.Errorf("Read after the end = %v, want stream.ErrEnded", err)
	}
	if _, err := m.Attach("audio/ogg", noStop); err != nil {
		t.Errorf("Attach after the source left = %v", err)
	}
}

// noStop is a stop function for sources that are never replaced.
func noStop(error) {}

// replaceMount returns a mount whose on_source_conflict is replace.
func replaceMount(t *testing.T) *Mount {
	t.Helper()
	mc := testMount("/live")
	mc.OnSourceConflict = config.ConflictReplace
	reg, err := NewRegistry(testMount("").MountSettings, []config.Mount{mc}, 0)
	if err != nil {
		t.Fatal(err)
	}
	return reg.Lookup("/live")
}

// readNow returns what rd has to read now, whether it began a different
// stream, and the read's error.
func readNow(rd *stream.Reader) (string, bool, error) {
	bufs, err := rd.Read(nil, 1<<20)
	return string(bytes.Join(bufs, nil)), rd.Boundary(), err
}

func TestAttachReplace(t *testing.T) {
	m := replaceMount(t)
	firstCtx, stopFirst := context.WithCancelCause(context.Background())
	first, err := m.Attach("audio/mpeg", stopFirst)
	if err != nil {
		t.Fatal(err)
	}
	if first.ReplacedAnother() {
		t.Error("the first source claims to have replaced another")
	}
	first.Write([]byte("old"))
	rd, _, _ := m.Output().Join(0)
	first.Write([]byte("er"))

	second, err := m.Attach("audio/mpeg", noStop)
	if err != nil {
		t.Fatalf("Attach with replace = %v", err)
	}
	if !second.ReplacedAnother() {
		t.Error("the second source does not report the takeover")
	}
	if !errors.Is(context.Cause(firstCtx), ErrReplaced) {
		t.Errorf("first source was stopped with %v, want ErrReplaced", context.Cause(firstCtx))
	}
	first.Write([]byte("late")) // Discarded.
	// The new source's data waits for the old source to close.
	second.Write([]byte("new"))
	if got, _, err := readNow(rd); got != "er" || err != nil {
		t.Errorf("before the old source closed, the listener read %q, %v; want \"er\", nil", got, err)
	}
	first.Close()
	if m.Feed() == nil {
		t.Error("closing the replaced source detached the new one")
	}
	if got, boundary, err := readNow(rd); got != "new" || !boundary || err != nil {
		t.Errorf("after the takeover, the listener read %q, boundary %t, %v; want \"new\", true, nil", got, boundary, err)
	}
	if second.Outcome() != stream.Continued {
		t.Errorf("Outcome() = %v, want Continued", second.Outcome())
	}
	second.Close()
	if m.Feed() != nil {
		t.Error("the mount still has a source after its source closed")
	}
	if _, _, err := readNow(rd); !errors.Is(err, stream.ErrEnded) {
		t.Errorf("after the last source closed, Read = %v, want stream.ErrEnded", err)
	}
}

// TestAttachReplaceIncompatible checks that a source whose stream cannot
// continue the running one ends it, and starts a new one with its own
// content type.
func TestAttachReplaceIncompatible(t *testing.T) {
	m := replaceMount(t)
	first, err := m.Attach("audio/mpeg", noStop)
	if err != nil {
		t.Fatal(err)
	}
	first.Write([]byte("old"))
	rd, _, _ := m.Output().Join(1 << 20)
	second, err := m.Attach("audio/ogg", noStop)
	if err != nil {
		t.Fatal(err)
	}
	first.CloseWithEnd([]byte("end"))
	second.Write([]byte("new"))
	if got, _, err := readNow(rd); got != "oldend" || err != nil {
		t.Errorf("the first stream's listener read %q, %v; want \"oldend\", nil", got, err)
	}
	if _, _, err := readNow(rd); !errors.Is(err, stream.ErrEnded) {
		t.Errorf("the first stream's listener then got %v, want stream.ErrEnded", err)
	}
	if second.Outcome() != stream.Restarted {
		t.Errorf("Outcome() = %v, want Restarted", second.Outcome())
	}
	late, ct, ok := m.Output().Join(1 << 20)
	if !ok || ct != "audio/ogg" {
		t.Fatalf("Join = %v, %q; want the new stream of audio/ogg", ok, ct)
	}
	if got, _, _ := readNow(late); got != "new" {
		t.Errorf("a new listener read %q, want \"new\"", got)
	}
	second.Close()
}

func TestMountsOnTheFly(t *testing.T) {
	reg, err := NewRegistry(testMount("").MountSettings, []config.Mount{testMount("/listed")}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if reg.ForSource("/listed") != reg.Lookup("/listed") {
		t.Error("ForSource does not return the listed mount for its path")
	}
	for _, bad := range []string{"", "live", "/admin/x", "/a//b", "/a/../b"} {
		if reg.ForSource(bad) != nil {
			t.Errorf("ForSource(%q) returned a mount for an invalid path", bad)
		}
	}
	for _, name := range config.ReservedFirstSegments() {
		for _, bad := range []string{"/" + name, "/" + name + "/live"} {
			if reg.ForSource(bad) != nil {
				t.Errorf("ForSource(%q) returned a mount under a reserved name", bad)
			}
		}
	}
	for _, name := range config.ReservedSubresources() {
		if reg.ForSource("/live/"+name) != nil {
			t.Errorf("ForSource(%q) returned a mount whose path holds a reserved name", "/live/"+name)
		}
	}
	m := reg.ForSource("/asmr")
	if m == nil || m.Path() != "/asmr" || m.Config().BufferSize != testMount("").BufferSize {
		t.Fatalf("ForSource(/asmr) = %+v, want a mount with the default settings", m)
	}
	if reg.Lookup("/asmr") != nil {
		t.Error("a mount exists before any source attached to it")
	}
	src, err := m.Attach("audio/mpeg", noStop)
	if err != nil {
		t.Fatal(err)
	}
	if !src.CreatedMount() || src.Mount() != m || reg.Lookup("/asmr") != m || reg.Dynamic() != 1 {
		t.Error("attaching the first source did not create and register the mount")
	}

	// A second candidate for the same path uses the registered mount.
	again := reg.ForSource("/asmr")
	if again != m {
		t.Error("ForSource returned a new mount for a path that already has one")
	}
	if _, err := again.Attach("audio/mpeg", noStop); !errors.Is(err, ErrBusy) {
		t.Errorf("a second source on the mount = %v, want ErrBusy", err)
	}

	if _, err := reg.ForSource("/other").Attach("audio/mpeg", noStop); !errors.Is(err, ErrTooManyMounts) {
		t.Errorf("creating a mount past the limit = %v, want ErrTooManyMounts", err)
	}
	if reg.Lookup("/other") != nil {
		t.Error("a refused mount was registered")
	}

	src.Close()
	waitFor(t, "the mount to be removed after its source left", func() bool {
		return reg.Lookup("/asmr") == nil && reg.Dynamic() == 0
	})
	other, err := reg.ForSource("/other").Attach("audio/mpeg", noStop)
	if err != nil {
		t.Fatalf("creating a mount after one was removed = %v", err)
	}
	other.Close()
}

func TestRaceCandidatesForOnePath(t *testing.T) {
	reg, err := NewRegistry(testMount("").MountSettings, nil, 1)
	if err != nil {
		t.Fatal(err)
	}
	// Two candidates made before either attaches.
	a, b := reg.ForSource("/live"), reg.ForSource("/live")
	srcA, err := a.Attach("audio/mpeg", noStop)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Attach("audio/mpeg", noStop); !errors.Is(err, ErrBusy) {
		t.Errorf("the second candidate = %v, want ErrBusy from the registered mount", err)
	}
	srcA.Close()
	waitFor(t, "the mount to be removed", func() bool { return reg.Dynamic() == 0 })
	// A candidate made before the removal creates the mount afresh.
	srcB, err := b.Attach("audio/mpeg", noStop)
	if err != nil {
		t.Fatalf("the second candidate after the first left = %v", err)
	}
	if reg.Lookup("/live") != b || !srcB.CreatedMount() {
		t.Error("the second candidate did not become the registered mount")
	}
	srcB.Close()
}

func TestMountsOnTheFlyDisabled(t *testing.T) {
	reg, err := NewRegistry(testMount("").MountSettings, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if reg.ForSource("/live") != nil {
		t.Error("ForSource created a mount although server.max_mounts is 0")
	}
}

func TestConcurrentAttachAndClose(t *testing.T) {
	mc := testMount("")
	mc.OnSourceConflict = config.ConflictReplace
	reg, err := NewRegistry(mc.MountSettings, nil, 4)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			path := fmt.Sprintf("/m%d", i%4)
			for range 200 {
				m := reg.ForSource(path)
				src, err := m.Attach("audio/mpeg", noStop)
				if err != nil {
					t.Errorf("Attach on %s = %v", path, err)
					return
				}
				src.Write([]byte("x"))
				src.Close()
				_ = reg.Lookup(path)
			}
		})
	}
	wg.Wait()
	reg.Wait()
	if n := reg.Dynamic(); n != 0 {
		t.Errorf("%d mounts remain after every source left", n)
	}
}

// graceRegistry returns a registry holding /live, with a reconnect grace
// time of grace, that mounts may also be created in on the fly, logging
// to logs.
func graceRegistry(t *testing.T, grace time.Duration, logs *syncWriter) *Registry {
	t.Helper()
	mc := testMount("/live")
	mc.ReconnectGrace = config.Duration(grace)
	reg, err := NewRegistry(mc.MountSettings, []config.Mount{mc}, 4)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	reg.Start(ctx, slog.New(slog.NewTextHandler(logs, nil)), observe.NoEvents{})
	t.Cleanup(func() {
		cancel()
		reg.Wait()
	})
	return reg
}

// syncWriter serializes writes to w, for logs written from several
// goroutines.
type syncWriter struct {
	mu sync.Mutex
	w  *bytes.Buffer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

func (s *syncWriter) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.String()
}

func TestReconnectGrace(t *testing.T) {
	reg := graceRegistry(t, time.Hour, &syncWriter{w: new(bytes.Buffer)})
	m := reg.Lookup("/live")
	first, err := m.Attach("audio/mpeg", noStop)
	if err != nil {
		t.Fatal(err)
	}
	first.Write([]byte("old"))
	rd, _, _ := m.Output().Join(1 << 20)
	if got, _, _ := readNow(rd); got != "old" {
		t.Fatalf("read %q, want \"old\"", got)
	}
	first.Close()
	// The listener waits: the stream has not ended.
	if got, _, err := readNow(rd); got != "" || err != nil {
		t.Errorf("after the source left, read %q, %v; want nothing yet and no error", got, err)
	}
	if _, _, ok := m.Output().Join(0); !ok {
		t.Error("a new listener cannot join while the mount waits for its source")
	}

	second, err := m.Attach("audio/mpeg", noStop)
	if err != nil {
		t.Fatal(err)
	}
	if !second.Resumed() || second.ReplacedAnother() {
		t.Errorf("Resumed = %t, ReplacedAnother = %t; want true, false", second.Resumed(), second.ReplacedAnother())
	}
	second.Write([]byte("new"))
	if got, boundary, err := readNow(rd); got != "new" || !boundary || err != nil {
		t.Errorf("read %q, boundary %t, %v; want the returning source's \"new\" after a boundary", got, boundary, err)
	}
	if second.Outcome() != stream.Continued {
		t.Errorf("Outcome = %v, want Continued", second.Outcome())
	}
	second.Close()
}

func TestReconnectGraceExpires(t *testing.T) {
	logs := &syncWriter{w: new(bytes.Buffer)}
	reg := graceRegistry(t, 50*time.Millisecond, logs)
	m := reg.Lookup("/live")
	src, err := m.Attach("audio/mpeg", noStop)
	if err != nil {
		t.Fatal(err)
	}
	src.Write([]byte("a"))
	rd, _, _ := m.Output().Join(1 << 20)
	src.Close()
	waitFor(t, "the stream to end after the grace time", func() bool {
		_, _, err := readNow(rd)
		return errors.Is(err, stream.ErrEnded)
	})

	// A mount created on the fly is removed once its grace time ends.
	dyn, err := reg.ForSource("/fly").Attach("audio/mpeg", noStop)
	if err != nil {
		t.Fatal(err)
	}
	dyn.Write([]byte("b"))
	dyn.Close()
	if reg.Lookup("/fly") == nil {
		t.Error("the mount created on the fly was removed before its grace time ended")
	}
	waitFor(t, "the mount created on the fly to be removed", func() bool { return reg.Lookup("/fly") == nil })
	waitFor(t, "the removal to be logged", func() bool {
		return strings.Contains(logs.String(), "the mount, created on the fly, was removed.") && strings.Contains(logs.String(), "mount=/fly")
	})
}

func TestAttachRelayMount(t *testing.T) {
	relayed := testMount("/relayed")
	relayed.RelayURL = "https://example.com/live"
	reg, err := NewRegistry(testMount("").MountSettings, []config.Mount{relayed}, 0)
	if err != nil {
		t.Fatal(err)
	}
	m := reg.Lookup("/relayed")
	if _, err := m.Attach("audio/mpeg", func(error) {}); !errors.Is(err, ErrRelayed) {
		t.Fatalf("Attach on a relay mount = %v, want ErrRelayed", err)
	}
	var cause error
	first, err := m.AttachRelay("audio/mpeg", func(err error) { cause = err })
	if err != nil {
		t.Fatal(err)
	}
	// A second relay attachment always takes the mount, whatever
	// on_source_conflict says.
	second, err := m.AttachRelay("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	if !second.ReplacedAnother() {
		t.Error("the second relay attachment did not replace the first")
	}
	if !errors.Is(cause, ErrReplaced) {
		t.Errorf("the first relay attachment was stopped with %v, want ErrReplaced", cause)
	}
	first.Close()
	second.Close()
}
