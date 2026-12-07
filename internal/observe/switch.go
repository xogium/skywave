// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package observe

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"sync/atomic"
)

// Switch writes log lines in a format and at a level that can be changed
// while loggers made from it, and loggers derived from those with With
// or WithGroup, are in use. Each switches at its next line.
type Switch struct {
	w     io.Writer
	state atomic.Pointer[switchState]
}

// switchState is one setting of a Switch: the handler that NewLogger
// would use with those options.
type switchState struct {
	h slog.Handler
}

// NewSwitch returns a Switch writing to w in the format opts selects.
func NewSwitch(w io.Writer, opts Options) *Switch {
	s := &Switch{w: w}
	s.Set(opts)
	return s
}

// Set changes the format and level of every logger made from s.
func (s *Switch) Set(opts Options) {
	s.state.Store(&switchState{h: NewLogger(s.w, opts).Handler()})
}

// Logger returns a logger writing through s.
func (s *Switch) Logger() *slog.Logger {
	return slog.New(&switchHandler{sw: s})
}

// switchHandler is a handler of a Switch, with the attributes and groups
// added to it. It builds the handler of the Switch's current state with
// them once per state, on first use.
type switchHandler struct {
	sw *Switch
	// derive holds the WithAttrs and WithGroup calls made to reach this
	// handler, applied in order.
	derive []func(slog.Handler) slog.Handler
	cache  atomic.Pointer[switchCache]
}

// switchCache is the handler built for one state of the Switch.
type switchCache struct {
	state *switchState
	h     slog.Handler
}

// current returns the handler for the Switch's current state.
func (h *switchHandler) current() slog.Handler {
	st := h.sw.state.Load()
	if c := h.cache.Load(); c != nil && c.state == st {
		return c.h
	}
	built := st.h
	for _, d := range h.derive {
		built = d(built)
	}
	h.cache.Store(&switchCache{state: st, h: built})
	return built
}

// Enabled reports whether the current state writes lines at level l.
func (h *switchHandler) Enabled(ctx context.Context, l slog.Level) bool {
	return h.current().Enabled(ctx, l)
}

// Handle writes r in the current state's format.
func (h *switchHandler) Handle(ctx context.Context, r slog.Record) error {
	return h.current().Handle(ctx, r)
}

// WithAttrs returns a handler that adds attrs to every line.
func (h *switchHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return h.with(func(base slog.Handler) slog.Handler { return base.WithAttrs(attrs) })
}

// WithGroup returns a handler that puts later attributes in group name.
func (h *switchHandler) WithGroup(name string) slog.Handler {
	return h.with(func(base slog.Handler) slog.Handler { return base.WithGroup(name) })
}

// with returns a handler deriving from h with d added.
func (h *switchHandler) with(d func(slog.Handler) slog.Handler) slog.Handler {
	return &switchHandler{sw: h.sw, derive: append(slices.Clip(h.derive), d)}
}
