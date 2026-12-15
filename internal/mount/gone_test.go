// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package mount

import (
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/audiofile/audiofiletest"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/eventually"
)

// TestAttachAfterGraceEnded checks that a source whose handler looked up
// a mount created on the fly within its reconnect_grace, and attached
// after the grace ended and the mount was removed, streams to a new
// mount at the path, whose HLS works, instead of reviving the removed
// one, whose segmenter was closed.
func TestAttachAfterGraceEnded(t *testing.T) {
	defaults := testMount("").MountSettings
	defaults.HLS, defaults.HLSSegment, defaults.HLSWindow = true, config.Duration(time.Second), 10
	defaults.ReconnectGrace = config.Duration(30 * time.Millisecond)
	reg, err := NewRegistry(defaults, nil, 4)
	if err != nil {
		t.Fatal(err)
	}
	reg.Start(t.Context(), slog.New(slog.DiscardHandler), nil)
	first := playLive(t, reg.ForSource("/x"), audiofiletest.MP3(400))
	first.play(100)
	old := first.src.Mount()
	first.src.Close()
	looked := reg.Lookup("/x")
	if looked != old {
		t.Fatal("the mount is not found within its reconnect_grace")
	}
	eventually.True(t, 2*time.Second, "the mount to be removed", func() bool { return reg.Dynamic() == 0 })

	next := playLive(t, looked, audiofiletest.MP3(400))
	next.play(200)
	m := next.src.Mount()
	if m == old {
		t.Error("the removed mount was put back in the registry")
	}
	if reg.Lookup("/x") != m {
		t.Error("the mount the source streams to is not the one at its path")
	}
	if len(m.HLS().Segments) == 0 {
		t.Error("the mount the source streams to has no HLS segments after 200 frames")
	}
}

// TestKeptMountNotPutBack checks that a source whose handler looked up a
// kept mount, whose table a reload removed, and attached after that
// mount's source left is refused, since it gave the removed table's
// password, and leaves no trace: a source that then connects with the
// current configuration gets the path.
func TestKeptMountNotPutBack(t *testing.T) {
	reg, b, src, r := keptRegistry(t, 4)
	looked := reg.ForSource("/b")
	if looked != b {
		t.Fatal("the kept mount is not found while its source streams")
	}
	src.Close()
	r.untilEnd()
	if _, err := looked.Attach("audio/mpeg", noStop); !errors.Is(err, ErrRemoved) {
		t.Fatalf("a source checked against the removed table got %v, want ErrRemoved", err)
	}
	if reg.Lookup("/b") != nil || reg.Dynamic() != 0 {
		t.Fatal("the refused source left the kept mount in the registry")
	}
	next, err := reg.ForSource("/b").Attach("audio/mpeg", noStop)
	if err != nil {
		t.Fatalf("a source connecting to /b afterwards is refused: %v", err)
	}
	defer next.Close()
	if next.Mount() == b {
		t.Error("the kept mount was put back")
	}
}

// TestAttachAfterPathListed checks that a source whose handler looked up
// a mount to create on the fly, and attached after a reload gave the
// path a [[mount]] table, streams to the listed mount when that asks
// for the same password, and is refused otherwise, never adding a
// second mount at the path that no listener can reach.
func TestAttachAfterPathListed(t *testing.T) {
	for _, same := range []bool{true, false} {
		reg, _ := fallbackRegistry(t)
		m := reg.ForSource("/x")
		table := testMount("/x")
		if !same {
			table.SourcePasswordHash = otherHash
		}
		reload(t, reg, testMount("").MountSettings, table)
		src, err := m.Attach("audio/mpeg", noStop)
		switch {
		case same && err != nil:
			t.Fatalf("a source checked against the same password was refused: %v", err)
		case same:
			if src.Mount() != reg.Lookup("/x") {
				t.Error("the source streams to a mount at /x that Lookup does not return")
			}
			src.Close()
		case !errors.Is(err, ErrRemoved):
			t.Errorf("a source checked against another password got %v, want ErrRemoved", err)
		}
		if n := reg.Dynamic(); n != 0 {
			t.Errorf("same password %v: %d mounts created on the fly exist beside the listed one", same, n)
		}
	}
}
