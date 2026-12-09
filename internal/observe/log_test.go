// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package observe

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

// fixedTime is the timestamp given to test records.
var fixedTime = time.Date(2026, 1, 2, 15, 4, 5, 123_000_000, time.UTC)

func record(level slog.Level, msg string, attrs ...slog.Attr) slog.Record {
	r := slog.NewRecord(fixedTime, level, msg, 0)
	r.AddAttrs(attrs...)
	return r
}

func TestTextHandlerFormat(t *testing.T) {
	tests := []struct {
		name  string
		setup func(slog.Handler) slog.Handler
		rec   slog.Record
		want  string
	}{
		{
			name: "message and fields",
			rec:  record(slog.LevelInfo, "Listening for connections.", slog.String("address", "192.0.2.1:8000"), slog.Int("count", 3)),
			want: "2026-01-02T15:04:05.123Z INFO Listening for connections. address=192.0.2.1:8000 count=3\n",
		},
		{
			name: "values that need quoting",
			rec:  record(slog.LevelWarn, "Something odd.", slog.String("a", "two words"), slog.String("b", ""), slog.String("c", `x="y"`), slog.String("d", "tab\there")),
			want: "2026-01-02T15:04:05.123Z WARN Something odd. a=\"two words\" b=\"\" c=\"x=\\\"y\\\"\" d=\"tab\\there\"\n",
		},
		{
			name: "message ID, duration and error",
			rec:  record(slog.LevelError, "It failed.", ID("SW-TEST-FAIL"), slog.Duration("after", 1500*time.Millisecond), slog.Any("error", context.Canceled)),
			want: "2026-01-02T15:04:05.123Z ERROR It failed. id=SW-TEST-FAIL after=1.5s error=\"context canceled\"\n",
		},
		{
			name:  "attributes from WithAttrs come first",
			setup: func(h slog.Handler) slog.Handler { return h.WithAttrs([]slog.Attr{slog.String("conn", "c1")}) },
			rec:   record(slog.LevelInfo, "Hello.", slog.Int("n", 1)),
			want:  "2026-01-02T15:04:05.123Z INFO Hello. conn=c1 n=1\n",
		},
		{
			name: "groups become dotted keys",
			setup: func(h slog.Handler) slog.Handler {
				return h.WithGroup("req").WithAttrs([]slog.Attr{slog.String("method", "GET")}).WithGroup("")
			},
			rec:  record(slog.LevelInfo, "Request.", slog.Group("peer", slog.String("ip", "192.0.2.7")), slog.Group("", slog.Int("inline", 1)), slog.Group("empty")),
			want: "2026-01-02T15:04:05.123Z INFO Request. req.method=GET req.peer.ip=192.0.2.7 req.inline=1\n",
		},
		{
			name: "zero time is left out",
			rec:  slog.NewRecord(time.Time{}, slog.LevelInfo, "No time.", 0),
			want: "INFO No time.\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			var h slog.Handler = NewTextHandler(&buf, nil)
			if tt.setup != nil {
				h = tt.setup(h)
			}
			if err := h.Handle(context.Background(), tt.rec); err != nil {
				t.Fatal(err)
			}
			if got := buf.String(); got != tt.want {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
		})
	}
}

func TestTextHandlerLevel(t *testing.T) {
	h := NewTextHandler(&bytes.Buffer{}, &slog.HandlerOptions{Level: slog.LevelWarn})
	if h.Enabled(context.Background(), slog.LevelInfo) {
		t.Error("Info is enabled at threshold Warn")
	}
	if !h.Enabled(context.Background(), slog.LevelError) {
		t.Error("Error is disabled at threshold Warn")
	}
	if NewTextHandler(&bytes.Buffer{}, nil).Enabled(context.Background(), slog.LevelDebug) {
		t.Error("Debug is enabled by default")
	}
}

// TestTextHandlerConcurrent checks under the race detector that lines from
// many goroutines are written whole.
func TestTextHandlerConcurrent(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(NewTextHandler(&buf, nil))
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			l := logger.With("worker", i)
			for range 100 {
				l.Info("Tick.")
			}
		})
	}
	wg.Wait()
	lines := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	if len(lines) != 1600 {
		t.Fatalf("got %d lines, want 1600", len(lines))
	}
	for _, line := range lines {
		if !strings.Contains(line, " INFO Tick. worker=") {
			t.Fatalf("malformed line %q", line)
		}
	}
}

func TestNewLoggerJSON(t *testing.T) {
	var buf bytes.Buffer
	logger := NewLogger(&buf, Options{Level: slog.LevelInfo, JSON: true})
	logger.Debug("Hidden.")
	logger.Warn("Visible.", ID("SW-TEST-WARN"), slog.Duration("after", 1500*time.Millisecond),
		slog.Time("at", time.Date(2026, 1, 2, 16, 4, 5, 0, time.FixedZone("CET", 3600))))
	var got map[string]any
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("output %q is not one JSON object: %v", buf.String(), err)
	}
	if got["msg"] != "Visible." || got["level"] != "WARN" || got[IDKey] != "SW-TEST-WARN" {
		t.Errorf("JSON line = %v", got)
	}
	if got["after"] != "1.5s" || got["at"] != "2026-01-02T15:04:05Z" {
		t.Errorf("after = %v and at = %v, want \"1.5s\" and \"2026-01-02T15:04:05Z\"", got["after"], got["at"])
	}
	if ts, _ := got["time"].(string); !strings.HasSuffix(ts, "Z") {
		t.Errorf("time = %q, want a UTC timestamp", ts)
	}
}

func TestNewLoggerText(t *testing.T) {
	var buf bytes.Buffer
	NewLogger(&buf, Options{Level: slog.LevelDebug}).Debug("Shown.")
	if !strings.Contains(buf.String(), " DEBUG Shown.\n") {
		t.Errorf("text output = %q", buf.String())
	}
}

func TestMessageID(t *testing.T) {
	if got, want := NewMessageID("SW-TEST-ID").Attr(), ID("SW-TEST-ID"); !got.Equal(want) {
		t.Errorf("NewMessageID(...).Attr() = %v, want %v", got, want)
	}
}

// TestLogEscaping checks that a value from a client, such as a user
// agent or a title, cannot forge log lines or hide what it says: line
// breaks, terminal escape sequences and right-to-left overrides are
// written escaped, and each record stays on one line, in both formats.
func TestLogEscaping(t *testing.T) {
	const hostile = "player\nINFO forged line\r\x1b[2Jcleared\u202egnp.exe\x00"
	for _, format := range []string{"text", "json"} {
		t.Run(format, func(t *testing.T) {
			var buf bytes.Buffer
			log := NewLogger(&buf, Options{JSON: format == "json"})
			log.Info("A listener connected.", "user_agent", hostile)
			out := buf.String()
			if strings.Count(out, "\n") != 1 || !strings.HasSuffix(out, "\n") {
				t.Fatalf("the record does not take exactly one line:\n%q", out)
			}
			for _, raw := range []string{"\r", "\x1b", "\x00"} {
				if strings.Contains(out, raw) {
					t.Errorf("the record holds %q unescaped: %q", raw, out)
				}
			}
			if format == "text" && strings.Contains(out, "\u202e") {
				t.Errorf("the text record holds a right-to-left override unescaped: %q", out)
			}
		})
	}
}
