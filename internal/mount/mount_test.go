// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package mount

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/stream"
)

const testHash = "$argon2id$v=19$m=64,t=1,p=1$c2FsdHNhbHRzYWx0c2FsdA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

func testMount(path string) config.Mount {
	m := config.Mount{MountSettings: config.DefaultMountSettings()}
	m.Path, m.SourcePasswordHash = path, testHash
	return m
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
	if m.Current() != nil {
		t.Fatal("a fresh mount has a session")
	}
	src, err := m.Attach("audio/mpeg", noStop)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Attach("audio/mpeg", noStop); !errors.Is(err, ErrBusy) {
		t.Errorf("second Attach = %v, want ErrBusy", err)
	}
	s := m.Current()
	if s == nil || s.ContentType() != "audio/mpeg" {
		t.Fatalf("Current() = %+v", s)
	}
	rd := s.Ring().NewReader(0)
	src.Write([]byte("abc"))
	src.Close()
	if m.Current() != nil {
		t.Error("the session outlived its source")
	}
	bufs, _ := rd.Read(nil, 100)
	if len(bufs) != 1 || string(bufs[0]) != "abc" {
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

func TestAttachReplace(t *testing.T) {
	mc := testMount("/live")
	mc.OnSourceConflict = config.ConflictReplace
	reg, err := NewRegistry(testMount("").MountSettings, []config.Mount{mc}, 0)
	if err != nil {
		t.Fatal(err)
	}
	m := reg.Lookup("/live")
	firstCtx, stopFirst := context.WithCancelCause(context.Background())
	first, err := m.Attach("audio/mpeg", stopFirst)
	if err != nil {
		t.Fatal(err)
	}
	if first.ReplacedAnother() {
		t.Error("the first source claims to have replaced another")
	}
	rd := m.Current().Ring().NewReader(0)
	first.Write([]byte("old"))

	second, err := m.Attach("audio/ogg", noStop)
	if err != nil {
		t.Fatalf("Attach with replace = %v", err)
	}
	if !second.ReplacedAnother() {
		t.Error("the second source does not report the takeover")
	}
	if !errors.Is(context.Cause(firstCtx), ErrReplaced) {
		t.Errorf("first source was stopped with %v, want ErrReplaced", context.Cause(firstCtx))
	}
	if s := m.Current(); s == nil || s.ContentType() != "audio/ogg" {
		t.Fatalf("Current() = %+v, want the second session", s)
	}
	first.Write([]byte("late"))
	bufs, _ := rd.Read(nil, 100)
	if len(bufs) != 1 || string(bufs[0]) != "old" {
		t.Errorf("listener of the first session read %q, want only the data from before the takeover", bufs)
	}
	if _, err := rd.Read(nil, 100); !errors.Is(err, stream.ErrEnded) {
		t.Errorf("listener of the first session = %v, want stream.ErrEnded", err)
	}
	first.Close()
	if m.Current() == nil {
		t.Error("closing the replaced source detached the new one")
	}
	second.Close()
	if m.Current() != nil {
		t.Error("the mount still has a session after its source closed")
	}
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
	m := reg.ForSource("/asmr")
	if m == nil || m.Path() != "/asmr" || m.Config().BufferSize != config.DefaultMountSettings().BufferSize {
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

	if !src.Close() {
		t.Error("Close did not report that the mount was removed")
	}
	if reg.Lookup("/asmr") != nil || reg.Dynamic() != 0 {
		t.Error("the mount outlived its source")
	}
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
	if n := reg.Dynamic(); n != 0 {
		t.Errorf("%d mounts remain after every source left", n)
	}
}
