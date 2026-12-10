// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build interop

package interop

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/codec/adts"
	"github.com/xogium/skywave/internal/codec/mp3"
	"github.com/xogium/skywave/internal/eventually"
)

// srtPassphrase is the passphrase of the SRT test mounts.
const srtPassphrase = "interop-srt-passphrase" //nolint:gosec // A test passphrase for a server the test starts.

// srtServer is a skywave serve process with an SRT address.
type srtServer struct {
	*server
	srtAddr string
}

// startSRTServer runs skywave serve with an SRT address on a free UDP
// port and one mount per path that takes SRT sources with srtPassphrase.
func startSRTServer(t *testing.T, paths ...string) *srtServer {
	t.Helper()
	passFile := filepath.Join(t.TempDir(), "srt-passphrase")
	if err := os.WriteFile(passFile, []byte(srtPassphrase+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srtAddr := "127.0.0.1:" + strconv.Itoa(freeUDPPort(t))
	extra := fmt.Sprintf("\n[[server.srt]]\naddress = %q\n", srtAddr)
	for _, p := range paths {
		extra += fmt.Sprintf("\n[[mount]]\npath = %q\nsrt_passphrase_file = %q\n", p, passFile)
	}
	return &srtServer{server: startServerWith(t, extra), srtAddr: srtAddr}
}

// freeUDPPort returns a loopback UDP port that was free a moment ago.
func freeUDPPort(t *testing.T) int {
	t.Helper()
	var lc net.ListenConfig
	c, err := lc.ListenPacket(context.Background(), "udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := c.LocalAddr().(*net.UDPAddr).Port
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}

// needSRT skips the test when tool, which is installed, was built
// without SRT, as the output why shows; it fails instead when
// SKYWAVE_INTEROP_REQUIRE lists tool followed by -srt, as CI does.
func needSRT(t *testing.T, tool string, why string) {
	t.Helper()
	if slices.Contains(strings.Split(os.Getenv("SKYWAVE_INTEROP_REQUIRE"), ","), tool+"-srt") {
		t.Fatalf("SKYWAVE_INTEROP_REQUIRE lists %s-srt, but this %s has no SRT support:\n%s", tool, tool, why)
	}
	t.Skipf("this %s has no SRT support:\n%s", tool, why)
}

// ffmpegSRT returns the path of an ffmpeg that can send over SRT, or
// skips the test.
func ffmpegSRT(t *testing.T) string {
	t.Helper()
	ffmpeg := need(t, "ffmpeg")
	out, err := exec.CommandContext(context.Background(), ffmpeg, "-hide_banner", "-protocols").Output() //nolint:gosec // ffmpeg is found by need.
	if err != nil {
		t.Fatalf("ffmpeg could not list its protocols: %v", err)
	}
	_, output, _ := strings.Cut(string(out), "Output:")
	for _, line := range strings.Split(output, "\n") {
		if strings.TrimSpace(line) == "srt" {
			return ffmpeg
		}
	}
	needSRT(t, "ffmpeg", "ffmpeg -protocols lists no srt output protocol")
	return ""
}

// ffmpegSRTArgs returns ffmpeg arguments that stream a tone encoded with
// encode, in the muxer format, over SRT to path with passphrase.
func ffmpegSRTArgs(s *srtServer, path, passphrase string, encode []string, format string) []string {
	args := []string{"-nostdin", "-hide_banner", "-loglevel", "warning", "-re",
		"-f", "lavfi", "-i", fmt.Sprintf("sine=frequency=440:duration=%d", sourceToneSeconds)}
	args = append(args, encode...)
	q := url.Values{"streamid": {path}, "pkt_size": {"1316"}}
	if passphrase != "" {
		q.Set("passphrase", passphrase)
	}
	return append(args, "-f", format, "srt://"+s.srtAddr+"?"+q.Encode())
}

func TestFFmpegSRT(t *testing.T) {
	ffmpeg := ffmpegSRT(t)
	for _, tt := range []struct {
		name, path, format, codec, logged string
		encode                            []string
		check                             func(t *testing.T, file string)
	}{
		{"mp3", "/srt-mp3", "mp3", "mp3", "mpeg", []string{"-c:a", "libmp3lame", "-b:a", "128k"},
			func(t *testing.T, file string) { wholeFrames(t, file, mp3.Parse) }},
		{"aac", "/srt-aac", "adts", "aac", "aac", []string{"-c:a", "aac", "-b:a", "96k"},
			func(t *testing.T, file string) { wholeFrames(t, file, adts.Parse) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := startSRTServer(t, tt.path)
			startSource(t, ffmpeg, ffmpegSRTArgs(s, tt.path, srtPassphrase, tt.encode, tt.format)...)
			file := record(t, s.server, tt.path, 4*time.Second)
			line := sourceLine(t, s.server, tt.path)
			if !strings.Contains(line, "protocol=srt") || !strings.Contains(line, "format="+tt.logged) {
				t.Errorf("the source was not taken as %s over SRT: %s", tt.codec, line)
			}
			probe(t, file, tt.codec, 2)
			tt.check(t, file)
		})
	}
}

// TestFFmpegSRTRefused checks that an SRT source without the mount's
// passphrase is refused, and that the refusal is logged.
func TestFFmpegSRTRefused(t *testing.T) {
	ffmpeg := ffmpegSRT(t)
	for _, tt := range []struct {
		name, passphrase, id string
	}{
		{"wrong passphrase", "not-the-srt-passphrase", "SW-SOURCE-AUTH-FAILED"},
		{"no encryption", "", "SW-SRT-UNENCRYPTED"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := startSRTServer(t, "/srt")
			startSource(t, ffmpeg, ffmpegSRTArgs(s, "/srt", tt.passphrase, []string{"-c:a", "libmp3lame"}, "mp3")...)
			eventually.True(t, 15*time.Second, "the refusal to be logged", func() bool { return strings.Contains(s.logs.String(), tt.id) })
			if strings.Contains(s.logs.String(), "A source connected") {
				t.Error("the source was taken")
			}
		})
	}
}

// liquidsoapSRT returns the path of a Liquidsoap whose output.srt takes
// a stream ID and a passphrase, or skips the test.
func liquidsoapSRT(t *testing.T) string {
	t.Helper()
	liquidsoap := need(t, "liquidsoap")
	out, err := exec.CommandContext(context.Background(), liquidsoap, "-h", "output.srt").CombinedOutput() //nolint:gosec // liquidsoap is found by need.
	if err != nil {
		needSRT(t, "liquidsoap", fmt.Sprintf("liquidsoap -h output.srt failed (%v):\n%s", err, out))
	}
	for _, param := range []string{"streamid", "passphrase"} {
		if !strings.Contains(string(out), param) {
			needSRT(t, "liquidsoap", fmt.Sprintf("its output.srt has no %s parameter:\n%s", param, out))
		}
	}
	return liquidsoap
}

func TestLiquidsoapSRT(t *testing.T) {
	liquidsoap := liquidsoapSRT(t)
	s := startSRTServer(t, "/srt")
	host, port, err := net.SplitHostPort(s.srtAddr)
	if err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf("output.srt(%%mp3, host=%q, port=%s, mode=\"caller\", streamid=%q, passphrase=%q, sine(440.))",
		host, port, "/srt", srtPassphrase)
	startSource(t, liquidsoap, script)
	file := record(t, s.server, "/srt", 4*time.Second)
	// Record how this Liquidsoap version connects, without assuming it.
	line := sourceLine(t, s.server, "/srt")
	t.Logf("Liquidsoap connected: %s", line)
	if !strings.Contains(line, "protocol=srt") || !strings.Contains(line, "format=mpeg") {
		t.Errorf("the source was not taken as MPEG audio over SRT: %s", line)
	}
	probe(t, file, "mp3", 2)
	wholeFrames(t, file, mp3.Parse)
}
