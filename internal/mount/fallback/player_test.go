// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package fallback

import (
	"bytes"
	"context"
	"encoding/binary"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/flac/flactest"
	"github.com/xogium/skywave/internal/codec/ogg"
	"github.com/xogium/skywave/internal/codec/ogg/oggtest"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/stream"
)

var (
	opusHead = []byte("OpusHead\x01\x02\x38\x01\x80\xbb\x00\x00\x00\x00\x00")
	opusTags = []byte("OpusTags\x00\x00\x00\x00\x00\x00\x00\x00")
)

// switchToFallback has a mount, whose live Feed wrote live with key, lose
// its source while its fallback, fb, plays. It returns a listener that
// was playing the live stream, a function that reads what it has
// received so far, and the Standby.
func switchToFallback(t *testing.T, fb *stream.Output, contentType, key string, live []byte, tick func()) (*stream.Output, func() []byte, *Standby) {
	t.Helper()
	mo := stream.NewOutput(1<<20, 64, 0)
	src := mo.Start(contentType)
	src.SetKey(key)
	src.Write(live)
	rd, _, _ := mo.Join(1 << 20)
	var got []byte
	read := func() []byte {
		bufs, _ := rd.Read(nil, 1<<20)
		got = append(got, bytes.Join(bufs, nil)...)
		return got
	}
	var wg sync.WaitGroup
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		wg.Wait()
	})
	s := Start(ctx, &wg, Options{
		Output: mo, Hold: contentType, Fallback: "/fallback",
		Find:   func(string) (*stream.Output, <-chan struct{}) { return fb, make(chan struct{}) },
		Accept: func(string) []codec.Mismatch { return nil },
	})
	src.Close(nil)
	deadline := time.Now().Add(time.Second)
	for !isPlaying(s) || len(read()) == len(live) {
		if time.Now().After(deadline) {
			t.Fatalf("the mount did not play its fallback; it received %q", got)
		}
		tick()
		time.Sleep(time.Millisecond)
	}
	return mo, read, s
}

// isPlaying reports whether s's listeners are receiving something.
func isPlaying(s *Standby) bool {
	_, ok := s.Playing()
	return ok
}

func TestPlayerOggStartsANewLink(t *testing.T) {
	head := oggtest.Page(7, 0, oggtest.BOS, 0, false, opusHead)
	tags := oggtest.Page(7, 1, 0, 0, false, opusTags)
	fb := stream.NewOutput(1<<20, 256, 0)
	f := fb.Start("audio/ogg")
	f.SetKey("ogg")
	f.WriteContinuation(head)
	f.WriteContinuation(tags)
	f.SetSetup(stream.NewSetup(head, tags))
	seq := uint32(2)
	tick := func() {
		f.Write(oggtest.Page(7, seq, 0, int64(seq)*960, false, []byte{0xF8, 0x01}))
		seq++
	}
	tick()
	live := oggtest.Page(1, 5, oggtest.EOS, 960, false, []byte{0xF8})
	_, read, s := switchToFallback(t, fb, "audio/ogg", "ogg", live, tick)

	got := read()
	rest := got[len(live):]
	if !bytes.HasPrefix(rest, append(append([]byte(nil), head...), tags...)) {
		t.Fatalf("after the live link, the listener received %q, want the fallback's header pages first", rest)
	}
	// Stopping the Standby ends the fallback's link, which the mount's
	// listeners leave in the middle, with an end-of-stream page.
	s.Stop()
	deadline := time.Now().Add(time.Second)
	for {
		got = read()
		if i := bytes.LastIndex(got, []byte("OggS")); i >= 0 && len(got)-i == 29 && got[i+5]&oggtest.EOS != 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the fallback's link was not ended; the listener received %q", got[len(got)-min(len(got), 80):])
		}
		time.Sleep(time.Millisecond)
	}
}

func TestPlayerFLACKeepsOneStreamInfo(t *testing.T) {
	setup := [][]byte{[]byte("fLaC"), flactest.StreamInfo(true)}
	fb := stream.NewOutput(1<<20, 256, 0)
	f := fb.Start("audio/flac")
	f.SetKey("flac same")
	f.SetSetup(stream.NewSetup(setup...))
	n := byte(0)
	tick := func() {
		f.Write(flactest.Frame(n, 20, 2))
		n++
	}
	tick()
	mo, read, _ := switchToFallback(t, fb, "audio/flac", "flac same", flactest.Frame(0, 20, 1), tick)
	if got := read(); bytes.Contains(got, []byte("fLaC")) {
		t.Errorf("the listener received the fallback's fLaC marker in the stream: %q", got)
	}
	// A listener joining now receives the fallback's marker and
	// STREAMINFO first.
	tick()
	late, _, _ := mo.Join(1)
	bufs, _ := late.Read(nil, 1<<20)
	if got := bytes.Join(bufs, nil); !bytes.HasPrefix(got, bytes.Join(setup, nil)) {
		t.Errorf("a new listener received %q first, want the fallback's setup data", got[:min(len(got), 40)])
	}
}

// fallbackOgg returns an Output playing an Ogg Opus stream of serial, and
// a function that writes its next audio page.
func fallbackOgg(serial uint32) (*stream.Output, func()) {
	head := oggtest.Page(serial, 0, oggtest.BOS, 0, false, opusHead)
	tags := oggtest.Page(serial, 1, 0, 0, false, opusTags)
	fb := stream.NewOutput(1<<20, 256, 0)
	f := fb.Start("audio/ogg")
	f.SetKey("ogg")
	f.WriteContinuation(head)
	f.WriteContinuation(tags)
	f.SetSetup(stream.NewSetup(head, tags))
	seq := uint32(2)
	tick := func() {
		f.Write(oggtest.Page(serial, seq, 0, int64(seq)*960, false, []byte{0xF8, 0x01}))
		seq++
	}
	tick()
	return fb, tick
}

// linkSerials returns the serial numbers of the pages in b that start a
// logical stream, checking that every page is intact.
func linkSerials(t *testing.T, b []byte) []uint32 {
	t.Helper()
	var serials []uint32
	for len(b) > 0 {
		p, st := ogg.Parse(b)
		if st != codec.Valid {
			t.Fatalf("the listener received a page that is not intact: %q", b[:min(len(b), 40)])
		}
		if p.BOS() {
			serials = append(serials, p.Serial)
		}
		b = b[p.Length:]
	}
	return serials
}

func TestPlayerOggSerials(t *testing.T) {
	for _, tt := range []struct {
		name     string
		fallback uint32
		want     []uint32
	}{
		{"distinct", 9, []uint32{7, 9}},
		{"clash", 7, []uint32{7, 8}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fb, tick := fallbackOgg(tt.fallback)
			live := append(oggtest.Page(7, 0, oggtest.BOS, 0, false, opusHead),
				oggtest.Page(7, 1, oggtest.EOS, 960, false, []byte{0xF8})...)
			mo, read, _ := switchToFallback(t, fb, "audio/ogg", "ogg", live, tick)
			tick()
			got := read()
			if serials := linkSerials(t, got); !slices.Equal(serials, tt.want) {
				t.Errorf("the links the listener received have serial numbers %v, want %v", serials, tt.want)
			}
			// A listener joining now receives setup data of the same link.
			late, _, _ := mo.Join(1)
			tick()
			bufs, _ := late.Read(nil, 1<<20)
			if serials := linkSerials(t, bytes.Join(bufs, nil)); len(serials) != 1 || serials[0] != tt.want[1] {
				t.Errorf("a new listener's link has serial numbers %v, want [%d]", serials, tt.want[1])
			}
		})
	}
}

func FuzzRenames(f *testing.F) {
	f.Add(oggtest.Page(7, 2, 0, 960, false, []byte{0xF8}), uint32(7))
	f.Add([]byte("OggS\x00"), uint32(0))
	f.Fuzz(func(t *testing.T, data []byte, serial uint32) {
		orig := append([]byte(nil), data...)
		r := renames{serial: serial + 1}
		out := r.apply(data)
		if !bytes.Equal(data, orig) {
			t.Fatal("apply changed the shared data")
		}
		if len(out) != len(data) {
			t.Fatalf("apply returned %d bytes for %d", len(out), len(data))
		}
		if a, b := ogg.Serials(data), ogg.Serials(out); len(a) != len(b) {
			t.Fatalf("apply broke pages: %d intact before, %d after", len(a), len(b))
		}
	})
}

func TestUnsupported(t *testing.T) {
	for key, want := range map[string]bool{
		"codec=mpeg mpeg_version=1 layer=3 sample_rate=44100 channels=2":                false,
		"codec=aac mpeg_version=4 profile=LC sample_rate=44100 channel_configuration=2": false,
		"codec=opus channels=2 mapping_family=0":                                        false,
		"codec=flac sample_rate=44100 channels=2 bits_per_sample=16":                    false,
		"audio/webm": false,
		"codec=vorbis channels=2 sample_rate=44100":                         true,
		"codec=speex sample_rate=16000 channels=1":                          true,
		"s1.codec=skeleton s2.codec=opus s2.channels=2 s2.mapping_family=0": true,
	} {
		if got := Unsupported(key) != ""; got != want {
			t.Errorf("Unsupported(%q) = %q, want refused: %t", key, Unsupported(key), want)
		}
	}
}

// TestPlayerEndsWhatReachedTheMount checks that when a source replaces
// the player's Feed, the pages that end the fallback's Ogg link continue
// the numbering of the last page the mount's listeners received, not of
// a page the mount refused.
func TestPlayerEndsWhatReachedTheMount(t *testing.T) {
	head := oggtest.Page(7, 0, oggtest.BOS, 0, false, opusHead)
	tags := oggtest.Page(7, 1, 0, 0, false, opusTags)
	const key = "codec=opus channels=2 mapping_family=0"
	fb := stream.NewOutput(1<<20, 256, 0)
	f := fb.Start("audio/ogg")
	f.SetKey(key)
	f.WriteContinuation(head)
	f.WriteContinuation(tags)
	f.SetSetup(stream.NewSetup(head, tags))
	seq := uint32(2)
	tick := func() {
		f.Write(oggtest.Page(7, seq, 0, int64(seq)*960, false, []byte{0xF8, 0x01}))
		seq++
	}
	tick()
	live := oggtest.Page(1, 5, oggtest.EOS, 960, false, []byte{0xF8})
	mo, read, s := switchToFallback(t, fb, "audio/ogg", key, live, tick)

	// A source takes the mount; the fallback's next pages are refused.
	src := mo.Start("audio/ogg")
	tick()
	tick()
	time.Sleep(20 * time.Millisecond)
	s.Stop()
	var got []byte
	deadline := time.Now().Add(time.Second)
	for {
		got = read()
		if i := bytes.LastIndex(got, []byte("OggS")); i >= 0 && len(got)-i == 29 && got[i+5]&oggtest.EOS != 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the fallback's link was not ended; the listener received %q", got[len(got)-min(len(got), 80):])
		}
		time.Sleep(time.Millisecond)
	}
	// The sequence numbers of the last two pages: the last data page
	// the listener received, then the end page.
	var seqs []uint32
	for i := 0; ; {
		j := bytes.Index(got[i:], []byte("OggS"))
		if j < 0 {
			break
		}
		i += j
		if binary.LittleEndian.Uint32(got[i+14:]) == 7 {
			seqs = append(seqs, binary.LittleEndian.Uint32(got[i+18:]))
		}
		i += 4
	}
	if n := len(seqs); n < 2 || seqs[n-1] != seqs[n-2]+1 {
		t.Errorf("the fallback link's page numbers end %v; want the end page to follow the last page received", seqs[max(0, len(seqs)-3):])
	}
	src.Close(nil)
}

func TestPlayerCarriesStreamInfo(t *testing.T) {
	head := oggtest.Page(7, 0, oggtest.BOS, 0, false, opusHead)
	tags := oggtest.Page(7, 1, 0, 0, false, opusTags)
	const key = "codec=opus channels=2 mapping_family=0"
	fb := stream.NewOutput(1<<20, 256, 0)
	f := fb.Start("audio/ogg")
	f.SetKey(key)
	f.SetInfo(meta.StreamInfo{Name: "Fallback station", Genre: "Ambient", Bitrate: 64})
	f.WriteContinuation(head)
	f.WriteContinuation(tags)
	f.SetSetup(stream.NewSetup(head, tags))
	seq := uint32(2)
	tick := func() {
		f.Write(oggtest.Page(7, seq, 0, int64(seq)*960, false, []byte{0xF8, 0x01}))
		seq++
	}
	tick()
	live := oggtest.Page(1, 5, oggtest.EOS, 960, false, []byte{0xF8})
	mo, _, _ := switchToFallback(t, fb, "audio/ogg", key, live, tick)
	want := meta.StreamInfo{Name: "Fallback station", Genre: "Ambient", Bitrate: 64, SampleRate: 48000, Channels: 2}
	if got := mo.StreamInfo(); got != want {
		t.Errorf("the mount playing its fallback describes its stream as %+v, want the fallback's %+v", got, want)
	}
}
