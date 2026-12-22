// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"fmt"
	"runtime/debug"
	"slices"

	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/ingest/srt"
	"github.com/xogium/skywave/internal/observe"
)

// listenSRT binds the address of each table in tables. If one fails,
// those already bound are closed and the error names the address.
func (s *Server) listenSRT(tables []config.SRT) ([]*srt.Listener, error) {
	bound := make([]*srt.Listener, 0, len(tables))
	for _, t := range tables {
		l, err := s.srt.Listen(t.Address, t.Latency.Std())
		if err != nil {
			for _, open := range bound {
				open.Close()
			}
			return nil, &ListenError{Address: t.Address, Err: err}
		}
		bound = append(bound, l)
	}
	return bound, nil
}

// serveSRT starts the accept loop of l, whose sources end when Run's
// context ends. Each source streams on a goroutine that shutdown waits for like
// a request handler; a panic there is logged and ends only that source.
func (r *running) serveSRT(s *Server, l *srt.Listener) {
	s.log.Info("Taking SRT sources.", "address", l.Addr().String(), "latency", l.Latency())
	r.srt = append(r.srt, l)
	start := func(run func()) {
		s.handlers.Go(func() {
			defer func() {
				if v := recover(); v != nil {
					s.log.Error("The handler of an SRT source panicked; its connection was closed.",
						observe.ID("SW-HTTP-PANIC"), "address", l.Address(),
						"panic", fmt.Sprint(v), "stack", string(debug.Stack()))
				}
			}()
			run()
		})
	}
	r.serving.Go(func() { l.Serve(r.ctx, start) })
}

// closeSRT closes every SRT address, ending the sources they serve.
func (r *running) closeSRT() {
	for _, l := range r.srt {
		l.Close()
	}
	r.srt = nil
}

// prepareSRT readies the SRT addresses of a reload to tables: it binds
// each address that has no open listener, and makes a listener retired
// by an earlier reload take sources again when its address is listed
// once more. On error it undoes what it did, so the running addresses
// stay as they were.
func (r *running) prepareSRT(s *Server, tables []config.SRT) (added []*srt.Listener, err error) {
	var add []config.SRT
	var revived []*srt.Listener
	for _, t := range tables {
		i := slices.IndexFunc(r.srt, func(l *srt.Listener) bool { return l.Address() == t.Address && !l.Closed() })
		listed := slices.ContainsFunc(r.srtTables, func(o config.SRT) bool { return o.Address == t.Address })
		switch {
		case i < 0:
			add = append(add, t)
		case !listed && r.srt[i].Unretire():
			revived = append(revived, r.srt[i])
		case !listed:
			add = append(add, t) // It closed meanwhile.
		}
	}
	added, err = s.listenSRT(add)
	if err != nil {
		for _, l := range revived {
			l.Retire()
		}
		return nil, err
	}
	for _, l := range revived {
		s.log.Info("An SRT address listed again takes new sources again.", "address", l.Address())
	}
	return added, nil
}

// applySRT applies a reload to tables, with the listeners prepareSRT
// added; it cannot fail. Addresses no longer listed stop taking sources
// and close once their sources have ended, and a changed latency waits
// until the address is bound again: applySRT returns the addresses whose
// latency does.
func (r *running) applySRT(s *Server, tables []config.SRT, added []*srt.Listener) (pending []string) {
	keep := r.srt[:0]
	for _, l := range r.srt {
		if l.Closed() {
			continue
		}
		keep = append(keep, l)
		i := slices.IndexFunc(tables, func(t config.SRT) bool { return t.Address == l.Address() })
		switch {
		case i < 0:
			if slices.ContainsFunc(r.srtTables, func(t config.SRT) bool { return t.Address == l.Address() }) {
				l.Retire()
				s.log.Info("Stopped taking new SRT sources on an address removed from the configuration; it closes once its connected sources end.", "address", l.Address())
			}
		case tables[i].Latency.Std() != l.Latency():
			s.log.Info("The SRT address keeps its latency until it is bound again, at the next start; the new latency is pending.",
				"address", l.Address(), "latency", l.Latency(), "pending_latency", tables[i].Latency.Std())
			pending = append(pending, l.Address())
		}
	}
	clear(r.srt[len(keep):])
	r.srt = keep
	for _, l := range added {
		r.serveSRT(s, l)
	}
	r.srtTables = slices.Clone(tables)
	return pending
}
