// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build interop

package interop

import (
	"bytes"
	"context"
	encbinary "encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/flac"
	"github.com/xogium/skywave/internal/codec/ogg"
)

// wholeFrames checks that file, a recording of a framed format, starts
// with a frame header, not a tag or part of a frame, and holds nothing
// but frames. The recording may end in the middle of a frame, where the
// listener stopped.
func wholeFrames(t *testing.T, file string, parse codec.ParseFunc) {
	t.Helper()
	data, err := os.ReadFile(file) //nolint:gosec // The test's own recording.
	if err != nil {
		t.Fatal(err)
	}
	if h, st := parse(data); st != codec.Valid || h.Skip {
		t.Fatalf("the recording does not start with a frame header: it starts with %x", data[:min(16, len(data))])
	}
	s := codec.NewSplitter(parse)
	for len(data) > 0 {
		skip, n := s.Split(data)
		if skip == 0 && n == 0 {
			break
		}
		data = data[skip+n:]
	}
	if s.Garbage != 0 || s.Lost != 0 {
		t.Errorf("the recording holds %d bytes that are not part of a frame", s.Garbage)
	}
}

// probe checks with ffprobe that file holds at least minSeconds of audio
// in codec; a minSeconds of 0 skips the duration, for streams that do
// not state it.
func probe(t *testing.T, file, codec string, minSeconds float64) {
	t.Helper()
	ffprobe := need(t, "ffprobe")
	out, err := exec.CommandContext(context.Background(), ffprobe, "-v", "error", "-of", "json", //nolint:gosec // ffprobe is found by need; file is the test's own recording.
		"-show_entries", "stream=codec_name,codec_type:format=duration", file).Output()
	if err != nil {
		t.Fatalf("ffprobe could not read the recording: %v", err)
	}
	var result struct {
		Streams []struct {
			CodecName string `json:"codec_name"`
			CodecType string `json:"codec_type"`
		} `json:"streams"`
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
	}
	if err := json.Unmarshal(out, &result); err != nil {
		t.Fatalf("ffprobe printed something that is not JSON: %v\n%s", err, out)
	}
	if len(result.Streams) == 0 || result.Streams[0].CodecType != "audio" || result.Streams[0].CodecName != codec {
		t.Fatalf("the recording holds %+v, want one %s audio stream", result.Streams, codec)
	}
	if minSeconds == 0 {
		return
	}
	seconds, err := strconv.ParseFloat(result.Format.Duration, 64)
	if err != nil || seconds < minSeconds {
		t.Errorf("the recording lasts %q seconds, want at least %.1f", result.Format.Duration, minSeconds)
	}
}

// decodes checks that ffmpeg decodes the whole recording without
// reporting an error.
func decodes(t *testing.T, file string) {
	t.Helper()
	if errs := decodeErrors(t, file); len(errs) > 0 {
		t.Errorf("ffmpeg reported errors decoding the recording:\n%s", strings.Join(errs, "\n"))
	}
}

// decoderNoise matches what differs between two reports of the same
// decoding error: object addresses, timestamps and other numbers.
var decoderNoise = regexp.MustCompile(`0x[0-9a-f]+|[0-9]+`)

// decodeErrors decodes file with ffmpeg and returns the distinct errors
// it reports, with addresses and numbers replaced by "#", so that the
// errors of two recordings of the same stream can be compared. The repeat
// flag has ffmpeg print an error as often as it occurs, instead of "Last
// message repeated", which does not say what was repeated.
func decodeErrors(t *testing.T, file string) []string {
	t.Helper()
	ffmpeg := need(t, "ffmpeg")
	out, err := exec.CommandContext(context.Background(), ffmpeg, "-nostdin", "-v", "repeat+error", "-i", file, "-f", "null", "-").CombinedOutput() //nolint:gosec // ffmpeg is found by need; file is the test's own recording.
	var errs []string
	for line := range strings.Lines(string(out)) {
		if line = strings.TrimSpace(line); line != "" {
			errs = append(errs, decoderNoise.ReplaceAllString(line, "#"))
		}
	}
	if err != nil {
		errs = append(errs, "ffmpeg failed: "+err.Error())
	}
	slices.Sort(errs)
	return slices.Compact(errs)
}

// flacUnits splits a native FLAC recording and returns how many frames it
// holds and how many bytes are not part of a unit the FLAC tracker
// accepts, which includes any metadata after the first frame.
func flacUnits(data []byte) (frames int, garbage int64) {
	sp := codec.NewSplitter(flac.NewStream().Parse)
	for {
		skip, n := sp.Split(data)
		if skip == 0 && n == 0 {
			return frames, sp.Garbage
		}
		for _, l := range sp.Units() {
			if data[skip] == 0xFF {
				frames++
			}
			skip += l
		}
		data = data[skip:]
	}
}

// oggJoin checks that a recording of an Ogg mount is a whole Ogg stream
// from its first byte: it starts with the first page of a logical stream
// whose first packet begins with head, every page is intact, and its
// first page of audio has a granule position of at least minGranule,
// which shows the listener joined mid-stream.
func oggJoin(t *testing.T, file, head string, minGranule int64) {
	t.Helper()
	data, err := os.ReadFile(file) //nolint:gosec // The test's own recording.
	if err != nil {
		t.Fatal(err)
	}
	first := true
	var audio int64 = -1
	for len(data) > 0 {
		p, st := ogg.Parse(data)
		if st == codec.Short {
			break // The recording was cut off mid-page.
		}
		if st != codec.Valid {
			t.Fatalf("the recording holds bytes that are not an Ogg page: %x", data[:min(16, len(data))])
		}
		if first {
			var packet []byte
			for f := range p.Fragments(data[:p.Length]) {
				packet = f.Data
				break
			}
			if !p.BOS() || !strings.HasPrefix(string(packet), head) {
				t.Fatalf("the recording does not start with the first page of a %q stream: %q", head, packet[:min(8, len(packet))])
			}
			first = false
		}
		if audio < 0 && p.Granule > 0 {
			audio = p.Granule
		}
		data = data[p.Length:]
	}
	if audio < minGranule {
		t.Errorf("the first audio page has granule position %d, want at least %d: the listener did not join mid-stream", audio, minGranule)
	}
}

// oggLinks counts the logical streams that begin in an Ogg recording:
// the first pages of a logical stream, which a new link of a chained
// stream starts with.
func oggLinks(t *testing.T, file string) int {
	t.Helper()
	data, err := os.ReadFile(file) //nolint:gosec // The test's own recording.
	if err != nil {
		t.Fatal(err)
	}
	links := 0
	for len(data) > 0 {
		p, st := ogg.Parse(data)
		if st != codec.Valid {
			break // The recording was cut off mid-page.
		}
		if p.BOS() {
			links++
		}
		data = data[p.Length:]
	}
	return links
}

// oggPages describes the pages of an Ogg recording, one line for each
// page that begins or ends a logical stream or holds a header packet,
// and one for each run of audio pages between them, for the log of a
// failed test.
func oggPages(t *testing.T, file string) []string {
	t.Helper()
	data, err := os.ReadFile(file) //nolint:gosec // The test's own recording.
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	run, first, last := 0, int64(0), int64(0)
	flush := func() {
		if run > 0 {
			lines = append(lines, fmt.Sprintf("%d audio pages, granules %d to %d", run, first, last))
			run = 0
		}
	}
	at := 0
	for len(data) > 0 {
		p, st := ogg.Parse(data)
		if st != codec.Valid {
			flush()
			lines = append(lines, fmt.Sprintf("%d bytes that are not a whole page", len(data)))
			break
		}
		page := data[:p.Length]
		head := ""
		for f := range p.Fragments(page) {
			if f.Starts && (bytes.HasPrefix(f.Data, []byte("Opus")) || p.BOS()) {
				head = string(f.Data[:min(8, len(f.Data))])
			}
			break
		}
		if p.BOS() || p.EOS() || head != "" {
			flush()
			lines = append(lines, fmt.Sprintf("at %d: serial %08x sequence %d granule %d length %d bos %t eos %t continued %t first packet %q",
				at, p.Serial, p.Sequence, p.Granule, p.Length, p.BOS(), p.EOS(), p.Continued(), head))
		} else {
			if run == 0 {
				first = p.Granule
			}
			run, last = run+1, p.Granule
		}
		at += p.Length
		data = data[p.Length:]
	}
	flush()
	return lines
}

// oggChain checks that file, an Ogg recording, is an intact chained
// stream of single logical streams: each link begins with its first page
// and ends with its last before the next begins, and the pages of each
// link are numbered without gaps. The recording may end in the middle of
// a link. A listener that joined after the stream began receives the
// header pages of its first link and then the audio from where it
// joined, and a mount that moved to its fallback does the same in the
// fallback's link, so the page numbers of each link numbered in joined,
// counting from 1, may jump once, after its first two pages.
func oggChain(t *testing.T, file string, joined ...int) {
	t.Helper()
	data, err := os.ReadFile(file) //nolint:gosec // The test's own recording.
	if err != nil {
		t.Fatal(err)
	}
	var serial, sequence uint32
	open, at, links := false, 0, 0
	for len(data) > 0 {
		p, st := ogg.Parse(data)
		if st != codec.Valid {
			break // The recording was cut off mid-page.
		}
		switch {
		case p.BOS():
			if open {
				t.Errorf("at byte %d, stream %08x begins before stream %08x has ended", at, p.Serial, serial)
			}
			if p.Sequence != 0 {
				t.Errorf("at byte %d, stream %08x begins with page %d", at, p.Serial, p.Sequence)
			}
			open = true
			links++
		case !open:
			t.Fatalf("at byte %d, a page of stream %08x is outside any link", at, p.Serial)
		case p.Serial != serial:
			t.Errorf("at byte %d, a page of stream %08x is inside stream %08x", at, p.Serial, serial)
		case slices.Contains(joined, links) && sequence == 1 && p.Sequence > sequence:
			// Where the joining listener's audio starts.
		case p.Sequence != sequence+1:
			t.Errorf("at byte %d, stream %08x goes from page %d to page %d", at, p.Serial, sequence, p.Sequence)
		}
		serial, sequence = p.Serial, p.Sequence
		if p.EOS() {
			open = false
		}
		at += p.Length
		data = data[p.Length:]
	}
}

// chainNoise holds the errors ffmpeg reports for chained streams that
// are intact, normalised as decodeErrors does. Its Ogg demuxer reports
// the first two at a new link, also for a file Liquidsoap writes itself,
// under a name that depends on how ffmpeg reads the file. The null muxer
// reports the last two when the timestamps of a new Ogg link, or the
// frame numbers of a FLAC stream that a second encoder continues, start
// again from zero, or from below zero for an Opus link's pre-skip.
var chainNoise = []string{
	"[ogg @ #] failed to create or replace stream",
	"[in## @ #] failed to create or replace stream",
	"[null @ #] Application provided invalid, non monotonically increasing dts to muxer in stream #: # >= #",
	"[null @ #] Application provided invalid, non monotonically increasing dts to muxer in stream #: # >= -#",
}

// chainDecodes decodes file, a chained recording, with ffmpeg and
// fails on any error but those in chainNoise.
func chainDecodes(t *testing.T, file string) {
	t.Helper()
	for _, e := range decodeErrors(t, file) {
		if !slices.Contains(chainNoise, e) {
			t.Errorf("ffmpeg reported an error decoding the recording: %s", e)
		}
	}
}

// toneOf returns the frequency of the tone in pcm, mono 16-bit samples
// at rate, from how often it crosses zero going up.
func toneOf(pcm []byte, rate int) float64 {
	crossings := 0
	var last int16
	for i := 0; i+1 < len(pcm); i += 2 {
		v := int16(encbinary.LittleEndian.Uint16(pcm[i:])) //nolint:gosec // The bits of a signed sample.
		if last < 0 && v >= 0 {
			crossings++
		}
		last = v
	}
	return float64(crossings) * float64(rate) / float64(len(pcm)/2)
}
