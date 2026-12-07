// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package observe sets up Skywave's logging.
//
// The default text format writes one line per event: a UTC timestamp, the
// level, the message as a complete sentence, then key=value fields. The
// JSON format writes one JSON object per line using log/slog's JSON
// handler, with UTC times and durations as strings. Warnings and errors carry a stable message ID in the id field,
// documented in docs/troubleshooting.md.
package observe

import (
	"context"
	"io"
	"log/slog"
	"strconv"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// IDKey is the attribute key that holds a log line's message ID.
const IDKey = "id"

// ID returns the attribute carrying a message ID such as SW-SERVE-LISTEN.
func ID(id string) slog.Attr {
	return slog.String(IDKey, id)
}

// MessageID holds a message ID for code that logs on a caller's behalf,
// such as a helper shared by two packages whose warnings have different
// IDs. Only NewMessageID makes a valid one; like ID, it must be called
// with a string literal, so that the documentation check can read it.
type MessageID struct {
	id string
}

// NewMessageID returns a MessageID for id, such as SW-SOURCE-AUTH-FAILED.
func NewMessageID(id string) MessageID {
	return MessageID{id: id}
}

// Attr returns the attribute carrying the message ID, as ID does.
func (m MessageID) Attr() slog.Attr {
	return slog.String(IDKey, m.id)
}

// Options selects the format and threshold of a logger.
type Options struct {
	// Level is the least severe level written.
	Level slog.Level
	// JSON selects JSON lines instead of the text format.
	JSON bool
}

// NewLogger returns a logger writing to w in the format opts selects.
func NewLogger(w io.Writer, opts Options) *slog.Logger {
	ho := &slog.HandlerOptions{Level: opts.Level}
	if opts.JSON {
		ho.ReplaceAttr = jsonAttr
		return slog.New(slog.NewJSONHandler(w, ho))
	}
	return slog.New(NewTextHandler(w, ho))
}

// jsonAttr writes times in UTC and durations as strings such as "1.5s",
// matching the text format, instead of local times and nanosecond counts.
func jsonAttr(_ []string, a slog.Attr) slog.Attr {
	switch a.Value.Kind() {
	case slog.KindTime:
		a.Value = slog.TimeValue(a.Value.Time().UTC())
	case slog.KindDuration:
		a.Value = slog.StringValue(a.Value.Duration().String())
	}
	return a
}

// TextHandler is a slog.Handler writing Skywave's readable text format:
//
//	2026-01-02T15:04:05.000Z INFO Listening for connections. address=192.0.2.1:8000
//
// It is safe for concurrent use.
type TextHandler struct {
	mu     *sync.Mutex
	w      io.Writer
	level  slog.Leveler
	attrs  []byte // Pre-formatted attributes added by WithAttrs.
	prefix string // Dotted group prefix for later attributes.
}

// NewTextHandler returns a TextHandler writing to w. A nil opts writes
// every level from Info up.
func NewTextHandler(w io.Writer, opts *slog.HandlerOptions) *TextHandler {
	h := &TextHandler{mu: new(sync.Mutex), w: w, level: slog.LevelInfo}
	if opts != nil && opts.Level != nil {
		h.level = opts.Level
	}
	return h
}

// Enabled reports whether records at level l are written.
func (h *TextHandler) Enabled(_ context.Context, l slog.Level) bool {
	return l >= h.level.Level()
}

// Handle formats r as one line and writes it.
func (h *TextHandler) Handle(_ context.Context, r slog.Record) error {
	buf := make([]byte, 0, 256)
	if !r.Time.IsZero() {
		buf = r.Time.UTC().AppendFormat(buf, "2006-01-02T15:04:05.000Z07:00")
		buf = append(buf, ' ')
	}
	buf = append(buf, r.Level.String()...)
	buf = append(buf, ' ')
	buf = append(buf, r.Message...)
	buf = append(buf, h.attrs...)
	r.Attrs(func(a slog.Attr) bool {
		buf = appendAttr(buf, h.prefix, a)
		return true
	})
	buf = append(buf, '\n')
	h.mu.Lock()
	defer h.mu.Unlock()
	_, err := h.w.Write(buf)
	return err
}

// WithAttrs returns a handler that adds attrs to every line.
func (h *TextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	h2 := *h
	h2.attrs = append([]byte(nil), h.attrs...)
	for _, a := range attrs {
		h2.attrs = appendAttr(h2.attrs, h.prefix, a)
	}
	return &h2
}

// WithGroup returns a handler that prefixes later attribute keys with name.
func (h *TextHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	h2 := *h
	h2.prefix = h.prefix + name + "."
	return &h2
}

// appendAttr appends " key=value" for a, expanding groups into dotted keys.
func appendAttr(buf []byte, prefix string, a slog.Attr) []byte {
	a.Value = a.Value.Resolve()
	if a.Equal(slog.Attr{}) {
		return buf
	}
	if a.Value.Kind() == slog.KindGroup {
		group := prefix
		if a.Key != "" {
			group += a.Key + "."
		}
		for _, ga := range a.Value.Group() {
			buf = appendAttr(buf, group, ga)
		}
		return buf
	}
	buf = append(buf, ' ')
	buf = append(buf, prefix...)
	buf = append(buf, a.Key...)
	buf = append(buf, '=')
	var s string
	switch a.Value.Kind() {
	case slog.KindTime:
		s = a.Value.Time().UTC().Format(time.RFC3339Nano)
	case slog.KindDuration:
		s = a.Value.Duration().String()
	default:
		s = a.Value.String()
	}
	if needsQuoting(s) {
		return strconv.AppendQuote(buf, s)
	}
	return append(buf, s...)
}

// needsQuoting reports whether a value must be quoted to stay one token.
func needsQuoting(s string) bool {
	if s == "" {
		return true
	}
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			return true
		}
		if r == '=' || r == '"' || unicode.IsSpace(r) || !unicode.IsPrint(r) {
			return true
		}
		i += size
	}
	return false
}
