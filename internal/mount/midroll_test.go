// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package mount

import (
	"bytes"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/audiofile"
	"github.com/xogium/skywave/internal/audiofile/audiofiletest"
	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/mp3"
	"github.com/xogium/skywave/internal/codec/ogg"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/observe/observetest"
	"github.com/xogium/skywave/internal/stream"
)

// liveFile plays a file's units to a mount as a source would.
type liveFile struct {
	src  *Source
	file *audiofile.File
	next int
}

// playLive attaches a source of the stream data holds to m.
func playLive(t *testing.T, m *Mount, data []byte) *liveFile {
	t.Helper()
	f, err := audiofile.Parse("live", data)
	if err != nil {
		t.Fatal(err)
	}
	src, err := m.Attach(f.ContentType, noStop)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(src.Close)
	src.SetKey(f.Key)
	return &liveFile{src: src, file: f}
}

// play writes the source's next n units that hold audio, with the header
// pages before them.
func (l *liveFile) play(n int) {
	for n > 0 {
		u := l.file.Units[l.next]
		l.next++
		if u.Role == codec.Setup {
			l.src.WriteMedia(u.Data, false, u.Media)
			continue
		}
		if len(l.file.Setup) > 0 && l.next == l.first() {
			l.src.SetSetup(stream.NewSetup(l.file.Setup...))
		}
		l.src.WriteMedia(u.Data, true, u.Media)
		n--
	}
}

// first returns the number of units up to the first that holds audio.
func (l *liveFile) first() int {
	return 1 + slices.IndexFunc(l.file.Units, func(u audiofile.Unit) bool { return u.Role != codec.Setup })
}

// dataOf returns the data of units.
func dataOf(units []audiofile.Unit) [][]byte {
	var out [][]byte
	for _, u := range units {
		out = append(out, u.Data)
	}
	return out
}

// chunks returns the data of the chunks rd has, and marks the places
// where another stream starts with a nil.
func chunks(t *testing.T, rd *stream.Reader) [][]byte {
	t.Helper()
	var out [][]byte
	for {
		c, ok, err := rd.Next()
		if err != nil && !errors.Is(err, stream.ErrEnded) {
			t.Fatal(err)
		}
		if !ok {
			return out
		}
		if c.Boundary {
			out = append(out, nil)
		}
		out = append(out, c.Data)
	}
}

// midrollMount returns a mount whose midroll_files hold files, and its
// registry's log.
func midrollMount(t *testing.T, change func(*config.Mount), files ...[]byte) (*Mount, *observetest.Logs) {
	t.Helper()
	mc := listed("/live", "")
	mc.ReconnectGrace, mc.SongLog = 0, config.Duration(time.Hour)
	for i, data := range files {
		mc.MidrollFiles = append(mc.MidrollFiles, audiofiletest.Write(t, string(rune('a'+i)), data))
	}
	if change != nil {
		change(&mc)
	}
	reg, err := NewRegistry(testMount("").MountSettings, []config.Mount{mc}, 0)
	if err != nil {
		t.Fatal(err)
	}
	logs := &observetest.Logs{}
	reg.Start(t.Context(), slog.New(slog.NewTextHandler(logs, nil)), nil)
	return reg.Lookup("/live"), logs
}

// askMidroll asks for a mid-roll, which must start.
func askMidroll(t *testing.T, m *Mount) *audiofile.File {
	t.Helper()
	roll, err := m.PlayMidroll()
	if err != nil {
		t.Fatalf("PlayMidroll = %v", err)
	}
	return roll.File
}

// TestMidroll checks, for the formats without links of their own, that a
// file takes the place of as much of the stream as it lasts, and that
// listeners receive nothing else.
func TestMidroll(t *testing.T) {
	for _, tt := range []struct {
		name       string
		file, live []byte
		lasts      int // The file's length in units of the stream.
	}{
		{"MP3", audiofiletest.MP3(50), audiofiletest.MP3(200), 50},
		{"AAC", audiofiletest.ADTS(60), audiofiletest.ADTS(200), 60},
		{"FLAC", audiofiletest.FLAC(12), audiofiletest.FLAC(50), 12},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, logs := midrollMount(t, nil, tt.file)
			live := playLive(t, m, tt.live)
			live.play(1)
			rd, _, _ := m.Output().Join(1 << 20)
			live.play(4)
			file := askMidroll(t, m)
			live.play(tt.lasts + 10)
			want := dataOf(live.file.Units[:5])
			want = append(append(append(want, nil), dataOf(file.Units)...), nil)
			want = append(want, dataOf(live.file.Units[5+tt.lasts:live.next])...)
			got := chunks(t, rd)
			if tt.name == "MP3" {
				// The first frame after the file refers to one that was
				// not sent, and is silent.
				i := 5 + 1 + tt.lasts + 1
				if !mp3.Standalone(got[i]) || !mp3.Silent(got[i]) {
					t.Error("the first live frame still refers to data that was not sent")
				}
				got[i] = want[i]
			}
			if !slices.EqualFunc(got, want, bytes.Equal) {
				t.Errorf("listeners received %d chunks, want %d: the stream's, the file's, then the stream's", len(got), len(want))
			}
			for _, line := range []string{"A mid-roll takes the place of the source's stream.", "The mid-roll has ended, so listeners receive the source's stream again."} {
				if !strings.Contains(logs.String(), line+`" mount=/live`) {
					t.Errorf("the log does not say %q:\n%s", line, logs)
				}
			}
			// A listener who joins now needs nothing of the file.
			late, _, _ := m.Output().Join(1)
			data, err := late.Read(nil, 1<<20)
			if err != nil || !bytes.Equal(bytes.Join(data, nil), bytes.Join(append(slices.Clone(live.file.Setup), live.file.Units[live.next-1].Data), nil)) {
				t.Errorf("a new listener received %d pieces, %v, want the stream's setup data and its last chunk", len(data), err)
			}
		})
	}
}

// links splits Ogg pages into the links of their chain, checking that each
// starts once the one before has ended, with a serial number of its own,
// and returns each link's pages. The last may go on.
func links(t *testing.T, pages [][]byte) [][]ogg.Page {
	t.Helper()
	var out [][]ogg.Page
	seen := make(map[uint32]bool)
	open := false
	for _, data := range pages {
		if data == nil {
			continue
		}
		p, st := ogg.Parse(data)
		if st != codec.Valid || p.Length != len(data) {
			t.Fatal("a chunk is not one whole page")
		}
		if p.BOS() {
			if open || seen[p.Serial] {
				t.Errorf("a link starts with the serial number %d, used before: %v, while another goes on: %v", p.Serial, seen[p.Serial], open)
			}
			seen[p.Serial], open = true, true
			out = append(out, nil)
		}
		if last := out[len(out)-1]; !open || len(last) > 0 && last[0].Serial != p.Serial {
			t.Errorf("a page of %d is in no link", p.Serial)
		}
		out[len(out)-1] = append(out[len(out)-1], p)
		open = !p.EOS()
	}
	return out
}

// TestMidrollOgg checks that each time an Ogg file plays it is a link of
// its own, and that what is left of the source's link is one too, until
// the source starts another.
func TestMidrollOgg(t *testing.T) {
	m, _ := midrollMount(t, nil, audiofiletest.Opus(7, 3, false))
	live := playLive(t, m, audiofiletest.Opus(7, 40, false))
	live.play(1)
	rd, _, _ := m.Output().Join(1 << 20)
	live.play(4)
	askMidroll(t, m)
	live.play(2)
	// While the file plays, new listeners start with its headers.
	during, _, _ := m.Output().Join(1)
	data, err := during.Read(nil, 1<<20)
	if err != nil || len(data) != 3 || ogg.Serials(data[0])[0] != ogg.Serials(data[2])[0] || ogg.Serials(data[0])[0] == 7 {
		t.Errorf("during the file, a new listener received %d pages, %v, want its 2 header pages and a page", len(data), err)
	}
	live.play(5)
	askMidroll(t, m)
	live.play(10)
	// The source goes on with a link of its own, and ends it.
	next := playedLink(t, audiofiletest.Opus(9, 4, true))
	live.src.WriteMedia(ogg.EndAfter(live.file.Units[live.next-1].Data, live.file.Key), false, stream.Media{})
	for _, u := range next.Units {
		live.src.WriteMedia(u.Data, u.Role == codec.Join, u.Media)
	}
	live.src.CloseWithEnd(nil)

	got := links(t, append(slices.Clone(live.file.Setup), chunks(t, rd)...))
	// Pages after the headers in each link. The source ended its first
	// link, here the fifth, with one more.
	want := []int{6, 3, 4, 3, 7, 4}
	var audio []int
	for _, l := range got {
		audio = append(audio, len(l)-2)
	}
	if !slices.Equal(audio, want) {
		t.Errorf("the links hold %d pages of audio, want %d", audio, want)
	}
	if len(got) == 6 && (got[2][0].Serial == 7 || got[5][0].Serial != 9) {
		t.Errorf("after a file the source's link has the serial number %d, and its next one %d, want a new one and 9", got[2][0].Serial, got[5][0].Serial)
	}
}

// playedLink returns the link data holds.
func playedLink(t *testing.T, data []byte) *audiofile.File {
	t.Helper()
	f, err := audiofile.Parse("link", data)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// TestMidrollSourceLeaves checks that a file stops when the source does,
// with its Ogg link ended, and that what ends the source's link bears the
// number the link was given.
func TestMidrollSourceLeaves(t *testing.T) {
	for _, after := range []int{2, 5} { // During the file, and after it.
		m, logs := midrollMount(t, nil, audiofiletest.Opus(7, 3, false))
		live := playLive(t, m, audiofiletest.Opus(7, 40, false))
		live.play(1)
		rd, _, _ := m.Output().Join(1 << 20)
		live.play(1)
		askMidroll(t, m)
		live.play(after)
		live.src.CloseWithEnd(ogg.EndAfter(live.file.Units[live.next-1].Data, live.file.Key))
		got := links(t, append(slices.Clone(live.file.Setup), chunks(t, rd)...))
		last := got[len(got)-1]
		if !last[len(last)-1].EOS() {
			t.Errorf("after %d more pages, the last link is not ended", after)
		}
		if cut := strings.Contains(logs.String(), "so the mid-roll stopped."); cut != (after == 2) {
			t.Errorf("after %d more pages, the log says that the file was cut short: %v", after, cut)
		}
	}
}

// TestMidrollTitles checks that a file's title is shown while it plays and
// is no song, and that a title set meanwhile comes with the stream.
func TestMidrollTitles(t *testing.T) {
	m, _ := midrollMount(t, func(mc *config.Mount) { mc.MidrollTitle = "Advertisement" }, audiofiletest.MP3(50))
	live := playLive(t, m, audiofiletest.MP3(300))
	title := func(want string) {
		t.Helper()
		if got := m.Output().Metadata().Title(); got != want {
			t.Errorf("the mount's title is %q, want %q", got, want)
		}
	}
	m.SetMetadata(meta.NewBlock("One"))
	live.play(10)
	askMidroll(t, m)
	title("One")
	live.play(10)
	title("Advertisement")
	m.SetMetadata(meta.NewBlock("Two"))
	m.SetMetadata(meta.NewBlock("Three"))
	title("Advertisement")
	live.play(60)
	title("Three")
	askMidroll(t, m)
	live.play(70)
	title("Three")
	log, _ := m.Output().Songs()
	var songs []string
	for _, s := range log.Songs {
		songs = append(songs, s.Block.Title())
	}
	var history []string
	for _, e := range m.Output().History().Entries() {
		history = append(history, e.Block.Title())
	}
	if want := []string{"Three", "One"}; !slices.Equal(songs, want) || !slices.Equal(history, want) {
		t.Errorf("the song log has %q and the history %q, want %q", songs, history, want)
	}
	if len(log.Songs) == 2 {
		if d := log.Songs[0].Start - 60*frameTime; d.Abs() > time.Millisecond {
			t.Errorf("the song after the file starts at %s, want %s", log.Songs[0].Start, 60*frameTime)
		}
	}
}

// TestMidrollTakeover checks that a source that replaces another while a
// file plays starts with its own stream, and that nothing of the file
// stays.
func TestMidrollTakeover(t *testing.T) {
	m, _ := midrollMount(t, func(mc *config.Mount) {
		mc.MidrollTitle, mc.OnSourceConflict = "Advertisement", config.ConflictReplace
	}, audiofiletest.MP3(50))
	old := playLive(t, m, audiofiletest.MP3(100))
	old.play(1)
	askMidroll(t, m)
	old.play(5)
	live := playLive(t, m, audiofiletest.MP3(100))
	m.SetMetadata(meta.NewBlock("Two"))
	old.src.Close()
	live.play(1)
	rd, _, _ := m.Output().Join(1)
	live.play(5)
	if got, want := chunks(t, rd), dataOf(live.file.Units[:6]); !slices.EqualFunc(got, want, bytes.Equal) {
		t.Errorf("after the takeover, listeners received %d chunks, want the new source's %d", len(got), len(want))
	}
	if got := m.Output().Metadata().Title(); got != "Two" {
		t.Errorf("the mount's title is %q, want that of the new source", got)
	}
	askMidroll(t, m)
}

// TestMidrollInterval checks that files start on their own once the
// source has played for midroll_interval, each in its turn.
func TestMidrollInterval(t *testing.T) {
	m, logs := midrollMount(t, func(mc *config.Mount) { mc.MidrollInterval = config.Duration(time.Minute) },
		audiofiletest.MP3(50), audiofiletest.FLAC(12), audiofiletest.MP3(40))
	live := playLive(t, m, audiofiletest.MP3(250))
	const minute = 2297 // Frames, rounded up.
	play := func(n int) {
		for ; n > 0; n-- {
			if live.next == 250 {
				live.next = 0
			}
			live.play(1)
		}
	}
	started := func() string {
		var out []string
		for line := range strings.Lines(logs.String()) {
			if _, name, ok := strings.Cut(line, "midroll_file="); ok {
				out = append(out, strings.Fields(name)[0])
			}
		}
		return strings.Join(out, " ")
	}
	for i, want := range []string{"", "a", "a", "a c", "a c", "a c a"} {
		if i%2 == 1 {
			play(60) // The file, and the stream goes on.
		} else {
			play(minute - 20)
		}
		if got := started(); got != want {
			t.Fatalf("at step %d, the files %q have started, want %q", i, got, want)
		}
	}
}

// TestMidrollRefused checks what PlayMidroll answers when no file can
// start.
func TestMidrollRefused(t *testing.T) {
	ask := func(m *Mount, want error) {
		t.Helper()
		if roll, err := m.PlayMidroll(); !errors.Is(err, want) {
			t.Errorf("PlayMidroll = %+v, %v, want %v", roll, err, want)
		}
	}
	none, _ := midrollMount(t, nil)
	ask(none, ErrNoMidrolls)
	m, _ := midrollMount(t, nil, audiofiletest.MP3(50))
	ask(m, ErrMidrollNoSource)
	live := playLive(t, m, audiofiletest.MP3(100))
	ask(m, ErrMidrollNoSource)
	live.play(1)
	askMidroll(t, m)
	ask(m, ErrMidrollPlaying)
	live.play(10)
	ask(m, ErrMidrollPlaying)
	live.play(50)
	askMidroll(t, m)

	m, logs := midrollMount(t, nil, audiofiletest.FLAC(12))
	live = playLive(t, m, audiofiletest.ADTS(100))
	live.play(1)
	m.CheckFiles(live.file.Key, slog.New(slog.NewTextHandler(logs, nil)))
	if !strings.Contains(logs.String(), "id=SW-ROLL-MISMATCH midroll_file=a differences=") {
		t.Errorf("a file that does not match was not warned about:\n%s", logs)
	}
	ask(m, ErrMidrollMismatch)
}

// TestMidrollHLS checks that HLS segments mark both changes.
func TestMidrollHLS(t *testing.T) {
	m, _ := midrollMount(t, func(mc *config.Mount) { mc.HLS, mc.HLSSegment, mc.HLSWindow = true, config.Duration(time.Second), 10 }, audiofiletest.MP3(100))
	live := playLive(t, m, audiofiletest.MP3(250))
	live.play(50)
	askMidroll(t, m)
	live.play(200)
	n := 0
	for _, seg := range m.HLS().Segments {
		if seg.Discontinuity {
			n++
		}
	}
	if n != 2 {
		t.Errorf("%d segments are marked as discontinuities, want 2", n)
	}
}

// TestMidrollSourceBeginsAnotherStream checks what becomes of a mid-roll
// when the source goes on with another FLAC stream: it plays on when
// listeners can follow that, and otherwise stops, so that the new stream
// starts with its own setup data and title.
func TestMidrollSourceBeginsAnotherStream(t *testing.T) {
	for _, follows := range []bool{true, false} {
		m, logs := midrollMount(t, nil, audiofiletest.FLAC(30))
		l := playLive(t, m, audiofiletest.FLAC(50))
		l.src.SetMetadata(meta.NewBlock("Live"))
		l.play(2)
		roll := askMidroll(t, m)
		l.play(3)
		key := l.file.Key
		if !follows {
			key = strings.Replace(key, "44100", "48000", 1)
		}
		if differ := l.src.StartStream(key); (len(differ) == 0) != follows {
			t.Fatalf("the streams differ in %v", differ)
		}
		setup := stream.NewSetup([]byte("fLaC"), []byte("other"))
		l.src.SetSetup(setup)
		l.src.WriteMedia([]byte("next"), true, stream.Media{Samples: 4096, Rate: 44100})
		got := m.Output().Last(1)
		if follows {
			if bytes.Equal(got[0], []byte("next")) {
				t.Error("the mid-roll stopped, though listeners could follow the new stream")
			}
			continue
		}
		if !bytes.Equal(got[0], []byte("next")) {
			t.Error("the mid-roll went on in a stream it cannot follow")
		}
		rd, _, _ := m.Output().Join(1 << 20)
		c, _, err := rd.Next()
		if err != nil || string(c.Data) != "next" || c.Setup == nil || !bytes.Equal(bytes.Join(c.Setup.Parts(), nil), []byte("fLaCother")) {
			t.Errorf("the new stream begins with %q, its setup data %v (%v)", c.Data, c.Setup, err)
		}
		if title := m.Output().Metadata().Title(); title != "Live" {
			t.Errorf("the title is %q after the mid-roll stopped, want the source's", title)
		}
		if !strings.Contains(logs.String(), "so the mid-roll stopped") || !strings.Contains(logs.String(), roll.Name) {
			t.Errorf("the log does not say that the mid-roll stopped:\n%s", logs.String())
		}
		if _, err := m.PlayMidroll(); !errors.Is(err, ErrMidrollMismatch) {
			t.Errorf("PlayMidroll = %v, want ErrMidrollMismatch", err)
		}
	}
}

// TestMidrollSourceReplaced checks that every Ogg link listeners receive
// is ended, and that no page belongs to a link they never received, when
// another source takes over while a mid-roll plays and the old one still
// hands on the pages it had read, across the end of the roll.
func TestMidrollSourceReplaced(t *testing.T) {
	for n := range 6 {
		m, _ := midrollMount(t, func(mc *config.Mount) { mc.OnSourceConflict = config.ConflictReplace }, audiofiletest.Opus(7, 3, false))
		old := playLive(t, m, audiofiletest.Opus(7, 40, false))
		old.play(1)
		rd, _, _ := m.Output().Join(1 << 20)
		old.play(1)
		askMidroll(t, m)
		old.play(2)
		next := playLive(t, m, audiofiletest.Opus(9, 40, false))
		if n > 0 {
			old.play(n)
		}
		old.src.CloseWithEnd(ogg.EndAfter(old.file.Units[old.next-1].Data, old.file.Key))
		next.play(2)
		open := uint32(7)
		for _, data := range chunks(t, rd) {
			if data == nil {
				continue
			}
			p, _ := ogg.Parse(data)
			if p.BOS() {
				if open != 0 {
					t.Errorf("after %d more pages, link %d is open when link %d begins", n, open, p.Serial)
				}
				open = p.Serial
			}
			if p.Serial != open {
				t.Errorf("after %d more pages, listeners received a page of link %d while link %d is open", n, p.Serial, open)
			}
			if p.EOS() {
				open = 0
			}
		}
	}
}

// TestMidrollTitleWhenSourceLeaves checks that a source leaving while a
// mid-roll with a title plays leaves the mount showing the source's
// title, not the roll's, while it waits for the source to come back.
func TestMidrollTitleWhenSourceLeaves(t *testing.T) {
	m, _ := midrollMount(t, func(mc *config.Mount) {
		mc.MidrollTitle = "Advertisement"
		mc.ReconnectGrace = config.Duration(time.Hour)
	}, audiofiletest.MP3(50))
	live := playLive(t, m, audiofiletest.MP3(300))
	m.SetMetadata(meta.NewBlock("Song"))
	live.play(10)
	askMidroll(t, m)
	live.play(10)
	if st := m.Status(); st.Title != "Advertisement" {
		t.Fatalf("the mid-roll shows the title %q", st.Title)
	}
	live.src.Close()
	if st := m.Status(); st.Title != "Song" {
		t.Errorf("after the source left during the mid-roll, the title is %q, want the source's", st.Title)
	}
}
