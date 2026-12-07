// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package observe

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"
)

func TestSwitch(t *testing.T) {
	var buf bytes.Buffer
	sw := NewSwitch(&buf, Options{Level: slog.LevelInfo})
	log := sw.Logger().With("mount", "/live").WithGroup("source").With("remote", "192.0.2.1:5000")

	log.Debug("Not written at info level.")
	log.Info("In text.")
	if out := buf.String(); strings.Contains(out, "Not written") || !strings.Contains(out, "INFO In text. mount=/live source.remote=192.0.2.1:5000") {
		t.Fatalf("text output = %q", out)
	}

	buf.Reset()
	sw.Set(Options{Level: slog.LevelDebug, JSON: true})
	log.Debug("In JSON.")
	var line struct {
		Msg    string `json:"msg"`
		Mount  string `json:"mount"`
		Source struct {
			Remote string `json:"remote"`
		} `json:"source"`
	}
	if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
		t.Fatalf("after the switch, %q is not JSON: %v", buf.String(), err)
	}
	if line.Msg != "In JSON." || line.Mount != "/live" || line.Source.Remote != "192.0.2.1:5000" {
		t.Errorf("JSON line = %+v", line)
	}

	buf.Reset()
	sw.Set(Options{Level: slog.LevelWarn})
	log.Info("Not written at warn level.")
	if buf.Len() != 0 {
		t.Errorf("an info line was written at warn level: %q", buf.String())
	}
}

// syncWriter serializes writes, as an *os.File's are.
type syncWriter struct {
	mu sync.Mutex
	n  int
}

func (w *syncWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.n++
	return len(p), nil
}

func TestSwitchConcurrent(t *testing.T) {
	w := &syncWriter{}
	sw := NewSwitch(w, Options{Level: slog.LevelInfo})
	log := sw.Logger().With("k", "v")
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for i := range 200 {
				log.Info("A line.", "i", i)
			}
		})
	}
	for i := range 50 {
		sw.Set(Options{Level: slog.LevelInfo, JSON: i%2 == 0})
	}
	wg.Wait()
	if w.n != 800 {
		t.Errorf("%d lines written, want 800", w.n)
	}
}
