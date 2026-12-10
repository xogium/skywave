// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package observetest records what code under test logs and the events
// it emits, for tests to check.
package observetest

import (
	"bytes"
	"slices"
	"sync"

	"github.com/xogium/skywave/internal/observe"
)

// Logs is a log destination that goroutines may write to while a test
// reads it. The zero value is ready to use.
type Logs struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write appends p to the logs.
func (l *Logs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// String returns everything written so far.
func (l *Logs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// Events is an observe.Emitter that records the events it receives. The
// zero value is ready to use.
type Events struct {
	mu     sync.Mutex
	events []observe.Event
}

// Emit records e.
func (r *Events) Emit(e observe.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
}

// Get returns the events received so far, oldest first.
func (r *Events) Get() []observe.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.events)
}

// Has reports whether an event named name was received that carries
// every field in want.
func (r *Events) Has(name string, want ...observe.Field) bool {
	for _, e := range r.Get() {
		if e.Name == name && hasFields(e, want) {
			return true
		}
	}
	return false
}

// hasFields reports whether e carries every field in want.
func hasFields(e observe.Event, want []observe.Field) bool {
	for _, w := range want {
		if Field(e, w.Name) != w.Value {
			return false
		}
	}
	return true
}

// Field returns the value of e's field name, or "" if e has none.
func Field(e observe.Event, name string) string {
	for _, f := range e.Fields {
		if f.Name == name {
			return f.Value
		}
	}
	return ""
}
