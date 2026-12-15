// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package httpstream

import (
	"bufio"
	"bytes"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/audiofile"
	"github.com/xogium/skywave/internal/audiofile/audiofiletest"
	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/ogg"
	"github.com/xogium/skywave/internal/codec/ogg/oggtest"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/eventually"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/mount"
)

// postrollHarness serves a mount whose postroll_file is the file at path
// and which does not wait for its source to come back, as changed by
// change if it is not nil.
func postrollHarness(t *testing.T, path string, change func(*config.Mount)) *harness {
	t.Helper()
	return newHarnessFor(t, testMountWith(t, func(mc *config.Mount) {
		mc.PostrollFile, mc.BurstSize, mc.ReconnectGrace = path, 1, 0
		if change != nil {
			change(mc)
		}
	}), 100)
}

// postrollOf returns the mount's own copy of its postroll_file.
func postrollOf(t *testing.T, m *mount.Mount) *audiofile.File {
	t.Helper()
	rd, _, ok := m.Output().Join(0)
	if !ok {
		t.Fatal("the mount has no stream")
	}
	roll := m.Postroll(rd)
	if roll == nil {
		t.Fatal("the mount has no postroll_file that matches its stream")
	}
	return roll.File
}

// rest returns what a listener receives until its connection ends.
func rest(t *testing.T, br *bufio.Reader) []byte {
	t.Helper()
	b, err := io.ReadAll(br)
	if err != nil {
		t.Fatalf("the connection ended with %v, want EOF", err)
	}
	return b
}

// TestPostroll checks that the file follows the stream once it has ended,
// in each format, whole and in no more time than it lasts.
func TestPostroll(t *testing.T) {
	for _, tt := range []struct {
		name       string
		file, live []byte
	}{
		{"MP3", audiofiletest.MP3(40), audiofiletest.MP3(50)},
		{"AAC", audiofiletest.ADTS(50), audiofiletest.ADTS(50)},
		{"Opus", audiofiletest.Opus(7, 2, true), audiofiletest.Opus(7, 20, false)},
		{"FLAC", audiofiletest.FLAC(12), audiofiletest.FLAC(20)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := postrollHarness(t, audiofiletest.Write(t, "bye", tt.file), nil)
			live := newLiveSource(t, h.mount, tt.live)
			live.play(5)
			file := postrollOf(t, h.mount)
			_, br, _ := h.get(t, "GET /live HTTP/1.1")
			sent := live.next - 1
			live.play(2)
			live.src.Close()
			got := rest(t, br)
			want := append(bytes.Join(live.file.Setup, nil), units(live.file.Units[sent:live.next])...)
			if tt.name == "Opus" {
				want = append(want, ogg.EndAfter(live.file.Units[live.next-1].Data, live.file.Key)...)
			}
			if want = append(want, units(file.Units)...); !bytes.Equal(got, want) {
				t.Errorf("the listener received %d bytes, want the stream's and then the file's, %d:\n%x\n%x", len(got), len(want), got, want)
			}
			eventually.True(t, 5*time.Second, "the end to be logged", func() bool {
				return strings.Contains(h.logs.String(), "because the stream it was playing ended.") && strings.Contains(h.logs.String(), "postroll_file=bye")
			})
		})
	}
}

// TestPostrollPace checks that a file longer than what is sent ahead goes
// out as fast as it plays.
func TestPostrollPace(t *testing.T) {
	t.Parallel()
	h := postrollHarness(t, audiofiletest.Write(t, "bye", audiofiletest.MP3(115)), nil) // 3 seconds.
	live := newLiveSource(t, h.mount, audiofiletest.MP3(50))
	live.play(5)
	_, br, _ := h.get(t, "GET /live HTTP/1.1")
	readN(t, br, 417)
	live.src.Close()
	start := time.Now()
	if got := len(rest(t, br)); got != 115*417 {
		t.Errorf("the listener received %d bytes of the file, want %d", got, 115*417)
	}
	if d := time.Since(start); d < 900*time.Millisecond || d > 3*time.Second {
		t.Errorf("a file of 3 seconds, of which 2 are sent ahead, took %s", d)
	}
}

// TestPostrollAtLimit checks that a listener whose time is up hears the
// file while the stream goes on for the others, and that its title comes
// with it.
func TestPostrollAtLimit(t *testing.T) {
	t.Parallel()
	h := postrollHarness(t, audiofiletest.Write(t, "bye", audiofiletest.Opus(7, 2, true)), func(mc *config.Mount) {
		mc.MaxListenerDuration = config.Duration(time.Second)
		mc.PrerollFile = mc.PostrollFile
	})
	live := newLiveSource(t, h.mount, audiofiletest.Opus(1, 30, false))
	live.play(5)
	_, br, _ := h.get(t, "GET /live HTTP/1.1")
	live.play(5)
	// The next page comes once the listener's time is up, and ends the
	// stream's link with audio.
	time.Sleep(1300 * time.Millisecond)
	live.play(1)
	last := bytes.Clone(live.file.Units[live.next-1].Data)
	ogg.SetEOS(last)
	got := rest(t, br)
	if !bytes.Contains(got, last) {
		t.Error("the stream's link does not end with its next page")
	}
	// The same file before and after the stream: three links, whose
	// serial numbers differ, each ended.
	var links []uint32
	open := false
	for len(got) > 0 {
		p, st := ogg.Parse(got)
		if st != codec.Valid {
			t.Fatal("the listener received a page that is not whole")
		}
		if p.BOS() {
			if open {
				t.Error("a link starts before the one before it has ended")
			}
			links, open = append(links, p.Serial), true
		}
		if p.Serial != links[len(links)-1] {
			t.Errorf("a page of %d follows in the link %d", p.Serial, links[len(links)-1])
		}
		if p.EOS() {
			if !open {
				t.Error("a link ends twice")
			}
			open = false
		}
		got = got[p.Length:]
	}
	if len(links) != 3 || links[0] == links[1] || links[1] == links[2] || links[0] == links[2] || open {
		t.Errorf("the listener received the links %d, the last one open: %v; want 3 that differ", links, open)
	}
	eventually.True(t, 5*time.Second, "the end to be logged", func() bool {
		return strings.Contains(h.logs.String(), "because the mount's max_listener_duration has passed.")
	})
}

// TestPostrollTitle checks the title that comes with the file.
func TestPostrollTitle(t *testing.T) {
	t.Parallel()
	h := postrollHarness(t, audiofiletest.Write(t, "bye", audiofiletest.MP3(40)), func(mc *config.Mount) {
		mc.PostrollTitle, mc.IcyMetaint = "Goodbye", 1024
	})
	live := newLiveSource(t, h.mount, audiofiletest.MP3(50))
	live.src.SetMetadata(meta.NewBlock("Live song"))
	live.play(5)
	_, br := h.getICY(t)
	live.play(4)
	live.src.Close()
	got := string(rest(t, br))
	song, bye := strings.Index(got, "StreamTitle='Live song'"), strings.Index(got, "StreamTitle='Goodbye'")
	if song < 0 || bye < song {
		t.Errorf("the stream's title is at %d and the file's at %d, want one after the other", song, bye)
	}
}

// TestPostrollLeftOut checks when listeners do not hear the file.
func TestPostrollLeftOut(t *testing.T) {
	for _, tt := range []struct {
		name string
		file []byte
		end  func(t *testing.T, h *harness, live *liveSource)
	}{
		{"another format", audiofiletest.FLAC(12), func(_ *testing.T, _ *harness, live *liveSource) { live.src.Close() }},
		{"a kick", audiofiletest.MP3(40), func(t *testing.T, h *harness, _ *liveSource) {
			if list := h.mount.ListListeners(); len(list) != 1 || !h.mount.Kick(list[0].ID) {
				t.Fatalf("listeners %+v", list)
			}
		}},
		{"another stream", audiofiletest.MP3(40), func(t *testing.T, h *harness, live *liveSource) {
			// It takes the mount while listeners wait for the first
			// source to come back.
			live.src.Close()
			newLiveSource(t, h.mount, audiofiletest.ADTS(50)).play(2)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := postrollHarness(t, audiofiletest.Write(t, "bye", tt.file), func(mc *config.Mount) {
				if tt.name == "another stream" {
					mc.ReconnectGrace = config.Duration(time.Minute)
				}
			})
			live := newLiveSource(t, h.mount, audiofiletest.MP3(50))
			live.play(5)
			_, br, _ := h.get(t, "GET /live HTTP/1.1")
			if got := readN(t, br, 417); got != string(live.file.Units[4].Data) {
				t.Fatal("the listener did not receive the stream")
			}
			tt.end(t, h, live)
			got, _ := io.ReadAll(br) // A kicked listener's connection may end either way.
			if len(got) > 0 {
				t.Errorf("after the stream, the listener received %d bytes, want none", len(got))
			}
		})
	}
}

// TestLastPagesShared checks that the page that ends a link is made once
// for every listener that ends it after the same page of the ring, is a
// valid last page, and leaves the ring's page as it was.
func TestLastPagesShared(t *testing.T) {
	data := oggtest.Page(7, 3, 0, 960, false, make([]byte, 4000))
	other := oggtest.Page(7, 4, 0, 1920, false, make([]byte, 4000))
	var pages lastPages
	first := pages.of(data)
	if p, st := ogg.Parse(first); st != codec.Valid || !p.EOS() || p.Sequence != 3 {
		t.Fatalf("the last page is %+v, %v, want a valid end-of-stream page", p, st)
	}
	if p, _ := ogg.Parse(data); p.EOS() {
		t.Error("the ring's page was marked as the last")
	}
	if again := pages.of(data); &again[0] != &first[0] {
		t.Error("a second listener got a copy of its own")
	}
	if next := pages.of(other); &next[0] == &first[0] {
		t.Error("another page of the ring got the first one's copy")
	}
	var none *lastPages
	if p, st := ogg.Parse(none.of(data)); st != codec.Valid || !p.EOS() {
		t.Error("a nil lastPages did not make a last page")
	}
}
