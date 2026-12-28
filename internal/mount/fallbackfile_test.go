// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package mount

import (
	"bytes"
	"encoding/binary"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/mp3/mp3test"
	"github.com/xogium/skywave/internal/codec/ogg"
	"github.com/xogium/skywave/internal/codec/ogg/oggtest"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/observe/observetest"
	"github.com/xogium/skywave/internal/stream"
)

// fileFrames is how many frames the MP3 files of these tests hold, and
// frameTime how long each lasts.
const (
	fileFrames = 50
	frameTime  = 1152 * time.Second / 44100
)

// stereoKey and monoKey are the codec keys of MP3 sources that the files
// of mp3Path match and do not match.
const (
	stereoKey = "codec=mpeg mpeg_version=1 layer=3 sample_rate=44100 channels=2"
	monoKey   = "codec=mpeg mpeg_version=1 layer=3 sample_rate=44100 channels=1"
)

// mp3Path writes an MP3 file whose frame i is filled with first+i, and
// returns its path.
func mp3Path(t *testing.T, name string, first byte) string {
	t.Helper()
	var b []byte
	for i := range byte(fileFrames) {
		b = append(b, mp3test.Frame(first+i)...)
	}
	return writeAudio(t, name, b)
}

func writeAudio(t *testing.T, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// withFile returns a listed mount at path with a fallback and a
// fallback_file.
func withFile(path, fallback, file string) config.Mount {
	mc := listed(path, fallback)
	mc.FallbackFile = file
	return mc
}

// fills reads what rd has and returns the fill byte of each MP3 frame.
func fills(t *testing.T, rd *stream.Reader) []byte {
	t.Helper()
	var out []byte
	for {
		c, ok, err := rd.Next()
		if err != nil {
			t.Fatalf("the listener's Next = %v", err)
		}
		if !ok {
			return out
		}
		if len(c.Data) != mp3test.FrameSize {
			t.Fatalf("the listener received a chunk of %d bytes, which is not a frame", len(c.Data))
		}
		out = append(out, c.Data[len(c.Data)-1])
	}
}

// checkLoop checks that got is the file whose first frame is first,
// played from its start again and again.
func checkLoop(t *testing.T, got []byte, first byte) {
	t.Helper()
	for i, b := range got {
		if want := first + byte(i%fileFrames); b != want {
			t.Fatalf("frame %d of the file's stream is %d, want %d", i, b, want)
		}
	}
}

// mp3Source attaches a source with key to m and writes one frame of fill.
func mp3Source(t *testing.T, m *Mount, key string, fill byte) *Source {
	t.Helper()
	src, err := m.Attach("audio/mpeg", noStop)
	if err != nil {
		t.Fatal(err)
	}
	src.SetKey(key)
	src.Write(mp3test.Frame(fill))
	return src
}

func TestFallbackFileLoops(t *testing.T) {
	path := mp3Path(t, "back soon.mp3", 1)
	synctest.Test(t, func(t *testing.T) {
		live := withFile("/live", "", path)
		live.FallbackFileTitle = "We'll be right back"
		live.ReconnectGrace = config.Duration(3 * time.Second)
		reg, logs := fallbackRegistryWith(t, func(mc *config.Mount) { *mc = live }, [2]string{"/live", ""})
		m := reg.Lookup("/live")

		// Before any source, the file plays from startup.
		time.Sleep(time.Second)
		if st := m.Status(); !st.PlayingFallback || !st.PlayingFallbackFile || st.FallbackFile != "back soon.mp3" || st.Title != "We'll be right back" {
			t.Errorf("at startup, Status = %+v", st)
		}
		src := mp3Source(t, m, stereoKey, 200)
		synctest.Wait()
		rd, _, _ := m.Output().Join(0)
		if st := m.Status(); st.PlayingFallback || st.PlayingFallbackFile || st.Title != "" {
			t.Errorf("with a source, Status = %+v", st)
		}
		src.Write(mp3test.Frame(201))
		synctest.Wait()
		if got := fills(t, rd); !bytes.Equal(got, []byte{201}) {
			t.Fatalf("the listener received %v from the source", got)
		}

		// The source leaves: the file plays from its start, at the pace
		// of its audio, for as long as it takes.
		src.Close()
		start := time.Now()
		var got []byte
		for range 6 * 60 {
			time.Sleep(10 * time.Second)
			got = append(got, fills(t, rd)...)
		}
		checkLoop(t, got, 1)
		audio, elapsed := time.Duration(len(got))*frameTime, time.Since(start)
		if ahead := audio - elapsed; ahead < -frameTime || ahead > 2*frameTime {
			t.Errorf("after %s, %s of audio was sent", elapsed, audio)
		}
		if n := len(m.Output().History().Entries()); n != 1 {
			t.Errorf("the metadata history has %d entries, want the file's title once", n)
		}

		// A source takes over between two frames, and when it leaves
		// the file starts over, not where it was.
		src = mp3Source(t, m, stereoKey, 202)
		synctest.Wait()
		if got := fills(t, rd); len(got) == 0 || got[len(got)-1] != 202 {
			t.Fatalf("the listener received %v when the source came back", got)
		}
		src.Close()
		time.Sleep(2 * time.Second)
		got = fills(t, rd)
		if len(got) < fileFrames {
			t.Fatalf("the listener received %d frames in 2 seconds", len(got))
		}
		checkLoop(t, got, 1)
		// It comes back within reconnect_grace, so nothing is announced.
		mp3Source(t, m, stereoKey, 203)
		want := []string{"fallback_started /live", "fallback_ended /live source", "fallback_started /live", "fallback_ended /live source"}
		if got := fallbackEvents(reg); !slices.Equal(got, want) {
			t.Errorf("events = %v, want %v", got, want)
		}
		for _, e := range reg.events.(*observetest.Events).Get() {
			if f := observetest.Field(e, "fallback_file"); f != "back soon.mp3" || observetest.Field(e, "fallback") != "" {
				t.Errorf("the event %s has fallback_file %q and fallback %q", e.Name, f, observetest.Field(e, "fallback"))
			}
		}
		if !strings.Contains(logs.String(), `now receive its fallback_file, played in a loop." mount=/live fallback_file="back soon.mp3"`) {
			t.Errorf("the log does not say that the file plays:\n%s", logs)
		}
	})
}

func TestFallbackFileAfterMount(t *testing.T) {
	path := mp3Path(t, "x.mp3", 1)
	synctest.Test(t, func(t *testing.T) {
		live := withFile("/live", "/auto", path)
		reg, _ := fallbackRegistryWith(t, func(mc *config.Mount) {
			if mc.Path == "/live" {
				*mc = live
			}
		}, [2]string{"/live", "/auto"}, [2]string{"/auto", ""})
		m := reg.Lookup("/live")
		synctest.Wait()
		auto := mp3Source(t, reg.Lookup("/auto"), stereoKey, 100)
		synctest.Wait()
		src := mp3Source(t, m, stereoKey, 200)
		rd, _, _ := m.Output().Join(0)

		// /auto has a stream, so it comes before the file.
		src.Close()
		synctest.Wait()
		auto.Write(mp3test.Frame(101))
		time.Sleep(time.Second)
		if got := fills(t, rd); !bytes.Equal(got, []byte{101}) {
			t.Fatalf("the listener received %v, want /auto's frame", got)
		}
		// /auto's stream ends, so the file plays, until /auto has one
		// again. Something that does not play on /live does not
		// interrupt the file.
		auto.Close()
		time.Sleep(3 * time.Second)
		got := fills(t, rd)
		mono := mp3Source(t, reg.Lookup("/auto"), monoKey, 102)
		time.Sleep(3 * time.Second)
		got = append(got, fills(t, rd)...)
		mono.Close()
		time.Sleep(3 * time.Second)
		got = append(got, fills(t, rd)...)
		if len(got) < 9*38 {
			t.Fatalf("the listener received %d frames of the file in 9 seconds", len(got))
		}
		checkLoop(t, got, 1)
		auto = mp3Source(t, reg.Lookup("/auto"), stereoKey, 103)
		synctest.Wait()
		auto.Write(mp3test.Frame(104))
		time.Sleep(time.Second)
		if got = fills(t, rd); len(got) == 0 || got[len(got)-1] != 104 {
			t.Fatalf("the listener received %v once /auto had a stream again, want its frame 104 last", got)
		}
		if st := m.Status(); !st.PlayingFallback || st.PlayingFallbackFile {
			t.Errorf("Status = %+v, want /auto's stream playing", st)
		}
		var events []string
		for _, e := range fallbackEvents(reg) {
			if strings.Contains(e, "/live") {
				events = append(events, e)
			}
		}
		want := []string{
			// At startup the file plays, then /auto, then /live's source.
			"fallback_started /live", "fallback_ended /live fallback_available",
			"fallback_started /live", "fallback_ended /live source",
			"fallback_started /live", "fallback_ended /live no_stream",
			"fallback_started /live", "fallback_ended /live fallback_available",
			"fallback_started /live",
		}
		if !slices.Equal(events, want) {
			t.Errorf("events = %q, want %q", events, want)
		}
	})
}

// TestFallbackFileWhileTheFallbackWaits checks that a mount plays its
// file as soon as its fallback has lost its source too, rather than
// waiting through the fallback's reconnect_grace with it, also when the
// fallback that waits is further down the chain, and that each source
// takes its place again as it returns.
func TestFallbackFileWhileTheFallbackWaits(t *testing.T) {
	path := mp3Path(t, "x.mp3", 1)
	// A mount that falls back to another joins its stream at the next
	// frame, so one frame is not enough to be heard down the chain.
	play := func(src *Source, fill byte) {
		synctest.Wait()
		for range 4 {
			src.Write(mp3test.Frame(fill))
			time.Sleep(250 * time.Millisecond)
		}
	}
	for _, middle := range []string{"", "/middle"} {
		t.Run("through "+middle, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				mounts := [][2]string{{"/live", "/auto"}, {"/auto", ""}}
				if middle != "" {
					mounts = [][2]string{{"/live", middle}, {middle, "/auto"}, {"/auto", ""}}
				}
				reg, _ := fallbackRegistryWith(t, func(mc *config.Mount) {
					if mc.Path == "/live" {
						mc.FallbackFile = path
					}
					mc.ReconnectGrace = config.Duration(3 * time.Second)
				}, mounts...)
				synctest.Wait()
				auto := mp3Source(t, reg.Lookup("/auto"), stereoKey, 99)
				synctest.Wait()
				play(auto, 100)
				src := mp3Source(t, reg.Lookup("/live"), stereoKey, 200)
				synctest.Wait()
				rd, _, _ := reg.Lookup("/live").Output().Join(0)
				src.Close()
				play(auto, 101)
				if got := fills(t, rd); !bytes.Equal(got, []byte{101, 101, 101, 101}) {
					t.Fatalf("the listener received %v, want /auto's frames", got)
				}

				// /auto writes a last frame and loses its source: the
				// frame arrives, then the file from its start, through
				// /auto's reconnect_grace and past it.
				auto.Write(mp3test.Frame(102))
				auto.Close()
				var got []byte
				for second := range 5 {
					time.Sleep(time.Second)
					now := fills(t, rd)
					if len(now) < 38 {
						t.Errorf("the listener received %d frames in second %d without a source, want at least 38", len(now), second+1)
					}
					got = append(got, now...)
				}
				if got[0] != 102 {
					t.Errorf("the listener received frame %d first, want the last one of /auto's source", got[0])
				}
				checkLoop(t, got[1:], 1)

				auto = mp3Source(t, reg.Lookup("/auto"), stereoKey, 103)
				play(auto, 104)
				if got = fills(t, rd); len(got) == 0 || got[len(got)-1] != 104 {
					t.Fatalf("the listener received %v once /auto had a source again, want its frame 104 last", got)
				}
				// A source that comes back within the grace time takes
				// over from the file too.
				auto.Close()
				time.Sleep(time.Second)
				checkLoop(t, fills(t, rd), 1)
				auto = mp3Source(t, reg.Lookup("/auto"), stereoKey, 105)
				play(auto, 106)
				if got = fills(t, rd); len(got) == 0 || got[len(got)-1] != 106 {
					t.Fatalf("the listener received %v once /auto's source was back within reconnect_grace, want its frame 106 last", got)
				}
				src = mp3Source(t, reg.Lookup("/live"), stereoKey, 201)
				synctest.Wait()
				if got = fills(t, rd); !bytes.Equal(got, []byte{201}) {
					t.Errorf("the listener received %v once /live had a source again, want its frame 201", got)
				}
				src.Close()
			})
		})
	}
}

// opusPath writes an Ogg Opus file of two one-second pages and returns
// its path.
func opusPath(t *testing.T, serial uint32) string {
	t.Helper()
	tags := []byte("OpusTags\x00\x00\x00\x00\x01\x00\x00\x00")
	tags = binary.LittleEndian.AppendUint32(tags, uint32(len("TITLE=Back soon")))
	tags = append(tags, "TITLE=Back soon"...)
	b := oggtest.Page(serial, 0, oggtest.BOS, 0, false, []byte("OpusHead\x01\x02\x38\x01\x80\xbb\x00\x00\x00\x00\x00"))
	b = append(b, oggtest.Page(serial, 1, 0, 0, false, tags)...)
	b = append(b, oggtest.Page(serial, 2, 0, 48000, false, oggtest.OpusSecond(1)...)...)
	b = append(b, oggtest.Page(serial, 3, oggtest.EOS, 96000, false, oggtest.OpusSecond(2)...)...)
	return writeAudio(t, "back.opus", b)
}

// TestFallbackFileOggLinks plays an Ogg file on a mount and on another
// that falls back to it, and checks that on both each pass is a whole
// link of its own, with a serial number other than the last one's.
func TestFallbackFileOggLinks(t *testing.T) {
	path := opusPath(t, 7)
	synctest.Test(t, func(t *testing.T) {
		reg, _ := fallbackRegistryWith(t, func(mc *config.Mount) {
			if mc.Path == "/auto" {
				*mc = withFile("/auto", "", path)
			}
		}, [2]string{"/live", "/auto"}, [2]string{"/auto", ""})
		time.Sleep(time.Second / 2)
		for _, p := range []string{"/auto", "/live"} {
			m := reg.Lookup(p)
			rd, _, ok := m.Output().Join(0)
			if !ok {
				t.Fatalf("%s plays nothing", p)
			}
			tracker := ogg.NewTracker()
			links, ended := 0, true
			var serial uint32
			var samples int64
			for range 100 {
				time.Sleep(time.Second)
				bufs, err := rd.Read(nil, 1<<20)
				if err != nil {
					t.Fatal(err)
				}
				for data := bytes.Join(bufs, nil); len(data) > 0; {
					page, st := ogg.Parse(data)
					if st != codec.Valid {
						t.Fatalf("%s sent a page that is not whole, or whose checksum is wrong", p)
					}
					if page.BOS() {
						if !ended || links > 0 && page.Serial == serial {
							t.Fatalf("on %s, link %d starts with serial %d after %d, which had ended: %v", p, links, page.Serial, serial, ended)
						}
						links, serial = links+1, page.Serial
					} else if page.Serial != serial {
						t.Fatalf("%s sent a page of %d in the link of %d", p, page.Serial, serial)
					}
					if _, err := tracker.Next(bytes.Clone(data[:page.Length])); err != nil {
						t.Fatal(err)
					}
					n, _ := tracker.TakeMedia()
					samples += n
					ended = page.EOS()
					data = data[page.Length:]
				}
			}
			if links < 50 || samples < 99*48000 || samples > 103*48000 {
				t.Errorf("%s sent %d links and %d samples in 100 seconds", p, links, samples)
			}
			if title := m.Status().Title; title != "Back soon" {
				t.Errorf("%s has the title %q, want the file's own", p, title)
			}
		}
	})
}

func TestFallbackFileRefused(t *testing.T) {
	path := mp3Path(t, "x.mp3", 1)
	synctest.Test(t, func(t *testing.T) {
		live := withFile("/live", "", path)
		live.ReconnectGrace = config.Duration(3 * time.Second)
		reg, logs := fallbackRegistryWith(t, func(mc *config.Mount) { *mc = live }, [2]string{"/live", ""})
		m := reg.Lookup("/live")
		src := mp3Source(t, m, monoKey, 200)
		rd, _, _ := m.Output().Join(0)
		m.CheckFiles(stereoKey, slog.New(slog.NewTextHandler(logs, nil)))
		if strings.Contains(logs.String(), "SW-FALLBACK-FILE-MISMATCH") {
			t.Errorf("a source that matches the file was warned about:\n%s", logs)
		}
		m.CheckFiles(monoKey, slog.New(slog.NewTextHandler(logs, nil)))
		if !strings.Contains(logs.String(), `id=SW-FALLBACK-FILE-MISMATCH fallback_file=x.mp3 differences="channels 2 instead of 1"`) {
			t.Errorf("the mismatch was not warned about:\n%s", logs)
		}
		src.Close()
		time.Sleep(2 * time.Second)
		if got := fills(t, rd); len(got) != 0 {
			t.Errorf("the listener received %v while waiting", got)
		}
		time.Sleep(2 * time.Second)
		if _, _, err := rd.Next(); !errors.Is(err, stream.ErrEnded) {
			t.Errorf("after reconnect_grace, Next = %v, want the stream's end", err)
		}
		if !strings.Contains(logs.String(), `id=SW-FALLBACK-REFUSED fallback_file=x.mp3 fallback_content_type=audio/mpeg differences="channels 2 instead of 1"`) {
			t.Errorf("the refusal was not logged:\n%s", logs)
		}
	})
}

func TestFallbackFileReload(t *testing.T) {
	one, two := mp3Path(t, "one.mp3", 1), mp3Path(t, "two.mp3", 100)
	synctest.Test(t, func(t *testing.T) {
		reg, logs := fallbackRegistryWith(t, func(mc *config.Mount) { *mc = withFile("/live", "", one) }, [2]string{"/live", ""})
		defaults := testMount("").MountSettings
		m := reg.Lookup("/live")
		time.Sleep(time.Second)
		rd, _, _ := m.Output().Join(1 << 20)
		// The same file goes on where it was, and stays in memory once.
		was := m.settings.Load().file
		if got := reload(t, reg, defaults, withFile("/live", "", one)); len(got.Fallback) != 0 {
			t.Errorf("a reload with the same file switched %v", got.Fallback)
		}
		if m.settings.Load().file != was {
			t.Error("a reload with the same file keeps a second copy of it")
		}
		time.Sleep(3 * time.Second)
		checkLoop(t, fills(t, rd), 1)
		// Another one plays at once, from its start.
		if got := reload(t, reg, defaults, withFile("/live", "", two)); !slices.Equal(got.Fallback, []string{"/live"}) {
			t.Errorf("a reload with another file switched %v", got.Fallback)
		}
		time.Sleep(3 * time.Second)
		got := fills(t, rd)
		checkLoop(t, got[slices.Index(got, 100):], 100)
		// A source whose format it does not match is warned about.
		reload(t, reg, defaults, withFile("/live", "", one))
		src := mp3Source(t, m, monoKey, 200)
		synctest.Wait()
		before := len(logs.String())
		reload(t, reg, defaults, withFile("/live", "", two))
		if !strings.Contains(logs.String()[before:], "SW-FALLBACK-FILE-MISMATCH") {
			t.Errorf("a reload gave a connected source's mount a file it does not match, without a warning:\n%s", logs)
		}
		// Without a file, the stream ends when the source leaves.
		reload(t, reg, defaults, listed("/live", ""))
		src.Close()
		synctest.Wait()
		if _, _, ok := m.Output().Join(0); ok {
			t.Error("the mount still plays after its file was removed")
		}
	})
}

func TestFallbackFileUnusable(t *testing.T) {
	vorbis := append([]byte("\x01vorbis\x00\x00\x00\x00\x02\x44\xac\x00\x00"), make([]byte, 14)...)
	b := oggtest.Page(1, 0, oggtest.BOS, 0, false, vorbis)
	b = append(b, oggtest.Page(1, 1, 0, 0, false, []byte("\x03vorbis\x00\x00\x00\x00\x00\x00\x00\x00\x01"), []byte("\x05vorbis"))...)
	b = append(b, oggtest.Page(1, 2, oggtest.EOS, 88200, false, oggtest.OpusSecond(1)...)...)
	for path, want := range map[string]string{
		filepath.Join(t.TempDir(), "missing.mp3"):  "could not be opened",
		writeAudio(t, "text.mp3", []byte("words")): "it is not MP3, AAC in ADTS, Ogg or native FLAC",
		writeAudio(t, "music.ogg", b):              "the stream is vorbis",
	} {
		_, err := NewRegistry(testMount("").MountSettings, []config.Mount{withFile("/live", "", path)}, 0)
		if err == nil || !strings.Contains(err.Error(), "mount /live has a fallback_file that cannot be used: the audio file "+path) || !strings.Contains(err.Error(), want) {
			t.Errorf("with %s, NewRegistry = %v, want %q", filepath.Base(path), err, want)
		}
		mc := listed("/live", "")
		mc.PrerollFile = path
		_, err = NewRegistry(testMount("").MountSettings, []config.Mount{mc}, 0)
		if err == nil || !strings.Contains(err.Error(), "mount /live has a preroll_file that cannot be used: the audio file "+path) || !strings.Contains(err.Error(), want) {
			t.Errorf("with the preroll_file %s, NewRegistry = %v, want %q", filepath.Base(path), err, want)
		}
	}
}
