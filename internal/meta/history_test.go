// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package meta

import (
	"testing"
	"time"
)

// titles returns the songs of entries, in order.
func titles(entries []Entry) []string {
	var out []string
	for _, e := range entries {
		out = append(out, e.Block.Title())
	}
	return out
}

func TestHistory(t *testing.T) {
	h := NewHistory(3)
	at := time.Unix(1700000000, 0)
	a, b := NewBlock("A"), NewBlock("B")
	h.Record(nil, at)
	h.Record(a, at)
	h.Record(NewBlock("A"), at.Add(time.Second)) // The same as the newest: not recorded.
	h.Record(b, at.Add(2*time.Second))
	h.Record(a, at.Add(3*time.Second)) // Back to A: recorded again.
	h.Record(NewBlock("C"), at.Add(4*time.Second))
	got := h.Entries()
	if want := []string{"C", "A", "B"}; len(got) != 3 || titles(got)[0] != want[0] || titles(got)[1] != want[1] || titles(got)[2] != want[2] {
		t.Fatalf("entries = %v, want %v, newest first and at most 3", titles(got), want)
	}
	if !got[1].At.Equal(at.Add(3 * time.Second)) {
		t.Errorf("the second entry was recorded at %s, want when A came back", got[1].At)
	}
	h.SetSize(1)
	if got := titles(h.Entries()); len(got) != 1 || got[0] != "C" {
		t.Errorf("after shrinking to 1, entries = %v, want only the newest", got)
	}
	h.SetSize(0)
	h.Record(NewBlock("D"), at)
	if got := h.Entries(); len(got) != 0 {
		t.Errorf("a history of size 0 kept %v", titles(got))
	}
	h.SetSize(MaxHistory + 50)
	for i := range MaxHistory + 10 {
		h.Record(NewBlock(string(rune('a'+i%26))+time.Duration(i).String()), at)
	}
	if n := len(h.Entries()); n != MaxHistory {
		t.Errorf("a history asked for more than MaxHistory kept %d entries, want %d", n, MaxHistory)
	}
}
