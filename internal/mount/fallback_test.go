// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package mount

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/audiofile"
	"github.com/xogium/skywave/internal/audiofile/audiofiletest"
	"github.com/xogium/skywave/internal/codec/mp3"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/eventually"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/observe/observetest"
	"github.com/xogium/skywave/internal/stream"
)

// fallbackRegistry returns a started registry of the listed mounts, each
// given as its path and fallback, with a reconnect grace time of 0, where
// mounts may also be created on the fly, and its logs.
func fallbackRegistry(t *testing.T, listed ...[2]string) (*Registry, *observetest.Logs) {
	t.Helper()
	return fallbackRegistryWith(t, func(*config.Mount) {}, listed...)
}

// fallbackRegistryWith is fallbackRegistry with each mount's settings
// changed by set.
func fallbackRegistryWith(t *testing.T, set func(*config.Mount), listed ...[2]string) (*Registry, *observetest.Logs) {
	t.Helper()
	var mounts []config.Mount
	for _, l := range listed {
		mc := testMount(l[0])
		mc.Fallback = l[1]
		set(&mc)
		mounts = append(mounts, mc)
	}
	reg, err := NewRegistry(testMount("").MountSettings, mounts, 4)
	if err != nil {
		t.Fatal(err)
	}
	logs := &observetest.Logs{}
	ctx, cancel := context.WithCancel(context.Background())
	reg.Start(ctx, slog.New(slog.NewTextHandler(logs, nil)), &observetest.Events{})
	t.Cleanup(func() {
		cancel()
		reg.Wait()
	})
	return reg, logs
}

// fallbackEvents returns the fallback events reg has sent, as
// "name mount reason" lines.
func fallbackEvents(reg *Registry) []string {
	var got []string
	for _, e := range reg.events.(*observetest.Events).Get() {
		line := e.Name + " " + e.Mount
		for _, f := range e.Fields {
			if f.Name == "reason" {
				line += " " + f.Value
			}
		}
		got = append(got, line)
	}
	return got
}

// reader reads a listener's stream as it arrives.
type reader struct {
	t   *testing.T
	rd  *stream.Reader
	got []byte
}

// join joins the stream m plays, waiting for one to run, running tick
// before each attempt, as until does.
func join(t *testing.T, m *Mount, tick func()) *reader {
	t.Helper()
	var rd *stream.Reader
	eventually.True(t, time.Second, "a stream to join on "+m.Path(), func() bool {
		if tick != nil {
			tick()
		}
		var ok bool
		rd, _, ok = m.Output().Join(1 << 20)
		return ok
	})
	return &reader{t: t, rd: rd}
}

// until reads until what was read ends with want, reporting whether the
// data that completed it began after a boundary. tick, when set, runs
// before each attempt: a fallback is joined at its newest data, so tests
// keep writing as a streaming source does.
func (r *reader) until(want string, tick func()) (boundary bool) {
	r.t.Helper()
	eventually.True(r.t, time.Second, "the listener to receive "+want, func() bool {
		if tick != nil {
			tick()
		}
		bufs, err := r.rd.Read(nil, 1<<20)
		if err != nil {
			r.t.Fatalf("the listener's Read = %v, after %q", err, r.got)
		}
		if len(bufs) > 0 {
			boundary = r.rd.Boundary()
		}
		r.got = append(r.got, bytes.Join(bufs, nil)...)
		return strings.HasSuffix(string(r.got), want)
	})
	return boundary
}

// writer returns a tick function that writes data through src.
func writer(src *Source, data string) func() {
	return func() { src.Write([]byte(data)) }
}

// feed attaches a source to m and writes each of chunks.
func feed(t *testing.T, m *Mount, contentType string, chunks ...string) *Source {
	t.Helper()
	src, err := m.Attach(contentType, noStop)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range chunks {
		src.Write([]byte(c))
	}
	return src
}

func TestFallbackAtStartup(t *testing.T) {
	reg, logs := fallbackRegistry(t, [2]string{"/live", "/auto"}, [2]string{"/auto", ""})
	auto := feed(t, reg.Lookup("/auto"), "audio/mpeg", "a1")
	auto.SetMetadata(meta.NewBlock("Auto title"))
	r := join(t, reg.Lookup("/live"), writer(auto, "a1"))
	r.until("a2", writer(auto, "a2"))
	if b := reg.Lookup("/live").Output().Metadata(); b == nil || b.Title() != "Auto title" {
		t.Errorf("the mount's title = %v, want the fallback's", b)
	}
	eventually.True(t, time.Second, "the switch to the fallback to be logged", func() bool {
		return strings.Contains(logs.String(), `its listeners now receive its fallback's stream." mount=/live fallback=/auto`)
	})
}

func TestFallbackSwitchAndReturn(t *testing.T) {
	reg, logs := fallbackRegistry(t, [2]string{"/live", "/auto"}, [2]string{"/auto", ""})
	t.Cleanup(func() {
		if t.Failed() {
			t.Log(logs.String())
		}
	})
	live, auto := reg.Lookup("/live"), reg.Lookup("/auto")
	// The source attaches first: /live would otherwise switch to /auto
	// as soon as /auto has a stream, and back when the source attaches.
	src := feed(t, live, "audio/mpeg", "L1")
	fb := feed(t, auto, "audio/mpeg", "a0")
	r := join(t, live, nil)
	r.until("L1", nil)

	src.Close()
	if !r.until("a1", writer(fb, "a1")) {
		t.Error("the fallback's stream did not start after a boundary")
	}

	back, err := live.Attach("audio/mpeg", noStop)
	if err != nil {
		t.Fatal(err)
	}
	if !back.Resumed() || !back.FromFallback() {
		t.Errorf("Resumed = %t, FromFallback = %t; want both", back.Resumed(), back.FromFallback())
	}
	back.Write([]byte("L2"))
	fb.Write([]byte("a2")) // No longer forwarded.
	if !r.until("L2", nil) {
		t.Error("the returning source's stream did not start after a boundary")
	}
	if strings.Contains(string(r.got), "a2") {
		t.Errorf("the listener received the fallback after the source returned: %q", r.got)
	}
	if back.Outcome() != stream.Continued {
		t.Errorf("Outcome = %v, want Continued", back.Outcome())
	}
	back.Close()
	if got, want := fallbackEvents(reg), []string{"fallback_started /live", "fallback_ended /live source"}; !slices.Equal(got, want) {
		t.Errorf("the events are %q, want %q", got, want)
	}
}

// TestFallbackPassesItsBoundaries checks that when another source takes
// the fallback mount over, the mount playing the fallback marks the
// change too, so that its listeners and HLS segments see it.
func TestFallbackPassesItsBoundaries(t *testing.T) {
	reg, _ := fallbackRegistryWith(t, func(mc *config.Mount) { mc.OnSourceConflict = config.ConflictReplace },
		[2]string{"/live", "/auto"}, [2]string{"/auto", ""})
	auto := feed(t, reg.Lookup("/auto"), "audio/mpeg", "a1")
	r := join(t, reg.Lookup("/live"), writer(auto, "a1"))
	if r.until("a2", writer(auto, "a2")) {
		t.Fatal("the fallback's own stream was marked as a new one")
	}
	other := feed(t, reg.Lookup("/auto"), "audio/mpeg")
	if !other.ReplacedAnother() {
		t.Fatal("the second source did not take /auto over")
	}
	// The new source publishes once the one it replaced has closed, as
	// its connection does when it is told to stop.
	auto.Close()
	if !r.until("b1", writer(other, "b1")) {
		t.Error("the fallback's new source did not start after a boundary on the mount playing it")
	}
}

// TestFallbackMP3Seam checks that the first MP3 frames of a fallback's
// stream, which is joined partway, do not refer to the data of frames
// that the mount's listeners never received, and that the frames after
// them, and the fallback's own listeners' stream, are left as they are.
func TestFallbackMP3Seam(t *testing.T) {
	reg, _ := fallbackRegistry(t, [2]string{"/live", "/auto"}, [2]string{"/auto", ""})
	live, auto := reg.Lookup("/live"), reg.Lookup("/auto")
	src := playLive(t, live, audiofiletest.MP3(50))
	src.play(5)
	fb := playLive(t, auto, audiofiletest.MP3(100))
	fb.play(5)
	rd, _, _ := live.Output().Join(1 << 20)
	own, _, _ := auto.Output().Join(1)
	chunks(t, rd)
	src.src.Close()
	var got [][]byte
	eventually.True(t, 5*time.Second, "the fallback's frames", func() bool {
		if fb.next < 95 {
			fb.play(1)
		}
		for _, c := range chunks(t, rd) {
			if c != nil {
				got = append(got, c)
			}
		}
		return len(got) >= 5
	})
	first := slices.IndexFunc(fb.file.Units, func(u audiofile.Unit) bool { return bytes.Equal(u.Data[40:], got[0][40:]) })
	if first < 5 {
		t.Fatalf("the listener's first frame is frame %d of the fallback", first)
	}
	changed := 0
	for i, g := range got {
		if bytes.Equal(g, fb.file.Units[first+i].Data) {
			continue
		}
		if changed++; changed != i+1 || !mp3.Silent(g) || !mp3.Standalone(g) {
			t.Errorf("frame %d was changed, but not into one that needs nothing of those before", i)
		}
	}
	if changed == 0 || changed > 2 {
		t.Errorf("%d frames were changed, want the first or the first two", changed)
	}
	for i, c := range chunks(t, own) {
		if c != nil && !bytes.Equal(c, fb.file.Units[4+i].Data) {
			t.Errorf("frame %d of the fallback mount's own stream was changed", i)
		}
	}
}

// TestFallbackLostEvent checks the event sent when the fallback's own
// stream ends while the mount's listeners receive it.
func TestFallbackLostEvent(t *testing.T) {
	reg, _ := fallbackRegistry(t, [2]string{"/live", "/auto"}, [2]string{"/auto", ""})
	live, auto := reg.Lookup("/live"), reg.Lookup("/auto")
	// The source attaches first: /live would otherwise switch to /auto
	// as soon as /auto has a stream, and back when the source attaches.
	src := feed(t, live, "audio/mpeg", "L1")
	fb := feed(t, auto, "audio/mpeg", "a0")
	r := join(t, live, nil)
	r.until("L1", nil)
	src.Close()
	if !r.until("a1", writer(fb, "a1")) {
		t.Fatal("the fallback's stream did not start")
	}
	fb.Close()
	want := []string{"fallback_started /live", "fallback_ended /live no_stream"}
	eventually.True(t, time.Second, "the fallback_ended event", func() bool { return slices.Equal(fallbackEvents(reg), want) })
}

func TestFallbackRefused(t *testing.T) {
	reg, logs := fallbackRegistry(t, [2]string{"/live", "/auto"}, [2]string{"/auto", ""})
	live, auto := reg.Lookup("/live"), reg.Lookup("/auto")
	fb := feed(t, auto, "audio/aac", "a0")
	src := feed(t, live, "audio/mpeg", "L1")
	r := join(t, live, nil)
	r.until("L1", nil)
	src.Close()
	eventually.True(t, time.Second, "the listener's stream to end", func() bool {
		fb.Write([]byte("a1"))
		_, err := r.rd.Read(nil, 1<<20)
		return errors.Is(err, stream.ErrEnded)
	})
	eventually.True(t, time.Second, "the refusal to be logged", func() bool { return strings.Contains(logs.String(), "id=SW-FALLBACK-REFUSED") })
	if !strings.Contains(logs.String(), `differences="type audio/aac instead of audio/mpeg"`) {
		t.Errorf("the refusal does not name what differs:\n%s", logs.String())
	}
	if _, _, ok := live.Output().Join(0); ok {
		t.Error("the mount plays a fallback whose stream it refused")
	}
	// Once the fallback plays a stream that can continue the mount's,
	// the mount plays it.
	fb.Close()
	join(t, live, writer(feed(t, auto, "audio/mpeg"), "m1"))
}

// TestFallbackRules checks the codec parameters compared before a mount
// switches to its fallback, and the codecs it never switches to.
func TestFallbackRules(t *testing.T) {
	const opus = "codec=opus channels=2 mapping_family=0"
	for _, tt := range []struct {
		name, live, fallback string
		// log is part of the refusal's log line, or "" if the fallback
		// plays.
		log string
	}{
		{"same parameters", opus, opus, ""},
		{"other channels", opus, "codec=opus channels=1 mapping_family=0", `differences="channels 1 instead of 2"`},
		{"other MPEG layer", "codec=mpeg mpeg_version=1 layer=3 sample_rate=44100 channels=2", "codec=mpeg mpeg_version=1 layer=2 sample_rate=44100 channels=2", `differences="layer 2 instead of 3"`},
		{"other AAC profile", "codec=aac mpeg_version=4 profile=LC sample_rate=44100 channel_configuration=2", "codec=aac mpeg_version=4 profile=Main sample_rate=44100 channel_configuration=2", `differences="profile Main instead of LC"`},
		{"smaller FLAC blocks", "codec=flac max_block_size=4096 blocking=fixed", "codec=flac max_block_size=1152 blocking=fixed", ""},
		{"larger FLAC blocks", "codec=flac max_block_size=1152 blocking=fixed", "codec=flac max_block_size=4096 blocking=fixed", "max block size 4096, larger than the 1152"},
		{"other FLAC blocking", "codec=flac max_block_size=4096 blocking=fixed", "codec=flac max_block_size=4096 blocking=variable", `differences="blocking variable instead of fixed"`},
		{"Vorbis", "codec=vorbis channels=2 sample_rate=44100", "codec=vorbis channels=2 sample_rate=44100", `reason="the stream is vorbis, which a mount does not switch listeners to"`},
		{"several logical streams", "s1.codec=skeleton s2.codec=opus", "s1.codec=skeleton s2.codec=opus", "more than one logical stream"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			reg, logs := fallbackRegistry(t, [2]string{"/live", "/auto"}, [2]string{"/auto", ""})
			live, auto := reg.Lookup("/live"), reg.Lookup("/auto")
			fb, err := auto.Attach("audio/x-test", noStop)
			if err != nil {
				t.Fatal(err)
			}
			fb.SetKey(tt.fallback)
			fb.Write([]byte("a0"))
			src, err := live.Attach("audio/x-test", noStop)
			if err != nil {
				t.Fatal(err)
			}
			src.SetKey(tt.live)
			src.Write([]byte("L1"))
			r := join(t, live, nil)
			r.until("L1", nil)
			src.Close()
			if tt.log == "" {
				r.until("a1", writer(fb, "a1"))
				return
			}
			eventually.True(t, time.Second, "the refusal to be logged", func() bool {
				fb.Write([]byte("a1"))
				return strings.Contains(logs.String(), "id=SW-FALLBACK-REFUSED")
			})
			if !strings.Contains(logs.String(), tt.log) {
				t.Errorf("the refusal lacks %s:\n%s", tt.log, logs.String())
			}
			if strings.Contains(string(r.got), "a") {
				t.Errorf("the listener received the refused fallback: %q", r.got)
			}
		})
	}
}

func TestFallbackChain(t *testing.T) {
	reg, _ := fallbackRegistry(t, [2]string{"/a", "/b"}, [2]string{"/b", "/fly"})
	if _, _, ok := reg.Lookup("/a").Output().Join(0); ok {
		t.Error("/a plays a stream before any source connected")
	}
	fly := feed(t, reg.ForSource("/fly"), "audio/mpeg")
	r := join(t, reg.Lookup("/a"), writer(fly, "f1"))
	r.until("f2", writer(fly, "f2"))
	// The source on /b takes /a over through /b.
	b := feed(t, reg.Lookup("/b"), "audio/mpeg")
	r.until("b1", writer(b, "b1"))
	b.Close()
	r.until("f3", writer(fly, "f3"))
	// Without any source, the chain ends.
	fly.Close()
	eventually.True(t, time.Second, "the stream of /a to end", func() bool {
		_, err := r.rd.Read(nil, 1<<20)
		return errors.Is(err, stream.ErrEnded)
	})
	eventually.True(t, time.Second, "/fly to be removed", func() bool { return reg.Lookup("/fly") == nil })
	// A new mount on /fly is found again.
	again := feed(t, reg.ForSource("/fly"), "audio/mpeg")
	join(t, reg.Lookup("/a"), writer(again, "g1")).until("g1", writer(again, "g1"))
}

// TestFallbackTitlesFollowTheAudio checks that a listener behind the
// newest data while the mount switches to its fallback and back receives
// each title with the audio it belongs to: the source's, then each of
// the fallback's titles where the fallback's stream had them, then the
// returning source's.
func TestFallbackTitlesFollowTheAudio(t *testing.T) {
	reg, logs := fallbackRegistry(t, [2]string{"/live", "/auto"}, [2]string{"/auto", ""})
	t.Cleanup(func() {
		if t.Failed() {
			t.Log(logs.String())
		}
	})
	live, auto := reg.Lookup("/live"), reg.Lookup("/auto")
	fb := feed(t, auto, "audio/mpeg")
	fb.SetMetadata(meta.NewBlock("Auto one"))
	fb.Write([]byte("a1"))
	src := feed(t, live, "audio/mpeg")
	src.SetMetadata(meta.NewBlock("Live song"))
	src.Write([]byte("L1"))

	// behind joins now and reads nothing until the end; probe follows
	// the stream to know when each part has reached the mount.
	behind := join(t, live, nil)
	probe := join(t, live, nil)
	probe.until("L1", nil)
	src.Close()
	probe.until("a1", writer(fb, "a1"))
	fb.SetMetadata(meta.NewBlock("Auto two"))
	probe.until("a2", writer(fb, "a2"))

	back, err := live.Attach("audio/mpeg", noStop)
	if err != nil {
		t.Fatal(err)
	}
	defer back.Close()
	back.SetMetadata(meta.NewBlock("Live again"))
	back.Write([]byte("L2"))
	probe.until("L2", nil)

	want := map[string]string{"L1": "Live song", "a1": "Auto one", "a2": "Auto two", "L2": "Live again"}
	var order []string
	for {
		bufs, err := behind.rd.Read(nil, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		if len(bufs) == 0 {
			break
		}
		data := string(bytes.Join(bufs, nil))
		title := ""
		if b := behind.rd.Metadata(); b != nil {
			title = b.Title()
		}
		for i := 0; i+2 <= len(data); i += 2 {
			if w := want[data[i:i+2]]; w != title {
				t.Errorf("the listener received %q with the title %q, want %q", data[i:i+2], title, w)
			}
		}
		if len(order) == 0 || order[len(order)-1] != title {
			order = append(order, title)
		}
	}
	if got, w := strings.Join(order, ", "), "Live song, Auto one, Auto two, Live again"; got != w {
		t.Errorf("the listener received the titles %s, want %s", got, w)
	}
}

// TestFallbackContinuesTimeline checks that a mount's media timeline
// counts the audio of its fallback's stream while its listeners receive
// it, and keeps counting when a source returns.
func TestFallbackContinuesTimeline(t *testing.T) {
	reg, _ := fallbackRegistry(t, [2]string{"/live", "/auto"}, [2]string{"/auto", ""})
	live, auto := reg.Lookup("/live"), reg.Lookup("/auto")
	frame := stream.Media{Samples: 1152, Rate: 44100}
	write := func(src *Source, data string) func() {
		return func() { src.WriteMedia([]byte(data), true, frame) }
	}
	// The fallback has a stream before the source leaves: one without
	// would end the mount's stream, as a fallback with no stream does.
	fb := feed(t, auto, "audio/mpeg")
	write(fb, "a0")()
	src := feed(t, live, "audio/mpeg")
	r := join(t, live, write(src, "L1"))
	r.until("L1", nil)
	src.Close()
	r.until("a1", write(fb, "a1"))
	back, err := live.Attach("audio/mpeg", noStop)
	if err != nil {
		t.Fatal(err)
	}
	r.until("L2", write(back, "L2"))
	// Every chunk is two bytes holding one frame, and the listener has
	// received each chunk the mount published since its stream started.
	eventually.True(t, time.Second, "the timeline to count every chunk received", func() bool {
		r.until("", nil)
		return live.Output().MediaTime() == time.Duration(len(r.got)/2)*1152*time.Second/44100
	})
	if !strings.Contains(string(r.got), "L1a1") {
		t.Errorf("the listener did not receive the fallback between the sources: %q", r.got)
	}
	back.Close()
}

// TestFallbackHLSDiscontinuity checks that the mount's HLS segments mark
// a discontinuity at each switch to its fallback and back, where another
// encoder's audio continues the stream.
func TestFallbackHLSDiscontinuity(t *testing.T) {
	// Segments long enough that only the switches cut them.
	long := func(mc *config.Mount) { mc.HLSSegment = config.Duration(time.Hour) }
	reg, _ := fallbackRegistryWith(t, long, [2]string{"/live", "/auto"}, [2]string{"/auto", ""})
	live, auto := reg.Lookup("/live"), reg.Lookup("/auto")
	// An ADTS frame of 1024 samples at 44.1 kHz, 100 bytes long.
	frame := make([]byte, 100)
	copy(frame, []byte{0xFF, 0xF1, 1<<6 | 4<<2, 2 << 6, 100 >> 3, (100&7)<<5 | 0x1F, 0xFC})
	write := func(src *Source) func() {
		return func() { src.WriteMedia(bytes.Clone(frame), true, stream.Media{Samples: 1024, Rate: 44100}) }
	}
	// cut writes through src until the mount has cut n segments: each
	// switch cuts the segment the previous encoder's audio began.
	cut := func(n int, src *Source) {
		t.Helper()
		eventually.True(t, time.Second, fmt.Sprintf("%d HLS segments", n), func() bool {
			write(src)()
			return len(live.HLS().Segments) >= n
		})
	}
	fb := feed(t, auto, "audio/aac")
	write(fb)()
	src := feed(t, live, "audio/aac")
	r := join(t, live, write(src))
	r.until(string(frame), nil)
	src.Close()
	cut(1, fb)
	back, err := live.Attach("audio/aac", noStop)
	if err != nil {
		t.Fatal(err)
	}
	cut(2, back)
	back.Close()
	cut(3, fb)
	segs := live.HLS().Segments
	if len(segs) != 3 {
		t.Fatalf("%d segments, want 3", len(segs))
	}
	for i, seg := range segs {
		if seg.Discontinuity != (i > 0) {
			t.Errorf("segment %d: discontinuity %t, want %t", i, seg.Discontinuity, i > 0)
		}
	}
}

// TestFallbackEventOrder checks that a source attaching while the mount
// starts to play its fallback never makes fallback_ended come before the
// fallback_started it ends, nor sends it twice.
func TestFallbackEventOrder(t *testing.T) {
	reg, _ := fallbackRegistry(t, [2]string{"/live", "/auto"}, [2]string{"/auto", ""})
	live, auto := reg.Lookup("/live"), reg.Lookup("/auto")
	feed(t, auto, "audio/mpeg", "a0")
	for range 200 {
		src, err := live.Attach("audio/mpeg", noStop)
		if err != nil {
			t.Fatal(err)
		}
		src.Write([]byte("L"))
		src.Close()
	}
	want := "fallback_started /live"
	for i, e := range fallbackEvents(reg) {
		if e != want {
			t.Fatalf("event %d is %q, want %q; all events: %q", i, e, want, fallbackEvents(reg))
		}
		if want == "fallback_started /live" {
			want = "fallback_ended /live source"
		} else {
			want = "fallback_started /live"
		}
	}
}

// graceFallback returns a registry where /live falls back to /auto, both
// with a reconnect grace time of grace, with a source feeding /live and
// a listener of /live that has received its first data.
func graceFallback(t *testing.T, grace time.Duration) (reg *Registry, logs *observetest.Logs, src *Source, r *reader) {
	t.Helper()
	reg, logs = fallbackRegistryWith(t, func(mc *config.Mount) { mc.ReconnectGrace = config.Duration(grace) },
		[2]string{"/live", "/auto"}, [2]string{"/auto", ""})
	src = feed(t, reg.Lookup("/live"), "audio/mpeg", "L1")
	r = join(t, reg.Lookup("/live"), nil)
	r.until("L1", nil)
	return reg, logs, src, r
}

// TestFallbackDuringGrace checks that listeners receive the fallback as
// soon as the source leaves, without waiting for reconnect_grace, and
// that a source back within it takes over without any fallback event.
func TestFallbackDuringGrace(t *testing.T) {
	reg, logs, src, r := graceFallback(t, time.Hour)
	live := reg.Lookup("/live")
	fb := feed(t, reg.Lookup("/auto"), "audio/mpeg", "a0")
	src.Close()
	if !r.until("a1", writer(fb, "a1")) {
		t.Error("the fallback's stream did not start after a boundary")
	}
	if !live.Status().PlayingFallback {
		t.Error("the status does not show the fallback playing")
	}

	back, err := live.Attach("audio/mpeg", noStop)
	if err != nil {
		t.Fatal(err)
	}
	if !back.Resumed() || back.FromFallback() {
		t.Errorf("Resumed = %t, FromFallback = %t; want true, false within reconnect_grace", back.Resumed(), back.FromFallback())
	}
	back.Write([]byte("L2"))
	fb.Write([]byte("a2")) // No longer forwarded.
	if !r.until("L2", nil) {
		t.Error("the returning source's stream did not start after a boundary")
	}
	if strings.Contains(string(r.got), "a2") {
		t.Errorf("the listener received the fallback after the source returned: %q", r.got)
	}
	if got := fallbackEvents(reg); len(got) != 0 {
		t.Errorf("a fallback played only within reconnect_grace sent events %q", got)
	}
	if strings.Contains(logs.String(), "now receive its fallback's stream") {
		t.Errorf("a fallback played only within reconnect_grace was logged as started:\n%s", logs.String())
	}
	back.Close()
}

// TestFallbackAnnouncedAfterGrace checks that fallback_started is sent
// once reconnect_grace passes with the listeners on the fallback, and
// fallback_ended when a source that then connects sends its first audio.
func TestFallbackAnnouncedAfterGrace(t *testing.T) {
	reg, logs, src, r := graceFallback(t, 50*time.Millisecond)
	live := reg.Lookup("/live")
	fb := feed(t, reg.Lookup("/auto"), "audio/mpeg", "a0")
	src.Close()
	r.until("a1", writer(fb, "a1"))
	eventually.True(t, time.Second, "fallback_started", func() bool { return slices.Equal(fallbackEvents(reg), []string{"fallback_started /live"}) })
	eventually.True(t, time.Second, "the switch to the fallback to be logged", func() bool {
		return strings.Contains(logs.String(), `its listeners now receive its fallback's stream." mount=/live fallback=/auto`)
	})
	back, err := live.Attach("audio/mpeg", noStop)
	if err != nil {
		t.Fatal(err)
	}
	if !back.FromFallback() {
		t.Error("a source connecting after reconnect_grace is not reported as coming from the fallback")
	}
	back.Write([]byte("L2"))
	if got, want := fallbackEvents(reg), []string{"fallback_started /live", "fallback_ended /live source"}; !slices.Equal(got, want) {
		t.Errorf("the events are %q, want %q", got, want)
	}
	back.Close()
}

// TestFallbackPlaysUntilTheFirstAudio checks that a source that connects
// and sends nothing listeners can start at leaves them on the fallback,
// and that they move to it with everything it sent from its first audio.
func TestFallbackPlaysUntilTheFirstAudio(t *testing.T) {
	reg, _, src, r := graceFallback(t, 0)
	live := reg.Lookup("/live")
	fb := feed(t, reg.Lookup("/auto"), "audio/mpeg", "a0")
	defer fb.Close()
	src.Close()
	r.until("a1", writer(fb, "a1"))
	eventually.True(t, time.Second, "fallback_started", func() bool { return len(fallbackEvents(reg)) == 1 })

	silent, err := live.Attach("audio/mpeg", noStop)
	if err != nil {
		t.Fatal(err)
	}
	r.until("a2", writer(fb, "a2"))
	if st := live.Status(); st.Source == nil || !st.PlayingFallback {
		t.Errorf("with a silent source, Source = %v and PlayingFallback = %t, want both", st.Source, st.PlayingFallback)
	}
	silent.Close()
	r.until("a3", writer(fb, "a3"))
	if got := fallbackEvents(reg); len(got) != 1 {
		t.Errorf("a source that sent nothing changed the fallback's events: %q", got)
	}

	back, err := live.Attach("audio/mpeg", noStop)
	if err != nil {
		t.Fatal(err)
	}
	defer back.Close()
	back.SetMetadata(meta.NewBlock("Live title"))
	back.WriteContinuation([]byte("H1"))
	r.until("a4", writer(fb, "a4"))
	if b := live.Output().Metadata(); b != nil && b.Title() == "Live title" {
		t.Error("the source's title is shown while the fallback plays")
	}
	back.Write([]byte("L2"))
	fb.Write([]byte("a5")) // No longer forwarded.
	r.until("H1L2", nil)
	if back.Outcome() != stream.Continued {
		t.Errorf("Outcome = %v, want Continued", back.Outcome())
	}
	eventually.True(t, time.Second, "the title the source set before its audio", func() bool {
		b := live.Output().Metadata()
		return b != nil && b.Title() == "Live title"
	})
	if live.Status().PlayingFallback {
		t.Error("the fallback is still shown as playing")
	}
	if got, want := fallbackEvents(reg), []string{"fallback_started /live", "fallback_ended /live source"}; !slices.Equal(got, want) {
		t.Errorf("the events are %q, want %q", got, want)
	}
}

// TestFallbackEndsWhileASourceWaits checks that listeners stay connected
// for a source that has not sent audio yet when the fallback they hear
// stops, go back to the fallback if it returns first, and are disconnected
// if the source leaves without it.
func TestFallbackEndsWhileASourceWaits(t *testing.T) {
	reg, _, src, r := graceFallback(t, 0)
	live, auto := reg.Lookup("/live"), reg.Lookup("/auto")
	fb := feed(t, auto, "audio/mpeg", "a0")
	src.Close()
	r.until("a1", writer(fb, "a1"))
	back, err := live.Attach("audio/mpeg", noStop)
	if err != nil {
		t.Fatal(err)
	}
	stopped := func(what string) {
		t.Helper()
		eventually.True(t, time.Second, what, func() bool { return !live.Status().PlayingFallback })
	}
	fb.Close()
	stopped("the fallback to stop")
	eventually.True(t, time.Second, "the listener to have received all the fallback sent", func() bool {
		got, _, err := readNow(r.rd)
		if err != nil {
			t.Fatalf("with the fallback gone and a source connected, the listener's Read = %v", err)
		}
		return got == ""
	})
	fb = feed(t, auto, "audio/mpeg", "b0")
	r.until("b1", writer(fb, "b1"))
	fb.Close()
	stopped("the fallback to stop again")
	back.Write([]byte("L2"))
	r.until("L2", nil)
	back.Close()
	r.untilEnd()

	fb = feed(t, auto, "audio/mpeg", "c0")
	r = join(t, live, writer(fb, "c0"))
	if back, err = live.Attach("audio/mpeg", noStop); err != nil {
		t.Fatal(err)
	}
	fb.Close()
	stopped("the fallback to stop a third time")
	back.Close()
	r.untilEnd()
}

// TestFallbackReloadedWhileASourceWaits checks that a reload changes the
// fallback listeners hear while a source has not sent audio yet, and that
// one that takes the fallback away keeps them for the source.
func TestFallbackReloadedWhileASourceWaits(t *testing.T) {
	reg, _ := fallbackRegistry(t, [2]string{"/live", "/one"}, [2]string{"/one", ""}, [2]string{"/two", ""})
	one := feed(t, reg.Lookup("/one"), "audio/mpeg", "o1")
	two := feed(t, reg.Lookup("/two"), "audio/mpeg", "t1")
	defer one.Close()
	defer two.Close()
	live := reg.Lookup("/live")
	r := join(t, live, writer(one, "o1"))
	r.until("o2", writer(one, "o2"))
	src, err := live.Attach("audio/mpeg", noStop)
	if err != nil {
		t.Fatal(err)
	}
	reload(t, reg, testMount("").MountSettings, listed("/live", "/two"), listed("/one", ""), listed("/two", ""))
	r.until("t2", writer(two, "t2"))
	reload(t, reg, testMount("").MountSettings, listed("/live", ""), listed("/one", ""), listed("/two", ""))
	eventually.True(t, time.Second, "the fallback to stop", func() bool { return !live.Status().PlayingFallback })
	if _, _, err := readNow(r.rd); err != nil {
		t.Fatalf("the listeners were not kept for the source: %v", err)
	}
	src.Write([]byte("L1"))
	r.until("L1", nil)
	src.Close()
	r.untilEnd()
}

// TestFallbackOfARemovedMount checks that a mount whose table a reload
// removed while its source had not sent audio yet stops playing its
// fallback when that source leaves.
func TestFallbackOfARemovedMount(t *testing.T) {
	reg, _ := fallbackRegistry(t, [2]string{"/live", "/auto"}, [2]string{"/auto", ""})
	fb := feed(t, reg.Lookup("/auto"), "audio/mpeg", "a1")
	defer fb.Close()
	live := reg.Lookup("/live")
	r := join(t, live, writer(fb, "a1"))
	r.until("a2", writer(fb, "a2"))
	src, err := live.Attach("audio/mpeg", noStop)
	if err != nil {
		t.Fatal(err)
	}
	reload(t, reg, testMount("").MountSettings, listed("/auto", ""))
	r.until("a3", writer(fb, "a3"))
	src.Close()
	r.untilEnd()
	if reg.Lookup("/live") != nil {
		t.Error("the removed mount is still there after its source left")
	}
}

// TestFallbackGraceWithoutStream checks that, while the fallback has no
// stream, listeners wait through reconnect_grace as on a mount without
// one, receive the fallback if it starts within that time, and have
// their stream ended once it passes with nothing to play.
func TestFallbackGraceWithoutStream(t *testing.T) {
	t.Run("the source comes back", func(t *testing.T) {
		reg, _, src, r := graceFallback(t, time.Hour)
		src.Close()
		if got, _, err := readNow(r.rd); got != "" || err != nil {
			t.Errorf("after the source left, read %q, %v; want nothing yet and no error", got, err)
		}
		back, err := reg.Lookup("/live").Attach("audio/mpeg", noStop)
		if err != nil {
			t.Fatal(err)
		}
		back.Write([]byte("L2"))
		r.until("L2", nil)
		if back.Outcome() != stream.Continued {
			t.Errorf("Outcome = %v, want Continued", back.Outcome())
		}
		back.Close()
	})
	t.Run("the fallback starts", func(t *testing.T) {
		reg, _, src, r := graceFallback(t, time.Hour)
		src.Close()
		fb := feed(t, reg.Lookup("/auto"), "audio/mpeg", "a0")
		r.until("a1", writer(fb, "a1"))
	})
	t.Run("nothing comes", func(t *testing.T) {
		reg, _, src, r := graceFallback(t, 50*time.Millisecond)
		src.Close()
		eventually.True(t, time.Second, "the stream to end after the grace time", func() bool {
			_, _, err := readNow(r.rd)
			return errors.Is(err, stream.ErrEnded)
		})
		if got := fallbackEvents(reg); len(got) != 0 {
			t.Errorf("a fallback that never played sent events %q", got)
		}
	})
}

// TestFallbackChangesItsParameters checks that a fallback whose own source
// goes on with other parameters is refused from then on, rather than
// played to listeners whose decoders were set up for the first ones, and
// that it plays again once its parameters are back.
func TestFallbackChangesItsParameters(t *testing.T) {
	reg, logs := fallbackRegistryWith(t, func(c *config.Mount) { c.ReconnectGrace = config.Duration(time.Minute) }, [2]string{"/live", "/auto"}, [2]string{"/auto", ""})
	auto, m := feed(t, reg.Lookup("/auto"), "audio/mpeg"), reg.Lookup("/live")
	auto.SetKey(stereoKey)
	auto.Write([]byte("a"))
	live := feed(t, reg.Lookup("/live"), "audio/mpeg")
	live.SetKey(stereoKey)
	live.Write([]byte("live"))
	r := join(t, m, nil)
	live.Close()
	r.until("a", writer(auto, "a"))
	auto.SetKey(monoKey)
	eventually.True(t, time.Second, "the fallback to be refused", func() bool {
		auto.Write([]byte("m"))
		return strings.Contains(logs.String(), "SW-FALLBACK-REFUSED")
	})
	auto.SetKey(stereoKey)
	r.until("b", writer(auto, "b"))
	if bytes.Contains(r.got, []byte("m")) {
		t.Errorf("the listener received %q, with audio of other parameters", r.got)
	}
}

// TestFallbackAfterAnEmptyTakeover checks that a fallback is compared
// with the stream listeners receive when the source that took over from
// that stream's leaves without having sent anything.
func TestFallbackAfterAnEmptyTakeover(t *testing.T) {
	reg, logs := fallbackRegistryWith(t, func(c *config.Mount) {
		c.OnSourceConflict = config.ConflictReplace
		c.ReconnectGrace = config.Duration(time.Minute)
	}, [2]string{"/live", "/auto"}, [2]string{"/auto", ""})
	auto, m := feed(t, reg.Lookup("/auto"), "audio/mpeg"), reg.Lookup("/live")
	auto.SetKey(monoKey)
	auto.Write([]byte("mono"))
	live := feed(t, reg.Lookup("/live"), "audio/mpeg")
	live.SetKey(stereoKey)
	live.Write([]byte("stereo"))
	r := join(t, m, nil)
	empty := feed(t, reg.Lookup("/live"), "audio/mpeg")
	live.Close()
	empty.Close()
	eventually.True(t, time.Second, "the fallback to be refused", func() bool {
		auto.Write([]byte("mono"))
		return strings.Contains(logs.String(), "SW-FALLBACK-REFUSED")
	})
	r.until("stereo", nil)
}

// TestFallbackInfoFollowsItsSource checks that a mount which plays its
// fallback announces the fallback's new station name when another source
// goes on with the fallback's stream.
func TestFallbackInfoFollowsItsSource(t *testing.T) {
	reg, _ := fallbackRegistryWith(t, func(c *config.Mount) { c.OnSourceConflict = config.ConflictReplace }, [2]string{"/live", "/auto"}, [2]string{"/auto", ""})
	live, auto := reg.Lookup("/live"), reg.Lookup("/auto")
	announces := func(name string) func() bool {
		return func() bool { return live.StreamInfo().Name == name }
	}
	attach := func(name string) *Source {
		t.Helper()
		src, err := auto.Attach("audio/mpeg", func(error) {})
		if err != nil {
			t.Fatal(err)
		}
		src.SetInfo(meta.StreamInfo{Name: name})
		return src
	}
	first := attach("First show")
	eventually.True(t, 5*time.Second, "the first name", func() bool {
		first.Write([]byte("a"))
		return announces("First show")()
	})
	second := attach("Second show")
	first.Close()
	second.Write([]byte("b"))
	eventually.True(t, 5*time.Second, "the second name", announces("Second show"))
	second.Close()
}
