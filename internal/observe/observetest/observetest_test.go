// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package observetest

import (
	"fmt"
	"sync"
	"testing"

	"github.com/xogium/skywave/internal/observe"
)

func TestLogsConcurrent(t *testing.T) {
	var l Logs
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Go(func() {
			if _, err := fmt.Fprintf(&l, "%d\n", i); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := len(l.String()); n != 20 {
		t.Errorf("the logs hold %d bytes, want 20", n)
	}
}

func TestEvents(t *testing.T) {
	var r Events
	r.Emit(observe.Event{Name: "a", Fields: []observe.Field{{Name: "reason", Value: "x"}}})
	r.Emit(observe.Event{Name: "b"})
	if got := r.Get(); len(got) != 2 || got[0].Name != "a" || got[1].Name != "b" {
		t.Errorf("Get = %+v", got)
	}
	if !r.Has("a") || !r.Has("a", observe.Field{Name: "reason", Value: "x"}) {
		t.Error("Has missed event a")
	}
	if r.Has("a", observe.Field{Name: "reason", Value: "y"}) || r.Has("c") {
		t.Error("Has found an event that was not emitted")
	}
	if v := Field(r.Get()[0], "reason"); v != "x" {
		t.Errorf("Field = %q", v)
	}
}
