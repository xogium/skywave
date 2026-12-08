// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package meta

import (
	"sync"
	"time"
)

// MaxHistory is the most entries a History may keep.
const MaxHistory = 100

// Entry is one state of a mount's metadata and when listeners began to
// receive it.
type Entry struct {
	Block *Block
	At    time.Time
}

// History keeps the last few distinct states of a mount's metadata. It
// is safe for concurrent use.
type History struct {
	mu   sync.Mutex
	size int
	// entries holds the kept entries, oldest first.
	entries []Entry
}

// NewHistory returns a History that keeps size entries, at most
// MaxHistory; 0 keeps none.
func NewHistory(size int) *History {
	h := &History{}
	h.SetSize(size)
	return h
}

// SetSize changes how many entries h keeps, dropping the oldest when
// there are more.
func (h *History) SetSize(size int) {
	size = min(max(size, 0), MaxHistory)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.size = size
	h.trim()
}

// Record adds b, which listeners began to receive at, unless b is nil
// or holds what the newest entry holds.
func (h *History) Record(b *Block, at time.Time) {
	if b == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.size == 0 {
		return
	}
	if n := len(h.entries); n > 0 && h.entries[n-1].Block.Equal(b) {
		return
	}
	h.entries = append(h.entries, Entry{Block: b, At: at})
	h.trim()
}

// trim drops the oldest entries beyond size. h.mu is held.
func (h *History) trim() {
	if extra := len(h.entries) - h.size; extra > 0 {
		n := copy(h.entries, h.entries[extra:])
		clear(h.entries[n:])
		h.entries = h.entries[:n]
	}
}

// Entries returns the kept entries, newest first.
func (h *History) Entries() []Entry {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]Entry, len(h.entries))
	for i, e := range h.entries {
		out[len(out)-1-i] = e
	}
	return out
}
