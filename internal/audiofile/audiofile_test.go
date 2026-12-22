// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package audiofile

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/audiofile/audiofiletest"
	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/flac/flactest"
	"github.com/xogium/skywave/internal/codec/mp3"
	"github.com/xogium/skywave/internal/codec/mp3/mp3test"
	"github.com/xogium/skywave/internal/codec/ogg"
	"github.com/xogium/skywave/internal/codec/ogg/oggtest"
)

// id3 is an ID3v2.4 tag with ten bytes of padding.
var id3 = append([]byte("ID3\x04\x00\x00\x00\x00\x00\x0a"), make([]byte, 10)...)

// joined returns the data of f's units, one after another.
func joined(f *File) []byte {
	var b []byte
	for _, u := range f.Units {
		b = append(b, u.Data...)
	}
	return b
}

func TestParseMP3(t *testing.T) {
	frames := audiofiletest.MP3(100)
	tail := append([]byte("TAG"), make([]byte, 125)...) // ID3v1.
	for name, data := range map[string][]byte{
		"plain":            frames,
		"ID3v2 before":     append(bytes.Clone(id3), frames...),
		"padding before":   append(make([]byte, 300), frames...),
		"ID3v1 after":      append(bytes.Clone(frames), tail...),
		"cut-short after":  append(bytes.Clone(frames), mp3test.Frame(1)[:200]...),
		"two tags, a tail": append(append(append(bytes.Clone(id3), id3...), frames...), tail...),
	} {
		f, err := Parse("back.mp3", data)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got := joined(f); !bytes.Equal(got, frames) {
			t.Errorf("%s: the units hold %d bytes, want the 100 frames' %d", name, len(got), len(frames))
		}
		if want := 100 * 1152 * time.Second / 44100; f.Duration != want {
			t.Errorf("%s: Duration = %s, want %s", name, f.Duration, want)
		}
		if want := 50 * 1152 * time.Second / 44100; f.Units[50].Start != want {
			t.Errorf("%s: unit 50 starts at %s, want %s", name, f.Units[50].Start, want)
		}
		if want := "codec=mpeg mpeg_version=1 layer=3 sample_rate=44100 channels=2"; f.Key != want {
			t.Errorf("%s: Key = %q, want %q", name, f.Key, want)
		}
	}
}

func TestParseMP3DropsInfoFrame(t *testing.T) {
	info := mp3test.Frame(0) // No audio data: digital silence.
	first := mp3test.Frame(1)
	first[4], first[5] = 0, 0 // Needs nothing of the frame before it.
	frames := append(first, audiofiletest.MP3(99)...)
	f, err := Parse("x.mp3", append(bytes.Clone(info), frames...))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(joined(f), frames) {
		t.Errorf("the units are not the frames after the silent one; there are %d", len(f.Units))
	}
	// A frame whose data starts in the silent one keeps it.
	f, err = Parse("x.mp3", append(bytes.Clone(info), audiofiletest.MP3(99)...))
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Units) != 100 {
		t.Errorf("there are %d units, want all 100", len(f.Units))
	}
}

func TestParseFLAC(t *testing.T) {
	data := audiofiletest.FLAC(20)
	f, err := Parse("back.flac", data)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Units) != 20 {
		t.Fatalf("there are %d units, want the 20 frames, the last included", len(f.Units))
	}
	if !bytes.HasSuffix(data, joined(f)) {
		t.Error("the units are not the file's frames")
	}
	setup := append([]byte("fLaC"), flactest.StreamInfo(true)...)
	if got := bytes.Join(f.Setup, nil); !bytes.Equal(got, setup) {
		t.Errorf("Setup = %x, want the marker and STREAMINFO as the last block, %x", got, setup)
	}
	if want := 20 * 4096 * time.Second / 44100; f.Duration != want {
		t.Errorf("Duration = %s, want %s", f.Duration, want)
	}
	if !strings.HasPrefix(f.Key, "codec=flac ") || !strings.HasSuffix(f.Key, " blocking=fixed") {
		t.Errorf("Key = %q", f.Key)
	}
}

func TestParseOgg(t *testing.T) {
	for _, ended := range []bool{true, false} {
		data := audiofiletest.Opus(7, 5, ended)
		f, err := Parse("back.opus", data)
		if err != nil {
			t.Fatal(err)
		}
		if len(f.Setup) != 2 || f.Units[0].Role != codec.Setup || f.Units[1].Role != codec.Setup || f.Units[2].Role != codec.Join {
			t.Errorf("there are %d setup units, and units of roles %v, %v and %v", len(f.Setup), f.Units[0].Role, f.Units[1].Role, f.Units[2].Role)
		}
		// The last page of a file that was cut off is made to end it.
		if !bytes.Equal(joined(f), audiofiletest.Opus(7, 5, true)) {
			t.Errorf("with ended %v, the units are not the file's pages, with the last ending it", ended)
		}
		if p, st := ogg.Parse(f.Units[len(f.Units)-1].Data); st != codec.Valid || !p.EOS() {
			t.Errorf("with ended %v, the last unit is not an end-of-stream page", ended)
		}
		if f.Duration != 5*time.Second || f.Units[3].Start != time.Second {
			t.Errorf("Duration = %s and the second page of audio starts at %s", f.Duration, f.Units[3].Start)
		}
		if !f.Tagged || f.Tags.Title != "Back soon" {
			t.Errorf("Tags = %+v, %v", f.Tags, f.Tagged)
		}
	}
}

func TestParseRefuses(t *testing.T) {
	damaged := audiofiletest.MP3(50)
	damaged = append(append(damaged, make([]byte, 5000)...), audiofiletest.MP3(50)...)
	mono := audiofiletest.MP3(50)
	for i := 3; i < len(mono); i += mp3test.FrameSize {
		mono[i] |= 0xC0
	}
	brokenPage := audiofiletest.Opus(1, 5, true)
	lastPage := bytes.LastIndex(brokenPage, []byte("OggS"))
	brokenPage[bytes.LastIndex(brokenPage[:lastPage], []byte("OggS"))+22] ^= 1
	noJoin := slices.Concat(
		oggtest.Page(1, 0, oggtest.BOS, 0, false, []byte("OpusHead\x01\x02\x38\x01\x80\xbb\x00\x00\x00\x00\x00")),
		oggtest.Page(1, 1, 0, 0, false, []byte("OpusTags\x00\x00\x00\x00\x00\x00\x00\x00")),
		oggtest.Page(1, 2, oggtest.Continued, 48000, false, oggtest.OpusSecond(1)...),
		oggtest.Page(1, 3, oggtest.Continued, 96000, false, oggtest.OpusSecond(2)...),
	)
	for name, tt := range map[string]struct {
		data []byte
		want error
	}{
		"empty":                  {nil, errUnknown},
		"WAV":                    {append([]byte("RIFF\x00\x00\x00\x00WAVEfmt "), make([]byte, 1000)...), errUnknown},
		"too short":              {audiofiletest.MP3(10), errTooShort},
		"only a tag":             {id3, errUnknown},
		"damaged MP3":            {damaged, errDamaged},
		"stereo then mono":       {append(audiofiletest.MP3(50), mono...), errDamaged},
		"damaged Ogg":            {brokenPage, errDamaged},
		"chained Ogg":            {append(audiofiletest.Opus(1, 5, true), audiofiletest.Opus(2, 5, true)...), errChained},
		"FLAC after FLAC":        {append(audiofiletest.FLAC(20), audiofiletest.FLAC(20)...), errSeveral},
		"Ogg with no audio":      {audiofiletest.Opus(1, 0, true), errTooShort},
		"FLAC, no STREAMINFO":    {append([]byte("fLaC"), audiofiletest.FLAC(20)[42:]...), errNoInfo},
		"FLAC with no frames":    {audiofiletest.FLAC(0), errTooShort},
		"larger than the limit":  {make([]byte, MaxBytes+1), errTooLarge},
		"unknown codec in Ogg":   {oggtest.Page(1, 0, oggtest.BOS, 0, false, []byte("nothing known")), ogg.ErrUnknownCodec},
		"only continued pages":   {noJoin, errNoJoin},
		"damaged FLAC, then one": {append(append(audiofiletest.FLAC(20), 1, 2, 3), audiofiletest.FLAC(20)[92:]...), errDamaged},
	} {
		if _, err := Parse("x", tt.data); err != tt.want { //nolint:errorlint // The exact error is wanted.
			t.Errorf("%s: Parse = %v, want %v", name, err, tt.want)
		}
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "back.mp3")
	if err := os.WriteFile(path, audiofiletest.MP3(100), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if f.Name != "back.mp3" || len(f.Units) != 100 {
		t.Errorf("Load gave %q with %d units", f.Name, len(f.Units))
	}
	again, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !f.Same(again) {
		t.Error("Same is false for the same file read twice")
	}
	if err := os.WriteFile(path, audiofiletest.MP3(101), 0o600); err != nil {
		t.Fatal(err)
	}
	if again, err = Load(path); err != nil || f.Same(again) || f.Same(nil) || !(*File)(nil).Same(nil) {
		t.Errorf("Same does not tell changed content or no file apart; Load gave %v", err)
	}
	for _, bad := range []string{filepath.Join(dir, "missing.mp3"), dir} {
		if _, err := Load(bad); err == nil || !strings.Contains(err.Error(), bad) {
			t.Errorf("Load(%s) = %v, want an error that names the file", bad, err)
		}
	}
}

// TestLoadDetaches checks that a loaded file holds nothing that goes
// wrong when it follows another stream: an MP3 frame that refers to data
// that is not in the file, or an Ogg serial number another file has.
func TestLoadDetaches(t *testing.T) {
	dir := t.TempDir()
	load := func(name string, data []byte) *File {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		f, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	// Every frame of the file starts far back in the frames before it.
	cut := audiofiletest.MP3(100)
	f := load("cut.mp3", cut)
	if !mp3.Silent(f.Units[0].Data) || !mp3.Standalone(f.Units[0].Data) {
		t.Error("the first frame still refers to data that is not in the file")
	}
	if got := joined(f); len(got) != len(cut) || !bytes.HasSuffix(got, cut[2*mp3test.FrameSize:]) {
		t.Error("more than the first frames was changed")
	}

	data := audiofiletest.Opus(7, 5, false)
	a, b := load("a.opus", data), load("b.opus", data)
	serials := ogg.Serials(joined(a))
	if len(serials) != len(a.Units) || len(slices.Compact(serials)) != 1 {
		t.Errorf("the pages have the serial numbers %d, want one for all %d", serials, len(a.Units))
	}
	if got := ogg.Serials(a.Setup[0]); len(got) != 1 || got[0] != serials[0] {
		t.Errorf("the setup data has the serial number %d, want %d", got, serials[0])
	}
	if other := ogg.Serials(joined(b)); other[0] == serials[0] {
		t.Errorf("two files both got the serial number %d", other[0])
	}
}

// FuzzParse checks that no content makes Parse panic, and that a file it
// accepts holds together: units that start in order, whose audio adds up
// to its duration, with a key and something to join at.
func FuzzParse(f *testing.F) {
	for _, seed := range [][]byte{
		audiofiletest.MP3(45), append(bytes.Clone(id3), audiofiletest.MP3(45)...), append(audiofiletest.MP3(45), "TAG"...),
		audiofiletest.ADTS(50), audiofiletest.FLAC(12), audiofiletest.Opus(1, 2, true), audiofiletest.Opus(1, 2, false),
		append(audiofiletest.Opus(1, 2, true), audiofiletest.Opus(2, 2, true)...),
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		data = bytes.Clone(data)
		oggtest.Repair(data)
		file, err := Parse("x", data)
		if err != nil {
			return
		}
		if file.Duration < MinDuration || file.Key == "" || file.ContentType == "" {
			t.Fatalf("Parse accepted a file of %s with key %q and content type %q", file.Duration, file.Key, file.ContentType)
		}
		joins := false
		var last time.Duration
		for i, u := range file.Units {
			if len(u.Data) == 0 || u.Start < last || u.Start > file.Duration || u.Role == codec.SetupOnce {
				t.Fatalf("unit %d is %d bytes of role %v at %s, after one at %s, in a file of %s", i, len(u.Data), u.Role, u.Start, last, file.Duration)
			}
			last = u.Start
			joins = joins || u.Role == codec.Join
		}
		if !joins {
			t.Fatal("no unit is a place a listener may start")
		}
	})
}
