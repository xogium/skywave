// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package httpstream

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"hash/maphash"
	"io"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/xogium/skywave/internal/audiofile"
	"github.com/xogium/skywave/internal/audiofile/audiofiletest"
	"github.com/xogium/skywave/internal/auth/authtest"
	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/mp3"
	"github.com/xogium/skywave/internal/codec/ogg"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/eventually"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/observe/observetest"
	"github.com/xogium/skywave/internal/stream"
)

// liveSource plays a file's units to a mount as a source would.
type liveSource struct {
	src   *mount.Source
	file  *audiofile.File
	setup bool
	next  int
}

// newLiveSource attaches a source of the stream data holds to m.
func newLiveSource(t *testing.T, m *mount.Mount, data []byte) *liveSource {
	t.Helper()
	f, err := audiofile.Parse("live", data)
	if err != nil {
		t.Fatal(err)
	}
	src, err := m.Attach(f.ContentType, func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(src.Close)
	src.SetKey(f.Key)
	return &liveSource{src: src, file: f}
}

// play writes the source's next n units that hold audio.
func (l *liveSource) play(n int) {
	for n > 0 {
		u := l.file.Units[l.next]
		l.next++
		if u.Role == codec.Setup {
			l.src.WriteMedia(u.Data, false, u.Media)
			continue
		}
		if !l.setup && len(l.file.Setup) > 0 {
			l.src.SetSetup(stream.NewSetup(l.file.Setup...))
		}
		l.setup = true
		l.src.WriteMedia(u.Data, true, u.Media)
		n--
	}
}

// units returns the data of units, one after another.
func units(list []audiofile.Unit) []byte {
	var b []byte
	for _, u := range list {
		b = append(b, u.Data...)
	}
	return b
}

// loaded returns the file at path as a mount loads it.
func loaded(t *testing.T, path string) *audiofile.File {
	t.Helper()
	f, err := audiofile.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// prerollHarness serves a mount whose preroll_file is the file at path,
// as changed by change if it is not nil.
func prerollHarness(t *testing.T, path string, change func(*config.Mount)) *harness {
	t.Helper()
	return newHarnessFor(t, testMountWith(t, func(mc *config.Mount) {
		mc.PrerollFile, mc.BurstSize = path, 1
		if change != nil {
			change(mc)
		}
	}), 100)
}

// TestPrerollReplacesLive checks, with MP3, that a listener hears the
// whole file and then the stream from where the file's length takes it,
// receives no more of the file than the live audio that went by, and is
// sent the first live frames without the data that they lack.
func TestPrerollReplacesLive(t *testing.T) {
	path := audiofiletest.Write(t, "hello.mp3", audiofiletest.MP3(50))
	file := loaded(t, path)
	h := prerollHarness(t, path, func(mc *config.Mount) { mc.BurstSize = 10 * 417 })
	live := newLiveSource(t, h.mount, audiofiletest.MP3(200))
	live.play(100)

	_, br, _ := h.get(t, "GET /live HTTP/1.1")
	// The burst holds frames 90 to 99, so as much of the file.
	if got := readN(t, br, 10*417); got != string(units(file.Units[:10])) {
		t.Fatal("the burst does not hold the file's first 10 frames")
	}
	live.play(1)
	if got := readN(t, br, 417); got != string(file.Units[10].Data) {
		t.Fatal("one frame of the stream did not bring the file's next one")
	}
	live.play(39)
	if got := readN(t, br, 39*417); got != string(units(file.Units[11:])) {
		t.Fatal("the rest of the file does not follow")
	}
	// The stream goes on at frame 140, 50 after the start.
	live.play(10)
	got := []byte(readN(t, br, 10*417))
	if !mp3.Silent(got) || !mp3.Standalone(got) {
		t.Error("the first live frame still refers to data the listener does not have")
	}
	if want := units(live.file.Units[140:150]); !bytes.Equal(got[40:417], want[40:417]) || !bytes.Equal(got[2*417:], want[2*417:]) {
		t.Error("the stream does not go on 50 frames after the burst began")
	}
}

// TestPrerollOgg checks that the file is a link of its own in an Ogg
// stream, whole and ended, and that the stream's own headers follow.
func TestPrerollOgg(t *testing.T) {
	path := audiofiletest.Write(t, "hello.opus", audiofiletest.Opus(7, 3, false))
	h := prerollHarness(t, path, nil)
	live := newLiveSource(t, h.mount, audiofiletest.Opus(7, 30, false))
	live.play(5)
	// The mount's own copy, whose serial number no other has.
	rd, _, _ := h.mount.Output().Join(0)
	file := h.mount.Preroll(rd).File

	_, br, _ := h.get(t, "GET /live HTTP/1.1")
	live.play(2)
	want := units(file.Units)
	if got := readN(t, br, len(want)); got != string(want) {
		t.Fatal("the listener did not receive the whole file")
	}
	if p, st := ogg.Parse(file.Units[len(file.Units)-1].Data); st != codec.Valid || !p.EOS() || p.Serial == 7 {
		t.Errorf("the file's last page is %+v, want the end of a link with a serial number of its own", p)
	}
	live.play(1)
	// Live pages 4, 5 and 6 went by; 7 comes next, after the headers.
	want = append(bytes.Join(live.file.Setup, nil), live.file.Units[len(live.file.Setup)+7].Data...)
	if got := readN(t, br, len(want)); got != string(want) {
		t.Errorf("after the file came %x, want the stream's headers and its page 7, %x", got, want)
	}
}

// TestPrerollFLAC checks that a native FLAC listener receives the
// stream's STREAMINFO once, before the file's frames.
func TestPrerollFLAC(t *testing.T) {
	path := audiofiletest.Write(t, "hello.flac", audiofiletest.FLAC(12))
	file := loaded(t, path)
	h := prerollHarness(t, path, nil)
	live := newLiveSource(t, h.mount, audiofiletest.FLAC(40))
	live.play(5)
	_, br, _ := h.get(t, "GET /live HTTP/1.1")
	live.play(12)
	want := append(bytes.Join(live.file.Setup, nil), units(file.Units)...)
	want = append(want, live.file.Units[16].Data...)
	if got := readN(t, br, len(want)); got != string(want) {
		t.Error("the listener did not receive STREAMINFO, the file's frames and then the stream's frame 16")
	}
}

// TestPrerollMismatch checks that a file in another format than the
// stream, such as FLAC before AAC, is left out: the listener receives the
// stream as if the mount had no such file.
func TestPrerollMismatch(t *testing.T) {
	for _, tt := range []struct {
		name       string
		file, live []byte
	}{
		{"FLAC before AAC", audiofiletest.FLAC(12), audiofiletest.ADTS(100)},
		{"native FLAC before Opus", audiofiletest.FLAC(12), audiofiletest.Opus(1, 100, false)},
		{"AAC before MP3", audiofiletest.ADTS(50), audiofiletest.MP3(100)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := prerollHarness(t, audiofiletest.Write(t, "hello", tt.file), nil)
			live := newLiveSource(t, h.mount, tt.live)
			live.play(20)
			logs := &observetest.Logs{}
			h.mount.CheckFiles(live.file.Key, slog.New(slog.NewTextHandler(logs, nil)))
			if !strings.Contains(logs.String(), "id=SW-ROLL-MISMATCH preroll_file=hello differences=") {
				t.Errorf("the mismatch was not logged:\n%s", logs)
			}
			_, br, head := h.get(t, "GET /live HTTP/1.1")
			if !strings.Contains(head, "Content-Type: "+live.file.ContentType+"\r\n") {
				t.Errorf("head = %q", head)
			}
			want := live.file.Units[live.next-1].Data
			if live.file.Setup != nil {
				want = append(bytes.Join(live.file.Setup, nil), want...)
			}
			if got := readN(t, br, len(want)); got != string(want) {
				t.Errorf("the listener received %x, want the stream alone, %x", got, want)
			}
		})
	}
}

// TestPrerollNothingPublished checks that a listener who connects before
// the source has sent anything receives the stream alone.
func TestPrerollNothingPublished(t *testing.T) {
	h := prerollHarness(t, audiofiletest.Write(t, "hello.mp3", audiofiletest.MP3(50)), nil)
	live := newLiveSource(t, h.mount, audiofiletest.MP3(100))
	_, br, _ := h.get(t, "GET /live HTTP/1.1")
	live.play(3)
	if got := readN(t, br, 3*417); got != string(units(live.file.Units[:3])) {
		t.Error("the listener did not receive the stream's first frames")
	}
}

// TestPrerollRepeat checks who hears the file again.
func TestPrerollRepeat(t *testing.T) {
	path := audiofiletest.Write(t, "hello.mp3", audiofiletest.MP3(50))
	first := string(loaded(t, path).Units[0].Data)
	for _, after := range []time.Duration{0, time.Hour} {
		t.Run(after.String(), func(t *testing.T) {
			h := prerollHarness(t, path, func(mc *config.Mount) { mc.PrerollRepeatAfter = config.Duration(after) })
			live := newLiveSource(t, h.mount, audiofiletest.MP3(1000))
			live.play(10)
			// hears connects from remote and reports whether the file
			// plays, whole when whole is set, and then leaves.
			hears := func(remote string, whole bool) bool {
				c, br, _ := h.getFrom(t, "GET /live HTTP/1.1", remote)
				heard := readN(t, br, 417) == first
				if whole && heard {
					live.play(51)
					readN(t, br, 50*417)
				}
				_ = c.Close()
				eventually.True(t, 5*time.Second, "the listener to leave", func() bool {
					live.play(1)
					return h.mount.Listeners() == 0
				})
				return heard
			}
			if !hears("192.0.2.1:1000", false) || !hears("192.0.2.1:1001", true) {
				t.Fatal("a listener who had not heard the whole file did not hear it")
			}
			if got, want := hears("192.0.2.1:1002", true), after == 0; got != want {
				t.Errorf("a listener who heard the file hears it again: %v, want %v", got, want)
			}
			if !hears("192.0.2.2:1000", true) {
				t.Error("another listener does not hear the file")
			}
		})
	}
}

// TestGuests checks how long a listener is remembered, and that many of
// them do not fill the memory.
func TestGuests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gs := &guests{seed: maphash.MakeSeed(), known: make(map[guestKey]*visits)}
		arrive := func(remote, agent string) *guest { return gs.arrive("/live", remote, agent, time.Minute) }
		g := arrive("[2001:db8::1]:1000", "player")
		g.hear()
		g.hear()
		time.Sleep(time.Hour)
		for _, tt := range []struct {
			name, remote, agent string
			heard               bool
		}{
			{"the same address and player", "[2001:db8::1]:2000", "player", true},
			{"another address of the same /64", "[2001:db8::2]:2000", "player", true},
			{"another player", "[2001:db8::1]:2000", "browser", false},
			{"another network", "[2001:db8:1::1]:2000", "player", false},
		} {
			o := arrive(tt.remote, tt.agent)
			if o.heard != tt.heard {
				t.Errorf("while the listener is connected, %s has heard the file: %v, want %v", tt.name, o.heard, tt.heard)
			}
			o.leave()
		}
		if o := gs.arrive("/other", "[2001:db8::1]:2000", "player", time.Minute); o.heard {
			t.Error("the file of another mount counts as heard")
		}
		g.leave()
		time.Sleep(59 * time.Second)
		if o := arrive("[2001:db8::1]:2000", "player"); !o.heard {
			t.Error("the listener was forgotten too early")
		} else {
			o.leave()
		}
		time.Sleep(time.Minute)
		if arrive("[2001:db8::1]:2000", "player").heard {
			t.Error("the listener is still remembered a minute after leaving")
		}
		if gs.arrive("/live", "unknown", "player", time.Minute) != nil {
			t.Error("a listener without an address is remembered")
		}
		var none *guest
		none.hear()
		none.leave()

		for i := range maxGuests + 100 {
			o := arrive(fmt.Sprintf("10.%d.%d.%d:1", i>>16, i>>8&0xFF, i&0xFF), "player")
			o.hear()
			o.leave()
		}
		if n := len(gs.known); n != maxGuests {
			t.Errorf("%d listeners are remembered, want %d", n, maxGuests)
		}
		time.Sleep(time.Hour)
		for i := range maxGuests / 8 {
			o := arrive(fmt.Sprintf("10.9.%d.%d:1", i>>8&0xFF, i&0xFF), "player")
			o.hear()
		}
		if n := len(gs.known); n > maxGuests/2 {
			t.Errorf("%d listeners are still remembered long after they left", n)
		}
		// When everybody is connected, newcomers are not remembered.
		for v := range maps.Values(gs.known) {
			v.here++
		}
		for i := len(gs.known); i < maxGuests; i++ {
			gs.known[guestKey{agent: uint64(i)}] = &visits{here: 1}
		}
		late := arrive("192.0.2.1:1", "player")
		late.hear()
		late.leave()
		if n := len(gs.known); n != maxGuests {
			t.Errorf("%d listeners are remembered once the table was full, want %d", n, maxGuests)
		}
	})
}

// TestPrerollTitle checks which title listeners that ask for metadata
// see during the file and after it.
func TestPrerollTitle(t *testing.T) {
	for _, tt := range []struct {
		name, title, want string
	}{
		{"a title of its own", "Welcome", "Welcome"},
		{"none", "", "Live song"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := prerollHarness(t, audiofiletest.Write(t, "hello.mp3", audiofiletest.MP3(50)), func(mc *config.Mount) {
				mc.PrerollTitle, mc.IcyMetaint = tt.title, 1024
			})
			live := newLiveSource(t, h.mount, audiofiletest.MP3(300))
			live.src.SetMetadata(meta.NewBlock("Live song"))
			live.play(10)
			_, br := h.getICY(t)
			live.play(100)
			var titles []string
			for range 20 * 1000 / 1024 { // The file, whole.
				readN(t, br, 1024)
				if s := readTitle(t, br); s != "" && !slices.Contains(titles, s) {
					titles = append(titles, s)
				}
			}
			if !slices.Equal(titles, []string{tt.want}) {
				t.Errorf("during the file the titles were %q, want %q", titles, tt.want)
			}
			for range 15 {
				readN(t, br, 1024)
				if s := readTitle(t, br); s != "" && !slices.Contains(titles, s) {
					titles = append(titles, s)
				}
			}
			if titles[len(titles)-1] != "Live song" {
				t.Errorf("after the file the titles were %q, want the stream's last", titles)
			}
		})
	}
}

// getICY connects a listener that asks for ICY metadata.
func (h *harness) getICY(t *testing.T) (string, *bufio.Reader) {
	t.Helper()
	_, br, head := h.get(t, "GET /live HTTP/1.1\r\nIcy-MetaData: 1")
	if !strings.Contains(head, "icy-metaint: 1024\r\n") {
		t.Fatalf("head = %q, want icy-metaint: 1024", head)
	}
	return head, br
}

// readTitle reads one ICY metadata block and returns its StreamTitle.
func readTitle(t *testing.T, br *bufio.Reader) string {
	t.Helper()
	n := readN(t, br, 1)[0]
	_, title, _ := strings.Cut(readN(t, br, int(n)*16), "StreamTitle='")
	title, _, _ = strings.Cut(title, "';")
	return title
}

// TestPrerollStreamEnds checks that the file's Ogg link is ended when the
// stream ends while the file plays.
func TestPrerollStreamEnds(t *testing.T) {
	h := prerollHarness(t, audiofiletest.Write(t, "hello.opus", audiofiletest.Opus(7, 20, true)), func(mc *config.Mount) { mc.ReconnectGrace = 0 })
	live := newLiveSource(t, h.mount, audiofiletest.Opus(1, 30, false))
	live.play(5)
	_, br, _ := h.get(t, "GET /live HTTP/1.1")
	live.play(2)
	live.src.Close()
	got, err := io.ReadAll(br)
	if err != nil {
		t.Fatal(err)
	}
	var last ogg.Page
	for len(got) > 0 {
		p, st := ogg.Parse(got)
		if st != codec.Valid {
			t.Fatal("the listener received a page that is not whole")
		}
		last, got = p, got[p.Length:]
	}
	if !last.EOS() {
		t.Errorf("the last page is %+v, want one that ends the link", last)
	}
}

// TestPrerollWithoutMedia checks that the file still plays, in real time,
// before a stream that does not say how long its audio is.
func TestPrerollWithoutMedia(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, err := audiofile.Parse("x", audiofiletest.MP3(50))
		if err != nil {
			t.Fatal(err)
		}
		ring := stream.NewRing(1<<20, 1<<10, 0)
		ring.Append([]byte("live"))
		rd := ring.NewReader(1)
		p := &preroll{file: audiofile.Playback{File: f}, roll: &mount.Roll{File: f}}
		var sent [][]byte
		start := time.Now()
		for done := false; !done; {
			if sent, done, err = p.read(sent, rd, 1<<20); err != nil {
				t.Fatal(err)
			}
			time.Sleep(100 * time.Millisecond)
			ring.Append([]byte("live"))
		}
		if d := time.Since(start); len(sent) != 50 || d < f.Duration || d > f.Duration+time.Second/2 {
			t.Errorf("%d frames of a file of %s were sent in %s", len(sent), f.Duration, d)
		}
	})
}

// TestPrerollLimitsWrites checks that a file whose bitrate is far higher
// than the stream's is sent in writes of a bounded size.
func TestPrerollLimitsWrites(t *testing.T) {
	f, err := audiofile.Parse("x", audiofiletest.MP3(50))
	if err != nil {
		t.Fatal(err)
	}
	ring := stream.NewRing(1<<20, 1<<10, 0)
	ring.AppendMedia([]byte("live"), true, stream.Media{Samples: 60 * 1152, Rate: 44100})
	rd := ring.NewReader(1)
	p := &preroll{file: audiofile.Playback{File: f}, roll: &mount.Roll{File: f}}
	for done := false; !done; {
		var sent [][]byte
		if sent, done, err = p.read(nil, rd, 5000); err != nil {
			t.Fatal(err)
		}
		if n := len(bytes.Join(sent, nil)); n == 0 || n > 5000 {
			t.Fatalf("one read gave %d bytes", n)
		}
	}
	ring.Close()
	if _, _, err := (&preroll{file: audiofile.Playback{File: f}, roll: p.roll}).read(nil, rd, 5000); !errors.Is(err, stream.ErrEnded) {
		t.Errorf("at the end of the stream, read = %v", err)
	}
}

// TestPrerollMove checks that moving a listener to another mount ends the
// file, and its Ogg link, and that the other mount's stream follows.
func TestPrerollMove(t *testing.T) {
	path := audiofiletest.Write(t, "hello.opus", audiofiletest.Opus(7, 20, true))
	var mounts []config.Mount
	for _, p := range []string{"/live", "/other"} {
		mc := config.NewMount(config.DefaultMountSettings())
		mc.Path, mc.SourcePasswordHash, mc.BurstSize = p, authtest.Hash(t, "secret"), 1
		mounts = append(mounts, mc)
	}
	mounts[0].PrerollFile = path
	reg, err := mount.NewRegistry(mounts[0].MountSettings, mounts, 0)
	if err != nil {
		t.Fatal(err)
	}
	h := newHarnessFor(t, reg.Lookup("/live"), 100)
	live := newLiveSource(t, h.mount, audiofiletest.Opus(1, 30, false))
	other := newLiveSource(t, reg.Lookup("/other"), audiofiletest.Opus(2, 30, false))
	live.play(5)
	other.play(5)
	_, br, _ := h.get(t, "GET /live HTTP/1.1")
	rd, _, _ := h.mount.Output().Join(0)
	file := h.mount.Preroll(rd).File
	want := units(file.Units[:3])
	if got := readN(t, br, len(want)); got != string(want) {
		t.Fatal("the listener did not receive the start of the file")
	}
	if res, err := h.mount.MoveListeners(reg.Lookup("/other")); err != nil || res.Moved != 1 {
		t.Fatalf("MoveListeners = %+v, %v", res, err)
	}
	eventually.True(t, 5*time.Second, "the listener to move", func() bool {
		return strings.Contains(h.logs.String(), "A listener was moved to another mount.")
	})
	other.play(1)
	want = slices.Concat(ogg.EndAfter(file.Units[2].Data, file.Key), bytes.Join(other.file.Setup, nil), other.file.Units[7].Data)
	if got := readN(t, br, len(want)); got != string(want) {
		t.Errorf("after the move came %x, want the end of the file's link and the other mount's stream, %x", got, want)
	}
}
