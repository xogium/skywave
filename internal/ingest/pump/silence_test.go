// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package pump

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/codec/flac/flactest"
	"github.com/xogium/skywave/internal/codec/mp3/mp3test"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/observe/observetest"
)

func TestAddSilence(t *testing.T) {
	var logs bytes.Buffer
	events := &observetest.Events{}
	st := &streamer{log: slog.New(slog.NewTextHandler(&logs, nil)), silenceLimit: 30 * time.Second, events: events, mount: "/live", remote: "192.0.2.1:5000"}
	st.addSilence(true, 29*48000, 48000)
	if logs.Len() != 0 || st.silence != 29*time.Second {
		t.Fatalf("29 s of silence, under the limit, gave a run of %s and logged: %s", st.silence, logs.String())
	}
	st.addSilence(true, 0, 48000) // A unit with no audio.
	st.addSilence(false, 0, 0)
	if st.silence != 29*time.Second {
		t.Fatalf("units without audio changed the run to %s", st.silence)
	}
	st.addSilence(true, 48000, 48000)
	if !strings.Contains(logs.String(), "id=SW-SOURCE-SILENCE silence=30s silence_warning=30s") {
		t.Errorf("30 s of silence was logged as:\n%s", logs.String())
	}
	if got := events.Get(); len(got) != 1 || got[0].Name != observe.EventSourceSilent || got[0].Mount != "/live" ||
		observetest.Field(got[0], "remote") != "192.0.2.1:5000" || observetest.Field(got[0], "silence") != "30s" {
		t.Errorf("30 s of silence sent the events %+v", got)
	}
	logs.Reset()
	st.addSilence(true, 10*44100, 44100) // The rate may change within a run.
	if logs.Len() != 0 || st.silence != 40*time.Second {
		t.Errorf("more silence after the warning gave a run of %s and logged: %s", st.silence, logs.String())
	}
	st.addSilence(false, 1152, 44100)
	if !strings.Contains(logs.String(), "no longer silent, after 40s of digital silence.") || st.silence != 0 {
		t.Errorf("the end of the silence left a run of %s and was logged as:\n%s", st.silence, logs.String())
	}
	if got := events.Get(); len(got) != 2 || got[1].Name != observe.EventSourceAudible || observetest.Field(got[1], "silence") != "40s" {
		t.Errorf("the end of the silence sent the events %+v", got)
	}
	logs.Reset()
	st.addSilence(true, 5*48000, 48000)
	st.addSilence(false, 1152, 44100)
	if logs.Len() != 0 || len(events.Get()) != 2 {
		t.Errorf("a short silence, never warned about, was reported: %s", logs.String())
	}
}

func TestAddSilenceOff(t *testing.T) {
	var logs bytes.Buffer
	st := &streamer{log: slog.New(slog.NewTextHandler(&logs, nil)), events: &observetest.Events{}}
	st.addSilence(true, 3600*48000, 48000)
	if logs.Len() != 0 || st.silence != time.Hour {
		t.Errorf("with silence_warning off, an hour of silence gave a run of %s and logged: %s", st.silence, logs.String())
	}
}

// silenceRun starts a Run on a new mount whose silence_warning is one
// second, for a source of contentType, and returns it with its events
// and logs.
func silenceRun(t *testing.T, contentType string) (*Run, *observetest.Events, *bytes.Buffer) {
	t.Helper()
	mc := config.Mount{Path: "/live", MountSettings: config.DefaultMountSettings()}
	mc.SourcePasswordHash = "$argon2id$v=19$m=64,t=1,p=1$c2FsdHNhbHRzYWx0c2FsdA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	mc.SilenceWarning = config.Duration(time.Second)
	reg, err := mount.NewRegistry(mc.MountSettings, []config.Mount{mc}, 0)
	if err != nil {
		t.Fatal(err)
	}
	src, err := reg.Lookup("/live").Attach(contentType, func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	events := &observetest.Events{}
	logs := &bytes.Buffer{}
	run := New(&observe.Counters{}, events).Start(context.Background(), Conn{
		Source: src, ContentType: contentType, Remote: "192.0.2.1:5000", Log: slog.New(slog.NewTextHandler(logs, nil)),
	})
	t.Cleanup(run.Close)
	return run, events, logs
}

// eventNames returns the names of events, in order.
func eventNames(events []observe.Event) []string {
	var names []string
	for _, e := range events {
		names = append(names, e.Name)
	}
	return names
}

// TestCopyWarnsOfSilence checks, through a whole MP3 stream, that the
// pump finds silent frames with the format's check, warns once the run
// passes silence_warning, and says when audio returns.
func TestCopyWarnsOfSilence(t *testing.T) {
	run, events, logs := silenceRun(t, "audio/mpeg")
	// 2 s of silence, the 46th frame passing 1 s, then audio. The
	// splitter needs the next frame's header to end a frame, so one more
	// frame of audio follows the one that ends the silence.
	var stream []byte
	stream = append(stream, bytes.Repeat(mp3test.Frame(0), 77)...)
	stream = append(stream, bytes.Repeat(mp3test.Frame(1), 3)...)
	err := run.Copy(bytes.NewReader(stream), func(time.Time) error { return nil }, nil)
	if !errors.Is(err, io.EOF) {
		t.Fatalf("Copy = %v, want the stream's end", err)
	}
	want := []string{observe.EventSourceConnected, observe.EventSourceSilent, observe.EventSourceAudible}
	if got := eventNames(events.Get()); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("events = %v, want %v", got, want)
	}
	if !strings.Contains(logs.String(), "id=SW-SOURCE-SILENCE") || !strings.Contains(logs.String(), "after 2s of digital silence") {
		t.Errorf("logs:\n%s", logs.String())
	}
}

// TestCopyWarnsOfFLACSilence checks the same through native FLAC, whose
// tracker tells silence, and that the warning stands at the stream's
// end, which the log line saying so reports.
func TestCopyWarnsOfFLACSilence(t *testing.T) {
	run, events, logs := silenceRun(t, "audio/flac")
	stream := append([]byte("fLaC"), flactest.StreamInfo(true)...)
	// Fifteen frames of 4096 samples at 44.1 kHz, 1.4 s; a frame whose
	// 7 payload bytes are zero is silent in 16-bit left/side stereo.
	for i := range 15 {
		stream = append(stream, flactest.Frame(byte(i), 7, 0)...)
	}
	err := run.Copy(bytes.NewReader(stream), func(time.Time) error { return nil }, nil)
	if !errors.Is(err, io.EOF) {
		t.Fatalf("Copy = %v, want the stream's end", err)
	}
	run.Finish(err)
	want := []string{observe.EventSourceConnected, observe.EventSourceSilent, observe.EventSourceEnded}
	if got := eventNames(events.Get()); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("events = %v, want %v", got, want)
	}
	// The line saying the stream ended gives the silence, counted in
	// audio, last; its other fields depend on the clock.
	ended := false
	for line := range strings.Lines(logs.String()) {
		ended = ended || strings.Contains(line, "The source ended its stream.") && strings.HasSuffix(line, " silence=1.3s\n")
	}
	if !strings.Contains(logs.String(), "id=SW-SOURCE-SILENCE") || !ended {
		t.Errorf("logs:\n%s", logs.String())
	}
}
