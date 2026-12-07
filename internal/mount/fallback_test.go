// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package mount

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/stream"
)

// fallbackRegistry returns a started registry of the listed mounts, each
// given as its path and fallback, with a reconnect grace time of 0, where
// mounts may also be created on the fly, and its logs.
func fallbackRegistry(t *testing.T, listed ...[2]string) (*Registry, *syncWriter) {
	t.Helper()
	var mounts []config.Mount
	for _, l := range listed {
		mc := testMount(l[0])
		mc.Fallback = l[1]
		mounts = append(mounts, mc)
	}
	reg, err := NewRegistry(testMount("").MountSettings, mounts, 4)
	if err != nil {
		t.Fatal(err)
	}
	logs := &syncWriter{w: new(bytes.Buffer)}
	ctx, cancel := context.WithCancel(context.Background())
	reg.Start(ctx, slog.New(slog.NewTextHandler(logs, nil)))
	t.Cleanup(func() {
		cancel()
		reg.Wait()
	})
	return reg, logs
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
	waitFor(t, "a stream to join on "+m.Path(), func() bool {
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
	waitFor(r.t, "the listener to receive "+want, func() bool {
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
	if !strings.Contains(logs.String(), `its listeners now receive its fallback's stream." mount=/live fallback=/auto`) {
		t.Errorf("the switch to the fallback was not logged:\n%s", logs.String())
	}
}

func TestFallbackSwitchAndReturn(t *testing.T) {
	reg, logs := fallbackRegistry(t, [2]string{"/live", "/auto"}, [2]string{"/auto", ""})
	t.Cleanup(func() {
		if t.Failed() {
			t.Log(logs.String())
		}
	})
	live, auto := reg.Lookup("/live"), reg.Lookup("/auto")
	fb := feed(t, auto, "audio/mpeg", "a0")
	src := feed(t, live, "audio/mpeg", "L1")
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
}

func TestFallbackRefused(t *testing.T) {
	reg, logs := fallbackRegistry(t, [2]string{"/live", "/auto"}, [2]string{"/auto", ""})
	live, auto := reg.Lookup("/live"), reg.Lookup("/auto")
	fb := feed(t, auto, "audio/aac", "a0")
	src := feed(t, live, "audio/mpeg", "L1")
	r := join(t, live, nil)
	r.until("L1", nil)
	src.Close()
	waitFor(t, "the listener's stream to end", func() bool {
		fb.Write([]byte("a1"))
		_, err := r.rd.Read(nil, 1<<20)
		return errors.Is(err, stream.ErrEnded)
	})
	waitFor(t, "the refusal to be logged", func() bool { return strings.Contains(logs.String(), "id=SW-FALLBACK-REFUSED") })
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
		{"Vorbis", "codec=vorbis channels=2 sample_rate=44100", "codec=vorbis channels=2 sample_rate=44100", `reason="the fallback's stream is vorbis, which a mount does not switch to"`},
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
			waitFor(t, "the refusal to be logged", func() bool {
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
	waitFor(t, "the stream of /a to end", func() bool {
		_, err := r.rd.Read(nil, 1<<20)
		return errors.Is(err, stream.ErrEnded)
	})
	waitFor(t, "/fly to be removed", func() bool { return reg.Lookup("/fly") == nil })
	// A new mount on /fly is found again.
	again := feed(t, reg.ForSource("/fly"), "audio/mpeg")
	join(t, reg.Lookup("/a"), writer(again, "g1")).until("g1", writer(again, "g1"))
}
