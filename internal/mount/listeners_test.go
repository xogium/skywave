// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package mount

import (
	"sync"
	"testing"

	"github.com/xogium/skywave/internal/config"
)

func TestListenerRecords(t *testing.T) {
	limited := testMount("/b")
	limited.MaxListeners = 2
	reg, err := NewRegistry(testMount("").MountSettings, []config.Mount{testMount("/a"), limited}, 0)
	if err != nil {
		t.Fatal(err)
	}
	a, b := reg.Lookup("/a"), reg.Lookup("/b")
	first := NewListener("192.0.2.1:4000", "player/1", func(error) {})
	second := NewListener("192.0.2.2:4000", "player/2", func(error) {})
	third := NewListener("192.0.2.3:4000", "player/3", func(error) {})
	if !a.AddListener(first) || !b.AddListener(second) || !b.AddListener(third) {
		t.Fatal("AddListener refused a listener below the limit")
	}
	if first.ID() == 0 || first.ID() == second.ID() || second.ID() == third.ID() {
		t.Errorf("listener IDs %d, %d and %d are not distinct and non-zero across mounts", first.ID(), second.ID(), third.ID())
	}
	if b.AddListener(NewListener("192.0.2.4:4000", "player/4", func(error) {})) {
		t.Error("AddListener accepted a listener over max_listeners")
	}
	second.AddSent(100)
	second.AddSent(28)
	got := b.ListListeners()
	if len(got) != 2 || got[0].ID != second.ID() || got[1].ID != third.ID() {
		t.Fatalf("ListListeners = %+v, want the two listeners of /b in the order they connected", got)
	}
	if got[0].Remote != "192.0.2.2:4000" || got[0].UserAgent != "player/2" || got[0].Sent != 128 || got[0].Since.IsZero() {
		t.Errorf("the record of the first listener of /b is %+v", got[0])
	}
	b.RemoveListener(second)
	if b.Listeners() != 1 || len(b.ListListeners()) != 1 {
		t.Errorf("after removing a listener, /b counts %d and lists %d, want 1", b.Listeners(), len(b.ListListeners()))
	}
	if !b.AddListener(NewListener("192.0.2.5:4000", "player/5", func(error) {})) {
		t.Error("AddListener refused a listener after one left")
	}
}

func TestListenerRecordsConcurrent(t *testing.T) {
	reg, _ := NewRegistry(testMount("").MountSettings, []config.Mount{testMount("/a")}, 0)
	m := reg.Lookup("/a")
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 200 {
				l := NewListener("192.0.2.1:4000", "player", func(error) {})
				if !m.AddListener(l) {
					t.Error("AddListener refused a listener with no limit")
					return
				}
				_ = m.ListListeners()
				m.RemoveListener(l)
			}
		})
	}
	wg.Wait()
	if m.Listeners() != 0 || len(m.ListListeners()) != 0 {
		t.Errorf("after every listener left, the mount counts %d and lists %d", m.Listeners(), len(m.ListListeners()))
	}
}
