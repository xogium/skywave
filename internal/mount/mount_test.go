// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package mount

import (
	"context"
	"errors"
	"testing"

	"github.com/xogium/skywave/internal/config"
)

const testHash = "$argon2id$v=19$m=64,t=1,p=1$c2FsdHNhbHRzYWx0c2FsdA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

func testMount(path string) config.Mount {
	m := config.Mount{MountSettings: config.DefaultMountSettings()}
	m.Path, m.SourcePasswordHash = path, testHash
	return m
}

func TestRegistry(t *testing.T) {
	reg, err := NewRegistry([]config.Mount{testMount("/a"), testMount("/b")})
	if err != nil {
		t.Fatal(err)
	}
	if reg.Lookup("/a") == nil || reg.Lookup("/b").Path() != "/b" || reg.Lookup("/c") != nil {
		t.Error("Lookup does not return the configured mounts")
	}
	bad := testMount("/x")
	bad.SourcePasswordHash = "nope"
	if _, err := NewRegistry([]config.Mount{bad}); err == nil {
		t.Error("NewRegistry accepted an invalid hash")
	}
}

func TestAttachOneSourceAtATime(t *testing.T) {
	reg, _ := NewRegistry([]config.Mount{testMount("/live")})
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
	if _, err := rd.Read(nil, 100); !errors.Is(err, ErrEnded) {
		t.Errorf("Read after the end = %v, want ErrEnded", err)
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
	reg, err := NewRegistry([]config.Mount{mc})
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
	if _, err := rd.Read(nil, 100); !errors.Is(err, ErrEnded) {
		t.Errorf("listener of the first session = %v, want ErrEnded", err)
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
