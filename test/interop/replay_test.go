// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build interop

package interop

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/adts"
	"github.com/xogium/skywave/internal/codec/mp3"
	"github.com/xogium/skywave/internal/eventually"
	"github.com/xogium/skywave/internal/hls/hlstest"
)

// packScript is the web pages' code that puts packed audio in MP4.
const packScript = "../../internal/admin/web/static/mp4.js"

// TestReplayMP4 puts the HLS segments of MP3 and AAC mounts in MP4 as
// the replay of the public pages does in browsers that take these
// formats only that way. ffmpeg must decode the result to exactly what
// it decodes from the same frames without MP4.
func TestReplayMP4(t *testing.T) {
	node, ffmpeg := need(t, "node"), need(t, "ffmpeg")
	const seconds = 20
	tests := []struct {
		path, contentType string
		encode            []string
		format            string
		parse             codec.ParseFunc
	}{
		{"/stereo.mp3", "audio/mpeg", []string{"-ac", "2", "-ar", "44100", "-c:a", "libmp3lame", "-b:a", "128k", "-write_xing", "0"}, "mp3", mp3.Parse},
		{"/vbr.mp3", "audio/mpeg", []string{"-ac", "2", "-ar", "48000", "-c:a", "libmp3lame", "-q:a", "4", "-write_xing", "0"}, "mp3", mp3.Parse},
		{"/low.mp3", "audio/mpeg", []string{"-ac", "1", "-ar", "22050", "-c:a", "libmp3lame", "-b:a", "48k", "-write_xing", "0"}, "mp3", mp3.Parse},
		{"/stereo.aac", "audio/aac", []string{"-ac", "2", "-ar", "44100", "-c:a", "aac", "-b:a", "96k"}, "adts", adts.Parse},
		{"/mono.aac", "audio/aac", []string{"-ac", "1", "-ar", "32000", "-c:a", "aac", "-b:a", "48k"}, "adts", adts.Parse},
	}
	extra := "unpaced_allowance = \"10m\"\n"
	for _, tt := range tests {
		extra += fmt.Sprintf("\n[[mount]]\npath = %q\n", tt.path)
	}
	s := startServerWith(t, extra)
	for _, tt := range tests {
		t.Run(strings.TrimPrefix(tt.path, "/"), func(t *testing.T) {
			args := []string{"-nostdin", "-v", "error", "-f", "lavfi", "-i", fmt.Sprintf("sine=frequency=700:duration=%d", seconds)}
			args = append(args, tt.encode...)
			args = append(args, "-content_type", tt.contentType, "-f", tt.format, "-method", "PUT", fmt.Sprintf("http://source:%s@%s%s", password, s.addr, tt.path))
			if out, err := exec.CommandContext(t.Context(), ffmpeg, args...).CombinedOutput(); err != nil { //nolint:gosec // ffmpeg is found by need; the arguments are the test's own.
				t.Fatalf("ffmpeg could not stream: %v\n%s", err, out)
			}
			// ffmpeg exits once the system has taken its stream, which
			// may be before Skywave has read all of it.
			eventually.True(t, 10*time.Second, "the source's stream to end", func() bool {
				return strings.Contains(s.logs.String(), "The source ended its stream. mount="+tt.path+" ")
			})
			base := "http://" + s.addr + tt.path
			_, body := httpGet(t, base+"/hls.m3u8")
			playlist := resolve(t, base+"/hls.m3u8", hlstest.CheckMultivariant(t, body).URI)
			var segments []hlstest.Segment
			eventually.True(t, 10*time.Second, "the playlist to list the whole stream", func() bool {
				_, body = httpGet(t, playlist)
				segments = hlstest.CheckMedia(t, body).Segments
				total := 0.0
				for _, seg := range segments {
					total += seg.Duration
				}
				return total >= seconds-1
			})

			dir := t.TempDir()
			packed := filepath.Join(dir, "packed.mp4")
			pack := []string{"players/packmp4.js", packScript, tt.contentType, packed}
			var frames []byte
			for i, seg := range segments {
				_, data := httpGet(t, resolve(t, playlist, seg.URI))
				name := filepath.Join(dir, fmt.Sprintf("segment%d", i))
				if err := os.WriteFile(name, data, 0o600); err != nil {
					t.Fatal(err)
				}
				pack = append(pack, name)
				frames = append(frames, withoutTags(t, data, tt.parse)...)
			}
			plain := filepath.Join(dir, "plain"+filepath.Ext(tt.path))
			if err := os.WriteFile(plain, frames, 0o600); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.CommandContext(t.Context(), node, pack...).CombinedOutput(); err != nil { //nolint:gosec // node is found by need; the arguments are the test's own.
				t.Fatalf("node could not put the segments in MP4: %v\n%s", err, out)
			}
			want, got := decodePCM(t, ffmpeg, plain), decodePCM(t, ffmpeg, packed)
			if len(want) == 0 || !bytes.Equal(got, want) {
				t.Errorf("the audio in MP4 decodes to %d bytes that differ from the %d of the same frames without it", len(got), len(want))
			}
		})
	}
}

// withoutTags returns the frames of data, a segment of packed audio,
// without its ID3 tags.
func withoutTags(t *testing.T, data []byte, parse codec.ParseFunc) []byte {
	t.Helper()
	var out []byte
	for len(data) > 0 {
		h, st := parse(data)
		if st != codec.Valid || h.Length > len(data) {
			t.Fatalf("a segment does not hold whole frames: %d bytes before its end, the parser says %v", len(data), st)
		}
		if !h.Skip {
			out = append(out, data[:h.Length]...)
		}
		data = data[h.Length:]
	}
	return out
}

// decodePCM returns what ffmpeg decodes from file as 16-bit samples, and
// fails the test if ffmpeg reports any error.
func decodePCM(t *testing.T, ffmpeg, file string) []byte {
	t.Helper()
	var problems bytes.Buffer
	cmd := exec.CommandContext(t.Context(), ffmpeg, "-nostdin", "-v", "error", "-i", file, "-f", "s16le", "-") //nolint:gosec // ffmpeg is found by need; the arguments are the test's own.
	cmd.Stderr = &problems
	pcm, err := cmd.Output()
	if err != nil || problems.Len() > 0 {
		t.Fatalf("ffmpeg could not decode %s cleanly: %v\n%s", filepath.Base(file), err, problems.String())
	}
	return pcm
}
