// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package pump

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/audiofile/audiofiletest"
	"github.com/xogium/skywave/internal/auth/authtest"
	"github.com/xogium/skywave/internal/codec/mp3"
	"github.com/xogium/skywave/internal/codec/mp3/mp3test"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/observe/observetest"
)

func TestReportDrift(t *testing.T) {
	var logs bytes.Buffer
	events := &observetest.Events{}
	st := &streamer{log: slog.New(slog.NewTextHandler(&logs, nil)), driftLimit: 500, events: events, mount: "/live", remote: "192.0.2.1:5000"}
	st.reportDrift(800, 0, false)
	if logs.Len() != 0 {
		t.Errorf("a drift without an estimate was logged: %s", logs.String())
	}
	st.reportDrift(650, 12*time.Millisecond, true)
	if !strings.Contains(logs.String(), "it sends audio faster than real time, about 2.3 seconds per hour.") ||
		!strings.Contains(logs.String(), "id=SW-SOURCE-DRIFT drift_ppm=650 drift_warning_ppm=500 jitter=12ms") {
		t.Errorf("a drift of 650 ppm was logged as:\n%s", logs.String())
	}
	if got := events.Get(); len(got) != 1 || got[0].Name != observe.EventSourceDrift || got[0].Mount != "/live" ||
		observetest.Field(got[0], "remote") != "192.0.2.1:5000" || observetest.Field(got[0], "drift_ppm") != "650" || observetest.Field(got[0], "jitter") != "12ms" ||
		!strings.Contains(got[0].Message, "about 2.3 seconds per hour") {
		t.Errorf("a drift of 650 ppm sent the events %+v", got)
	}
	logs.Reset()
	st.reportDrift(700, 0, true)
	st.reportDrift(450, 0, true) // Above four fifths of the limit.
	if logs.Len() != 0 {
		t.Errorf("a drift that stayed high was logged again: %s", logs.String())
	}
	st.reportDrift(300, 0, true)
	if !strings.Contains(logs.String(), "back within drift_warning_ppm") {
		t.Errorf("the return within the limit was not logged: %s", logs.String())
	}
	logs.Reset()
	st.reportDrift(-900, 0, true)
	if !strings.Contains(logs.String(), "it sends audio slower than real time, about 3.2 seconds per hour.") {
		t.Errorf("a slow clock was logged as:\n%s", logs.String())
	}
}

// mp3Frames returns n 417-byte MPEG-1 layer III frames at 128 kbit/s and
// 44.1 kHz, about 26 ms of audio each.
func mp3Frames(n int) []byte {
	return bytes.Repeat(mp3test.Frame(1), n)
}

// burstThenPaced is a stream that sends burst at once, then a frame of
// paced every 26 ms, then ends.
type burstThenPaced struct {
	burst  []byte
	frames int
}

func (b *burstThenPaced) Read(p []byte) (int, error) {
	if len(b.burst) > 0 {
		n := copy(p, b.burst)
		b.burst = b.burst[n:]
		return n, nil
	}
	if b.frames == 0 {
		return 0, io.EOF
	}
	time.Sleep(26 * time.Millisecond)
	b.frames--
	return copy(p, mp3Frames(1)), nil
}

// runOn starts a Run for a new source on a mount whose unpaced_source is
// refuse with an allowance of one second.
func runOn(t *testing.T, burst time.Duration) *Run {
	t.Helper()
	mc := config.Mount{Path: "/relay", MountSettings: config.DefaultMountSettings()}
	mc.SourcePasswordHash = "$argon2id$v=19$m=64,t=1,p=1$c2FsdHNhbHRzYWx0c2FsdA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	mc.UnpacedSource, mc.UnpacedAllowance = config.UnpacedRefuse, config.Duration(time.Second)
	reg, err := mount.NewRegistry(mc.MountSettings, []config.Mount{mc}, 0)
	if err != nil {
		t.Fatal(err)
	}
	src, err := reg.Lookup("/relay").Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	run := New(&observe.Counters{}, observe.NoEvents{}).Start(context.Background(), Conn{
		Source: src, ContentType: "audio/mpeg", Remote: "https://example.com/live", Log: slog.New(slog.DiscardHandler), ConnectBurst: burst,
	})
	t.Cleanup(run.Close)
	return run
}

// TestMP3StreamBeginsPartway checks that the first frames of an MP3
// stream that begins partway, as a relay's does, do not refer to data
// that never came, which a listener's decoder would take from the stream
// before, with and without a de-jitter buffer.
func TestMP3StreamBeginsPartway(t *testing.T) {
	sent := audiofiletest.MP3(10)
	for _, depth := range []time.Duration{0, 50 * time.Millisecond} {
		mc := config.Mount{Path: "/live", MountSettings: config.DefaultMountSettings()}
		mc.SourcePasswordHash = authtest.Hash(t, "x")
		mc.DejitterBuffer = config.Duration(depth)
		reg, err := mount.NewRegistry(mc.MountSettings, []config.Mount{mc}, 0)
		if err != nil {
			t.Fatal(err)
		}
		src, err := reg.Lookup("/live").Attach("audio/mpeg", func(error) {})
		if err != nil {
			t.Fatal(err)
		}
		run := New(&observe.Counters{}, observe.NoEvents{}).Start(context.Background(), Conn{
			Source: src, ContentType: "audio/mpeg", Remote: "192.0.2.1:1", Log: slog.New(slog.DiscardHandler),
		})
		if err := run.Copy(bytes.NewReader(append(bytes.Clone(sent), sent[:4]...)), func(time.Time) error { return nil }, func() error { return nil }); err != nil && !errors.Is(err, io.EOF) {
			t.Fatal(err)
		}
		run.Finish(io.EOF)
		rd, _, ok := reg.Lookup("/live").Output().Join(1 << 20)
		if !ok {
			t.Fatal("the mount has no stream")
		}
		bufs, err := rd.Read(nil, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		run.Close()
		got := bytes.Join(bufs, nil)
		if len(got) != len(sent) || !mp3.Silent(got) || !mp3.Standalone(got) {
			t.Fatalf("with a de-jitter buffer of %s, the first of %d bytes still refers to data that never came", depth, len(got))
		}
		if !bytes.Equal(got[2*mp3test.FrameSize:], sent[2*mp3test.FrameSize:]) {
			t.Errorf("with a de-jitter buffer of %s, more than the first two frames was changed", depth)
		}
	}
}

// TestCloseWaitsForTakeoverReport checks that Close returns only once
// the report of a source that took a mount over has finished, so that
// none of its lines is logged after its handler returned.
func TestCloseWaitsForTakeoverReport(t *testing.T) {
	mc := config.Mount{Path: "/live", MountSettings: config.DefaultMountSettings()}
	mc.SourcePasswordHash = "$argon2id$v=19$m=64,t=1,p=1$c2FsdHNhbHRzYWx0c2FsdA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	mc.OnSourceConflict = config.ConflictReplace
	reg, err := mount.NewRegistry(mc.MountSettings, []config.Mount{mc}, 0)
	if err != nil {
		t.Fatal(err)
	}
	p := New(&observe.Counters{}, observe.NoEvents{})
	start := func() *Run {
		src, err := reg.Lookup("/live").Attach("audio/mpeg", func(error) {})
		if err != nil {
			t.Fatal(err)
		}
		return p.Start(context.Background(), Conn{Source: src, ContentType: "audio/mpeg", Remote: "192.0.2.1:5000", Log: slog.New(slog.DiscardHandler)})
	}
	first := start()
	defer first.Close()
	second := start()
	if !second.src.ReplacedAnother() {
		t.Fatal("the second source did not take the mount over")
	}
	second.Close()
	select {
	case <-second.reported:
	default:
		t.Error("Close returned while the takeover report was still running")
	}
}

// TestConnectBurst checks that audio arriving within ConnectBurst of the
// start is added to the allowance rather than refused, and that the
// same burst is refused without it.
func TestConnectBurst(t *testing.T) {
	noDeadline := func(time.Time) error { return nil }
	// Three seconds of audio at once, three times the allowance.
	err := runOn(t, 0).Copy(&burstThenPaced{burst: mp3Frames(115)}, noDeadline, nil)
	if !errors.Is(err, errUnpaced) {
		t.Errorf("without ConnectBurst, a burst of three times the allowance ended with %v, want errUnpaced", err)
	}
	err = runOn(t, 300*time.Millisecond).Copy(&burstThenPaced{burst: mp3Frames(115), frames: 20}, noDeadline, nil)
	if !errors.Is(err, io.EOF) {
		t.Errorf("with ConnectBurst, the burst and real-time audio after it ended with %v, want the stream's end", err)
	}
	// A burst longer than maxConnectBurst adds only that much: the
	// rest counts against the allowance as any audio sent ahead.
	long := int((maxConnectBurst + 3*time.Second) / (1152 * time.Second / 44100))
	err = runOn(t, 300*time.Millisecond).Copy(&burstThenPaced{burst: mp3Frames(long), frames: 20}, noDeadline, nil)
	if !errors.Is(err, errUnpaced) {
		t.Errorf("a burst of %d frames, more than maxConnectBurst ahead, ended with %v, want errUnpaced", long, err)
	}
	// A source that keeps sending faster than real time after its burst
	// is still refused.
	run := runOn(t, 300*time.Millisecond)
	fast := &burstThenPaced{burst: mp3Frames(115)}
	err = run.Copy(io.MultiReader(fast, &slowAhead{left: 400}), noDeadline, nil)
	if !errors.Is(err, errUnpaced) {
		t.Errorf("a source that stays ahead of real time after its burst ended with %v, want errUnpaced", err)
	}
}

// slowAhead sends a frame every 5 ms, about five times real time.
type slowAhead struct{ left int }

func (s *slowAhead) Read(p []byte) (int, error) {
	if s.left == 0 {
		return 0, io.EOF
	}
	s.left--
	time.Sleep(5 * time.Millisecond)
	return copy(p, mp3Frames(1)), nil
}

// TestRunSetMetadata checks that metadata set on a Run reaches the
// mount.
func TestRunSetMetadata(t *testing.T) {
	run := runOn(t, 0)
	run.SetMetadata(meta.NewBlock("Artist - Title"))
	if got := run.src.Mount().Feed().Metadata(); got == nil || got.Title() != "Artist - Title" {
		t.Errorf("the mount's metadata is %v after SetMetadata", got)
	}
}

// TestFallbackFileMismatch checks that a source whose stream the
// mount's fallback file cannot continue is warned about once, as soon
// as its format is known, and one that matches is not.
func TestFallbackFileMismatch(t *testing.T) {
	file := filepath.Join(t.TempDir(), "back.mp3")
	if err := os.WriteFile(file, mp3Frames(50), 0o600); err != nil {
		t.Fatal(err)
	}
	mc := config.Mount{Path: "/live", MountSettings: config.DefaultMountSettings(), FallbackFile: file}
	mc.SourcePasswordHash = "$argon2id$v=19$m=64,t=1,p=1$c2FsdHNhbHRzYWx0c2FsdA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	// The same frames, marked as mono.
	mono := mp3Frames(20)
	for i := 3; i < len(mono); i += mp3test.FrameSize {
		mono[i] |= 0xC0
	}
	const warning = `id=SW-FALLBACK-FILE-MISMATCH fallback_file=back.mp3 differences=`
	for _, tt := range []struct {
		name, contentType string
		data              []byte
		want              string
	}{
		{"the same format", "audio/mpeg", mp3Frames(20), ""},
		{"mono", "audio/mpeg", mono, warning + `"channels 2 instead of 1"`},
		{"a format Skywave does not split", "audio/x-other", []byte("data"), warning},
	} {
		t.Run(tt.name, func(t *testing.T) {
			reg, err := mount.NewRegistry(mc.MountSettings, []config.Mount{mc}, 0)
			if err != nil {
				t.Fatal(err)
			}
			src, err := reg.Lookup("/live").Attach(tt.contentType, func(error) {})
			if err != nil {
				t.Fatal(err)
			}
			logs := &observetest.Logs{}
			run := New(&observe.Counters{}, observe.NoEvents{}).Start(context.Background(), Conn{
				Source: src, ContentType: tt.contentType, Remote: "192.0.2.1:5000", Log: slog.New(slog.NewTextHandler(logs, nil)),
			})
			_ = run.Copy(bytes.NewReader(tt.data), func(time.Time) error { return nil }, nil) // Only what it logs counts.
			run.Close()
			got := logs.String()
			if n := strings.Count(got, "SW-FALLBACK-FILE-MISMATCH"); tt.want == "" && n != 0 || tt.want != "" && (n != 1 || !strings.Contains(got, tt.want)) {
				t.Errorf("the warning was logged %d times, want it to hold %q:\n%s", n, tt.want, got)
			}
		})
	}
}
