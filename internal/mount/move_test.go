// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package mount

import (
	"errors"
	"strings"
	"testing"

	"github.com/xogium/skywave/internal/codec/ogg/oggtest"
	"github.com/xogium/skywave/internal/config"
)

const mp3Key = "codec=mpeg mpeg_version=1 layer=3 sample_rate=44100 channels=2"

// playing attaches a source of contentType with key to m and publishes
// data, so that m plays a stream.
func playing(t *testing.T, m *Mount, contentType, key string, data []byte) *Source {
	t.Helper()
	src, err := m.Attach(contentType, noStop)
	if err != nil {
		t.Fatal(err)
	}
	src.SetKey(key)
	src.Write(data)
	t.Cleanup(src.Close)
	return src
}

func TestMoveListeners(t *testing.T) {
	small := testMount("/small")
	small.MaxListeners = 2
	reg, err := NewRegistry(testMount("").MountSettings, []config.Mount{testMount("/a"), testMount("/b"), small, testMount("/idle")}, 0)
	if err != nil {
		t.Fatal(err)
	}
	a, b, s, idle := reg.Lookup("/a"), reg.Lookup("/b"), reg.Lookup("/small"), reg.Lookup("/idle")
	playing(t, a, "audio/mpeg", mp3Key, []byte("a"))
	playing(t, b, "audio/mpeg", mp3Key, []byte("b"))
	playing(t, s, "audio/mpeg", mp3Key, []byte("s"))

	var listeners []*Listener
	for range 3 {
		l := NewListener("192.0.2.1:4000", "player", noStop)
		if !a.AddListener(l) {
			t.Fatal("AddListener refused a listener")
		}
		listeners = append(listeners, l)
	}

	var me *MoveError
	if _, err := a.MoveListeners(a); !errors.As(err, &me) || me.Conflict {
		t.Errorf("a move to the same mount gave %v, want a MoveError that is not a conflict", err)
	}
	if _, err := a.MoveListeners(idle); !errors.As(err, &me) || !me.Conflict || !strings.Contains(me.Reason, "/idle is not playing a stream") {
		t.Errorf("a move to a mount without a stream gave %v", err)
	}

	res, err := a.MoveListeners(s)
	if err != nil || res.Moved != 2 || res.Stayed != 1 {
		t.Fatalf("a move to a mount with room for two gave %+v, %v; want 2 moved and 1 stayed", res, err)
	}
	if a.Listeners() != 1 || s.Listeners() != 2 || len(s.ListListeners()) != 2 {
		t.Errorf("after the move /a counts %d and /small %d, want 1 and 2", a.Listeners(), s.Listeners())
	}
	for i, l := range listeners[:2] {
		select {
		case <-l.Moved():
		default:
			t.Errorf("listener %d was not signaled", i)
		}
		if got, key := l.TakeMove(); got != s || key != mp3Key {
			t.Errorf("listener %d was moved to %v from a stream with the key %q, want /small and %q", i, got, key, mp3Key)
		}
		if got, _ := l.TakeMove(); got != nil {
			t.Errorf("listener %d's move was returned twice", i)
		}
	}
	if got, _ := listeners[2].TakeMove(); got != nil {
		t.Error("the listener that stayed was moved")
	}

	// A moved listener leaves the mount it was moved to.
	listeners[0].Leave()
	if s.Listeners() != 1 || a.Listeners() != 1 {
		t.Errorf("after a moved listener left, /small counts %d and /a %d, want 1 and 1", s.Listeners(), a.Listeners())
	}
	if res, err := s.MoveListeners(b); err != nil || res.Moved != 1 || b.Listeners() != 1 {
		t.Errorf("moving /small's listener on gave %+v, %v, /b counts %d", res, err, b.Listeners())
	}
}

func TestMoveRefused(t *testing.T) {
	reg, err := NewRegistry(testMount("").MountSettings, []config.Mount{testMount("/a"), testMount("/b"), testMount("/c"), testMount("/d")}, 0)
	if err != nil {
		t.Fatal(err)
	}
	a, b, c, d := reg.Lookup("/a"), reg.Lookup("/b"), reg.Lookup("/c"), reg.Lookup("/d")
	playing(t, a, "audio/mpeg", mp3Key, []byte("a"))
	playing(t, b, "audio/mpeg", "codec=mpeg mpeg_version=1 layer=3 sample_rate=48000 channels=2", []byte("b"))
	const opus = "codec=opus channels=2 mapping_family=0"
	playing(t, c, "audio/ogg", opus, oggtest.Page(7, 2, 0, 960, false, []byte{1}))
	playing(t, d, "audio/ogg", opus, oggtest.Page(7, 9, 0, 960, false, []byte{2}))
	var me *MoveError
	if _, err := a.MoveListeners(b); !errors.As(err, &me) || !me.Conflict || !strings.Contains(me.Reason, "sample rate 48000 instead of 44100") {
		t.Errorf("a move between streams with other sample rates gave %v", err)
	}
	if _, err := c.MoveListeners(d); !errors.As(err, &me) || !strings.Contains(me.Reason, "the same serial number, 7") {
		t.Errorf("a move between Ogg streams with one serial number gave %v", err)
	}
}

// TestMoveLeavesStayingListeners checks that a move leaves listeners
// marked to stay, such as HLS sessions, on their mount and counts them
// apart from those the destination had no room for.
func TestMoveLeavesStayingListeners(t *testing.T) {
	reg, err := NewRegistry(testMount("").MountSettings, []config.Mount{testMount("/a"), testMount("/b")}, 0)
	if err != nil {
		t.Fatal(err)
	}
	a, b := reg.Lookup("/a"), reg.Lookup("/b")
	playing(t, a, "audio/mpeg", mp3Key, []byte("a"))
	playing(t, b, "audio/mpeg", mp3Key, []byte("b"))
	stays := NewListener("192.0.2.1:4000", "AppleCoreMedia", noStop)
	stays.StayOnMount()
	goes := NewListener("192.0.2.2:4000", "player", noStop)
	if !a.AddListener(stays) || !a.AddListener(goes) {
		t.Fatal("AddListener refused a listener")
	}
	res, err := a.MoveListeners(b)
	if err != nil || res.Moved != 1 || res.Stayed != 0 || res.StayedHLS != 1 {
		t.Fatalf("the move gave %+v, %v; want 1 moved and 1 HLS listener stayed", res, err)
	}
	if got, _ := stays.TakeMove(); got != nil || a.Listeners() != 1 || b.Listeners() != 1 {
		t.Errorf("the staying listener was moved, or the counts are /a %d and /b %d", a.Listeners(), b.Listeners())
	}
}
