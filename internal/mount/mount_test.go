// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package mount

import (
	"errors"
	"testing"

	"github.com/xogium/skywave/internal/config"
)

const testHash = "$argon2id$v=19$m=64,t=1,p=1$c2FsdHNhbHRzYWx0c2FsdA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

func testMount(path string) config.Mount {
	m := config.MountDefaults()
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
	src, err := m.Attach("audio/mpeg")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Attach("audio/mpeg"); !errors.Is(err, ErrBusy) {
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
	if _, err := m.Attach("audio/ogg"); err != nil {
		t.Errorf("Attach after the source left = %v", err)
	}
}
