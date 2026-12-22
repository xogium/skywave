// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build interop

// Package interop runs the skywave binary against real third-party
// sources and checks what a listener receives with ffprobe. Every
// stream is a test tone generated on the fly; no audio files are used.
//
// The tests run only with -tags interop; scripts/interop.sh runs them.
// A test whose tool is not installed is skipped, unless the tool is
// listed in SKYWAVE_INTEROP_REQUIRE (comma-separated), as CI does, in
// which case it fails.
//
// SKYWAVE_INTEROP_KEEP names a directory that receives what a failed test
// worked with: recordings, decoded audio, generated files, configurations
// and the server's log.
package interop

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	encbinary "encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/adts"
	"github.com/xogium/skywave/internal/codec/flac"
	"github.com/xogium/skywave/internal/codec/mp3"
	"github.com/xogium/skywave/internal/codec/ogg"
	"github.com/xogium/skywave/internal/eventually"
)

const password = "interop-secret"

// need returns the path of tool, or skips or fails the test when it is
// not installed.
func need(t *testing.T, tool string) string {
	t.Helper()
	path, err := exec.LookPath(tool)
	if err == nil {
		return path
	}
	if slices.Contains(strings.Split(os.Getenv("SKYWAVE_INTEROP_REQUIRE"), ","), tool) {
		t.Fatalf("%s is required by SKYWAVE_INTEROP_REQUIRE but is not installed: %v", tool, err)
	}
	t.Skipf("%s is not installed", tool)
	return ""
}

// tempDir returns a directory for the test's files, as t.TempDir does. When
// the test fails, they are copied to a directory named after it under
// SKYWAVE_INTEROP_KEEP, if that is set, before they are removed.
func tempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	keep := os.Getenv("SKYWAVE_INTEROP_KEEP")
	if keep == "" {
		return dir
	}
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		// Each call of t.TempDir in a test gives another last element.
		// CI cannot store files whose names hold some characters.
		name := strings.Map(func(r rune) rune {
			if strings.ContainsRune(`":<>|*?\`, r) {
				return '_'
			}
			return r
		}, t.Name())
		to := filepath.Join(keep, filepath.FromSlash(name), filepath.Base(dir))
		if err := os.CopyFS(to, os.DirFS(dir)); err != nil {
			t.Logf("the test's files could not all be kept: %v", err)
			return
		}
		t.Logf("the test's files are kept in %s", to)
	})
	return dir
}

// lockedBuffer collects the server's log.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// server is a running skywave serve process.
type server struct {
	addr string
	logs *lockedBuffer
}

var (
	buildOnce sync.Once
	binary    string
	buildErr  error
)

// skywaveBinary builds the skywave command once per test run.
func skywaveBinary(t *testing.T) string {
	t.Helper()
	buildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "skywave-interop-")
		if err != nil {
			buildErr = err
			return
		}
		binary = filepath.Join(dir, "skywave")
		cmd := exec.CommandContext(context.Background(), "go", "build", "-o", binary, "github.com/xogium/skywave/cmd/skywave") //nolint:gosec // The output path is a temporary directory made here.
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			buildErr = fmt.Errorf("go build failed: %w\n%s", err, out)
		}
	})
	if buildErr != nil {
		t.Fatal(buildErr)
	}
	return binary
}

// freePort returns a loopback port that was free a moment ago.
func freePort(t *testing.T) int {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}

// startServer runs skywave serve with one mount per path, all with the
// same source password, until the test ends.
func startServer(t *testing.T, paths ...string) *server {
	t.Helper()
	var mounts strings.Builder
	for _, p := range paths {
		fmt.Fprintf(&mounts, "\n[[mount]]\npath = %q\n", p)
	}
	return startServerWith(t, mounts.String())
}

// startServerWith starts skywave serve like startServer, with extra added
// to the end of its configuration.
func startServerWith(t *testing.T, extra string) *server {
	t.Helper()
	return startServerAt(t, "127.0.0.1:"+strconv.Itoa(freePort(t)), extra)
}

// startServerAt starts skywave serve like startServerWith, listening on
// addr.
func startServerAt(t *testing.T, addr, extra string) *server {
	t.Helper()
	return startServerKeys(t, addr, "", extra)
}

// startServerKeys starts skywave serve like startServerAt, with
// serverKeys, whole lines, in the [server] table.
func startServerKeys(t *testing.T, addr, serverKeys, extra string) *server {
	t.Helper()
	bin := skywaveBinary(t)
	hashCmd := exec.CommandContext(context.Background(), bin, "hash-password") //nolint:gosec // bin is the skywave binary built by this test.
	hashCmd.Stdin = strings.NewReader(password + "\n")
	out, err := hashCmd.Output()
	if err != nil {
		t.Fatalf("skywave hash-password failed: %v", err)
	}
	hash := strings.TrimSpace(string(out))

	var cfg strings.Builder
	fmt.Fprintf(&cfg, "[server]\nlisten = [%q]\n%s\n[mount_defaults]\nsource_password_hash = %q\n", addr, serverKeys, hash)
	cfg.WriteString(extra)
	cfgPath := filepath.Join(tempDir(t), "skywave.toml")
	if err := os.WriteFile(cfgPath, []byte(cfg.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, bin, "serve", "-config", cfgPath) //nolint:gosec // bin is the skywave binary built by this test.
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 10 * time.Second
	logs := &lockedBuffer{}
	cmd.Stderr = logs
	if err := cmd.Start(); err != nil {
		t.Fatalf("could not start skywave serve: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		// After a cancellation Wait reports the context's error even
		// when the process exits cleanly, so the exit status decides.
		_ = cmd.Wait()
		if code := cmd.ProcessState.ExitCode(); code != 0 {
			t.Errorf("skywave serve exited with status %d after SIGINT, want 0", code)
		}
		if t.Failed() {
			t.Logf("server log:\n%s", logs.String())
			if err := os.WriteFile(filepath.Join(filepath.Dir(cfgPath), "server.log"), []byte(logs.String()), 0o600); err != nil {
				t.Logf("the server's log could not be written to a file: %v", err)
			}
		}
	})
	eventually.True(t, 10*time.Second, "skywave serve to listen", func() bool {
		return strings.Contains(logs.String(), "Listening for connections.")
	})
	return &server{addr: addr, logs: logs}
}

// startSource runs a source command until the test ends or it exits.
func startSource(t *testing.T, name string, args ...string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // name is a tool found by need; args are built by the test.
	var out lockedBuffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatalf("could not start %s: %v", name, err)
	}
	exited := make(chan error, 1)
	var at time.Time
	go func() {
		err := cmd.Wait()
		at = time.Now()
		exited <- err
	}()
	t.Cleanup(func() {
		// A tool that exited before the test stopped it is reported with
		// its exit status and the time, to compare with the server's log:
		// its stream ending early, or late, is otherwise hard to explain.
		var how string
		select {
		case err := <-exited:
			how = fmt.Sprintf("exited on its own (%v)", err)
			if err == nil {
				how = "exited on its own with status 0"
			}
			how += " at " + at.UTC().Format("2006-01-02T15:04:05.000Z")
			cancel()
		default:
			cancel()
			how = fmt.Sprintf("was stopped by the test (%v)", <-exited)
		}
		if t.Failed() {
			t.Logf("%s %s; its output:\n%s", name, how, out.String())
		}
	})
}

// waitSource waits until a source is connected to path: until a HEAD
// request for it succeeds.
func waitSource(t *testing.T, s *server, path string) {
	t.Helper()
	url := "http://" + s.addr + path
	eventually.True(t, 30*time.Second, "the source to connect to "+path, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodHead, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			return false
		}
		_ = r.Body.Close()
		return r.StatusCode == http.StatusOK
	})
}

// record connects a listener to path once the mount has a source, and
// saves what arrives within d to a file, whose path it returns.
func record(t *testing.T, s *server, path string, d time.Duration) string {
	t.Helper()
	waitSource(t, s, path)
	url := "http://" + s.addr + path
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("listener request for %s failed: %v", path, err)
	}
	defer resp.Body.Close() //nolint:errcheck // Read until the deadline; nothing to report on close.
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("listener got status %d for %s", resp.StatusCode, path)
	}
	file := filepath.Join(tempDir(t), "recording")
	f, err := os.Create(file) //nolint:gosec // The path is in the test's own temporary directory.
	if err != nil {
		t.Fatal(err)
	}
	n, err := io.Copy(f, resp.Body)
	if err != nil && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("listener stopped after %d bytes: %v", n, err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatalf("the listener received nothing from %s", path)
	}
	return file
}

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

// sourceLine waits for the server to log that a source connected to
// path, and returns that log line.
func sourceLine(t *testing.T, s *server, path string) string {
	t.Helper()
	var found string
	eventually.True(t, 5*time.Second, "the source to be logged", func() bool {
		sc := bufio.NewScanner(strings.NewReader(s.logs.String()))
		for sc.Scan() {
			line := sc.Text()
			if strings.Contains(line, "A source connected") && strings.Contains(line, "mount="+path+" ") {
				found = line
				return true
			}
		}
		return false
	})
	return found
}

func ffmpegArgs(s *server, path string, extra ...string) []string {
	return ffmpegArgsFor(s, path, []string{"-c:a", "libmp3lame", "-b:a", "128k", "-content_type", "audio/mpeg"}, "mp3", extra...)
}

// sourceToneSeconds is how long a test source's tone lasts. Each test
// stops its source when it ends, and one that needs a shorter stream
// passes -t, so the tone only has to outlast the longest test: one that
// starts several players per step, as TestICYTitles does, can take more
// than a minute on a busy machine.
const sourceToneSeconds = 600

// ffmpegArgsFor returns ffmpeg arguments that stream a tone encoded with
// encode, in the muxer format, to path.
func ffmpegArgsFor(s *server, path string, encode []string, format string, extra ...string) []string {
	args := []string{"-nostdin", "-hide_banner", "-loglevel", "warning", "-re",
		"-f", "lavfi", "-i", fmt.Sprintf("sine=frequency=440:duration=%d", sourceToneSeconds)}
	args = append(args, encode...)
	args = append(args, extra...)
	return append(args, "-f", format, "icecast://source:"+password+"@"+s.addr+path)
}

func TestFFmpegPut(t *testing.T) {
	ffmpeg := need(t, "ffmpeg")
	s := startServer(t, "/put")
	startSource(t, ffmpeg, ffmpegArgs(s, "/put")...)
	file := record(t, s, "/put", 3*time.Second)
	if line := sourceLine(t, s, "/put"); !strings.Contains(line, "method=PUT ") {
		t.Errorf("ffmpeg did not connect with PUT: %s", line)
	}
	probe(t, file, "mp3", 2)
	wholeFrames(t, file, mp3.Parse)
}

func TestFFmpegAAC(t *testing.T) {
	ffmpeg := need(t, "ffmpeg")
	s := startServer(t)
	startSource(t, ffmpeg, ffmpegArgsFor(s, "/aac", []string{"-c:a", "aac", "-b:a", "96k", "-content_type", "audio/aac"}, "adts")...)
	file := record(t, s, "/aac", 3*time.Second)
	if line := sourceLine(t, s, "/aac"); !strings.Contains(line, "format=aac") {
		t.Errorf("the AAC source was not framed: %s", line)
	}
	probe(t, file, "aac", 2)
	wholeFrames(t, file, adts.Parse)
}

// TestFFmpegMountOnTheFly streams to a path that has no [[mount]] table.
func TestFFmpegMountOnTheFly(t *testing.T) {
	ffmpeg := need(t, "ffmpeg")
	s := startServer(t)
	startSource(t, ffmpeg, ffmpegArgs(s, "/unlisted")...)
	file := record(t, s, "/unlisted", 3*time.Second)
	if line := sourceLine(t, s, "/unlisted"); !strings.Contains(line, "created the mount on the fly") {
		t.Errorf("the source did not create its mount: %s", line)
	}
	probe(t, file, "mp3", 2)
}

func TestFFmpegSource(t *testing.T) {
	ffmpeg := need(t, "ffmpeg")
	s := startServer(t, "/source")
	startSource(t, ffmpeg, ffmpegArgs(s, "/source", "-legacy_icecast", "1")...)
	file := record(t, s, "/source", 3*time.Second)
	if line := sourceLine(t, s, "/source"); !strings.Contains(line, "method=SOURCE ") {
		t.Errorf("ffmpeg -legacy_icecast 1 did not connect with SOURCE: %s", line)
	}
	probe(t, file, "mp3", 2)
	wholeFrames(t, file, mp3.Parse)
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

// hasEncoder reports whether ffmpeg has the encoder name.
func hasEncoder(t *testing.T, ffmpeg, name string) bool {
	t.Helper()
	out, err := exec.CommandContext(context.Background(), ffmpeg, "-hide_banner", "-encoders").Output()
	if err != nil {
		t.Fatalf("ffmpeg could not list its encoders: %v", err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		if f := strings.Fields(line); len(f) >= 2 && f[1] == name {
			return true
		}
	}
	return false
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

// icyTitleOnJoin returns the title in the first metadata block of a
// listener joining path, joining again until it is want or 15 seconds
// have passed: a listener joins burst_size bytes back, which at the test
// streams' bitrate is about 4 seconds of audio sent before the newest.
func icyTitleOnJoin(t *testing.T, s *server, path, want string) string {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		got := icyTitle(t, s, path)
		if got == want || time.Now().After(deadline) {
			return got
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// icyTitle asks path for ICY metadata and returns the title in the
// first metadata block Skywave sends.
func icyTitle(t *testing.T, s *server, path string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+s.addr+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Icy-MetaData", "1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("listener request for %s failed: %v", path, err)
	}
	defer resp.Body.Close() //nolint:errcheck // Only the first block is read.
	metaint, err := strconv.Atoi(resp.Header.Get("icy-metaint"))
	if err != nil || metaint <= 0 {
		t.Fatalf("%s answered with icy-metaint %q", path, resp.Header.Get("icy-metaint"))
	}
	br := bufio.NewReader(resp.Body)
	if _, err := br.Discard(metaint); err != nil {
		t.Fatalf("could not read the first %d bytes of %s: %v", metaint, path, err)
	}
	n, err := br.ReadByte()
	if err != nil {
		t.Fatalf("could not read the first metadata block of %s: %v", path, err)
	}
	block := make([]byte, int(n)*16)
	if _, err := io.ReadFull(br, block); err != nil {
		t.Fatalf("could not read the first metadata block of %s: %v", path, err)
	}
	_, title, ok := strings.Cut(string(bytes.TrimRight(block, "\x00")), "StreamTitle='")
	if !ok {
		return ""
	}
	title, _, _ = strings.Cut(title, "';")
	return title
}

// TestFFmpegOgg streams Ogg Opus and Ogg FLAC from ffmpeg and checks
// that a listener joining several seconds in receives the stream's
// header pages, then whole pages from a point where it can decode.
func TestFFmpegOgg(t *testing.T) {
	ffmpeg := need(t, "ffmpeg")
	for _, tt := range []struct {
		name, codec, head string
		encode            []string
		rate              int64
	}{
		{"opus", "opus", "OpusHead", []string{"-c:a", "libopus", "-b:a", "256k"}, 48000},
		{"flac", "flac", "\x7fFLAC", []string{"-c:a", "flac"}, 44100},
		{"vorbis", "vorbis", "\x01vorbis", []string{"-c:a", "libvorbis"}, 44100},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if !hasEncoder(t, ffmpeg, tt.encode[1]) {
				t.Skipf("this ffmpeg has no %s encoder", tt.encode[1])
			}
			s := startServer(t)
			path := "/" + tt.name
			encode := append(slices.Clone(tt.encode), "-content_type", "audio/ogg")
			startSource(t, ffmpeg, ffmpegArgsFor(s, path, encode, "ogg")...)
			waitSource(t, s, path)
			time.Sleep(8 * time.Second) // Past the burst, so the next listener joins mid-stream.
			file := record(t, s, path, 3*time.Second)
			if line := sourceLine(t, s, path); !strings.Contains(line, "format=ogg") {
				t.Errorf("the Ogg source was not framed: %s", line)
			}
			probe(t, file, tt.codec, 1)
			oggJoin(t, file, tt.head, tt.rate)
			decodes(t, file)
		})
	}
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

// TestFFmpegFLAC streams native FLAC from ffmpeg and checks that a
// listener joining several seconds in receives the fLaC marker and
// STREAMINFO, marked as the last metadata block, then whole frames.
func TestFFmpegFLAC(t *testing.T) {
	ffmpeg := need(t, "ffmpeg")
	s := startServer(t)
	startSource(t, ffmpeg, ffmpegArgsFor(s, "/flac", []string{"-c:a", "flac", "-content_type", "audio/flac"}, "flac")...)
	waitSource(t, s, "/flac")
	time.Sleep(8 * time.Second) // Past the burst, so the next listener joins mid-stream.
	file := record(t, s, "/flac", 3*time.Second)
	if line := sourceLine(t, s, "/flac"); !strings.Contains(line, "format=flac") {
		t.Errorf("the FLAC source was not framed: %s", line)
	}
	data, err := os.ReadFile(file) //nolint:gosec // The test's own recording.
	if err != nil {
		t.Fatal(err)
	}
	if len(data) < 42 || string(data[:4]) != "fLaC" || data[4] != 0x80 || !flac.IsStreamInfo(data[4:42]) {
		t.Fatalf("the recording does not start with fLaC and a STREAMINFO block marked last: %x", data[:min(8, len(data))])
	}
	if frames, garbage := flacUnits(data); garbage != 0 || frames < 10 {
		t.Errorf("the recording holds %d whole frames and %d bytes that are not part of one", frames, garbage)
	}
	// A live FLAC stream's STREAMINFO gives no total length, so ffprobe
	// reports no duration; the frame count above stands in for it.
	probe(t, file, "flac", 0)
	decodes(t, file)
}

func TestLiquidsoap(t *testing.T) {
	liquidsoap := need(t, "liquidsoap")
	s := startServer(t, "/liquidsoap")
	host, port, err := net.SplitHostPort(s.addr)
	if err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf("output.icecast(%%vorbis, host=%q, port=%s, password=%q, mount=%q, sine(440.))",
		host, port, password, "/liquidsoap")
	startSource(t, liquidsoap, script)
	file := record(t, s, "/liquidsoap", 4*time.Second)
	// Record how this Liquidsoap version connects, without assuming it.
	t.Logf("Liquidsoap connected: %s", sourceLine(t, s, "/liquidsoap"))
	probe(t, file, "vorbis", 2)
}

// TestLiquidsoapShoutcast streams MP3 from Liquidsoap's Shoutcast output
// to a Shoutcast address, one port above the HTTP address Liquidsoap is
// given, and checks that the stream plays and that the title Liquidsoap
// sends to /admin.cgi on the HTTP address reaches the mount.
func TestLiquidsoapShoutcast(t *testing.T) {
	liquidsoap := need(t, "liquidsoap")
	ffmpeg := need(t, "ffmpeg")
	track := filepath.Join(tempDir(t), "track.mp3")
	gen := exec.CommandContext(context.Background(), ffmpeg, "-nostdin", "-loglevel", "error", //nolint:gosec // ffmpeg is found by need; the output is in the test's directory.
		"-f", "lavfi", "-i", "sine=frequency=440:duration=60", "-c:a", "libmp3lame", "-b:a", "128k",
		"-metadata", "title=Shoutcast Song", "-metadata", "artist=Skywave Test", track)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("could not make the test track: %v\n%s", err, out)
	}
	// Shoutcast encoders stream to the port above the one they are given.
	port := 0
	for range 20 {
		port = freePort(t)
		var lc net.ListenConfig
		ln, err := lc.Listen(context.Background(), "tcp4", "127.0.0.1:"+strconv.Itoa(port+1))
		if err == nil {
			_ = ln.Close()
			break
		}
	}
	extra := fmt.Sprintf("\n[[server.listener]]\naddress = \"127.0.0.1:%d\"\nshoutcast_mount = \"/sc\"\n", port+1)
	s := startServerAt(t, "127.0.0.1:"+strconv.Itoa(port), extra)
	script := fmt.Sprintf("output.shoutcast(%%mp3, host=%q, port=%d, password=%q, mksafe(single(%q)))", "127.0.0.1", port, password, track)
	startSource(t, liquidsoap, script)
	file := record(t, s, "/sc", 4*time.Second)
	t.Logf("Liquidsoap connected: %s", sourceLine(t, s, "/sc"))
	if line := sourceLine(t, s, "/sc"); !strings.Contains(line, "protocol=shoutcast") {
		t.Errorf("the source did not connect over the Shoutcast protocol: %s", line)
	}
	probe(t, file, "mp3", 2)
	eventually.True(t, 30*time.Second, "Liquidsoap to update the title", func() bool {
		return strings.Contains(s.logs.String(), "Shoutcast Song")
	})
	// Record what this Liquidsoap version sends, without assuming it.
	for line := range strings.Lines(s.logs.String()) {
		if strings.Contains(line, "mount=/sc") || strings.Contains(line, "SW-SHOUTCAST") || strings.Contains(line, "SW-METADATA") {
			t.Logf("server: %s", strings.TrimSpace(line))
		}
	}
}

// optional returns the path of tool, or "" when it is not installed;
// unlike need it does not skip the test, but it still fails when
// SKYWAVE_INTEROP_REQUIRE lists the tool.
func optional(t *testing.T, tool string) string {
	t.Helper()
	path, err := exec.LookPath(tool)
	if err == nil {
		return path
	}
	if slices.Contains(strings.Split(os.Getenv("SKYWAVE_INTEROP_REQUIRE"), ","), tool) {
		t.Fatalf("%s is required by SKYWAVE_INTEROP_REQUIRE but is not installed: %v", tool, err)
	}
	t.Logf("%s is not installed; skipping its checks", tool)
	return ""
}

// setTitle sets path's title through /admin/metadata with the source
// credentials, and fails unless Skywave accepts it.
func setTitle(t *testing.T, s *server, path, title string, extra ...string) {
	t.Helper()
	if err := updateTitle(s, path, title, extra...); err != nil {
		t.Fatal(err)
	}
}

// updateTitle is setTitle for goroutines other than the test's own: it
// returns what failed.
func updateTitle(s *server, path, title string, extra ...string) error {
	q := url.Values{"mount": {path}, "mode": {"updinfo"}, "song": {title}}
	for i := 0; i+1 < len(extra); i += 2 {
		q.Set(extra[i], extra[i+1])
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+s.addr+"/admin/metadata?"+q.Encode(), nil)
	if err != nil {
		return fmt.Errorf("the metadata update could not be made: %w", err)
	}
	req.SetBasicAuth("source", password)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("the metadata update failed: %w", err)
	}
	body, err := io.ReadAll(resp.Body)
	if cerr := resp.Body.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("the metadata update's answer could not be read: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the metadata update got status %d: %s", resp.StatusCode, body)
	}
	return nil
}

// ffprobeTitle returns the StreamTitle ffprobe reads from path.
func ffprobeTitle(t *testing.T, ffprobe string, s *server, path string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, ffprobe, "-v", "error", "-show_entries", "format_tags=StreamTitle", //nolint:gosec // ffprobe is found by need; the URL is the test server's.
		"-of", "default=nw=1:nk=1", "http://"+s.addr+path).Output()
	if err != nil {
		t.Fatalf("ffprobe could not read %s: %v", path, err)
	}
	return strings.TrimRight(string(out), "\r\n")
}

// mpvTitle returns the icy-title mpv reads from path.
func mpvTitle(t *testing.T, mpv string, s *server, path string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	// mpv 0.41 ignores the first ICY block of a connection and reports
	// the title from the second, which at 128 kbit/s and the default
	// icy_metaint takes a few seconds of real-time playback, so mpv
	// plays for six.
	//
	// The status line shows mpv's metadata property each time it is
	// redrawn, so the title is read from what mpv received rather than
	// from the tag list it prints, which some versions print only at the
	// start of playback.
	out, _ := exec.CommandContext(ctx, mpv, "--no-config", "--no-video", "--ao=null", "--length=6", //nolint:gosec // mpv is found by optional; the URL is the test server's.
		"--term-status-msg="+mpvStatusPrefix+"${metadata/by-key/icy-title:}",
		"http://"+s.addr+path).CombinedOutput() // mpv's exit status varies with how playback stops; the output is what counts.
	title := ""
	for line := range strings.Lines(strings.ReplaceAll(string(out), "\r", "\n")) {
		line = strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(line, mpvStatusPrefix); ok && v != "" {
			title = v
		} else if v, ok := strings.CutPrefix(line, "icy-title: "); ok && title == "" {
			title = v
		}
	}
	if title == "" {
		t.Fatalf("mpv received no icy-title for %s:\n%s\nmpv's request headers:\n%s", path, out, mpvRequest(t, mpv))
	}
	return title
}

// mpvRequest returns the header lines of the request mpv sends for a
// stream, captured by a server that only records it, so that a failure
// shows whether mpv asked for ICY metadata.
func mpvRequest(t *testing.T, mpv string) string {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		return "could not listen: " + err.Error()
	}
	defer func() { _ = ln.Close() }() // Only the captured request matters.
	got := make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			got <- "no request: " + err.Error()
			return
		}
		defer func() { _ = c.Close() }() // mpv is told the stream ended.
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		var head strings.Builder
		br := bufio.NewReader(c)
		for {
			line, err := br.ReadString('\n')
			head.WriteString(line)
			if err != nil || strings.TrimSpace(line) == "" {
				break
			}
		}
		got <- head.String()
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = exec.CommandContext(ctx, mpv, "--no-config", "--no-video", "--ao=null", "--length=1", //nolint:gosec // mpv is found by optional; the URL is the capture server's.
		"http://"+ln.Addr().String()+"/capture").Run() // mpv fails to play the empty reply; the request is what counts.
	select {
	case h := <-got:
		return h
	case <-time.After(time.Second):
		return "mpv sent no request."
	}
}

// mpvStatusPrefix starts the status line mpvTitle asks mpv for.
const mpvStatusPrefix = "skywave-title: "

// TestICYTitles sets titles that need care through /admin/metadata and
// checks what real players read from the stream's ICY metadata.
func TestICYTitles(t *testing.T) {
	ffmpeg := need(t, "ffmpeg")
	ffprobe := need(t, "ffprobe")
	mpv := optional(t, "mpv")
	s := startServer(t)
	startSource(t, ffmpeg, ffmpegArgs(s, "/titles")...)
	// Waits until audio arrives: ffmpeg can lag half a second at startup
	// on a busy machine, so a shorter wait can end before the first frame.
	record(t, s, "/titles", 2*time.Second)
	tests := []struct {
		set, want string
		extra     []string
	}{
		{"Guns N' Roses - Don't Cry", "Guns N' Roses - Don't Cry", nil},
		{"A; B - C;D", "A; B - C;D", nil},
		{`He said "hi"`, `He said "hi"`, nil},
		{"Björk – Jóga 日本", "Björk – Jóga 日本", nil},
		// Players end the title at the first "';", so Skywave sends that
		// apostrophe as U+2019.
		{"It';s here", "It\u2019;s here", nil},
		// StreamUrl and json follow StreamTitle in the same block.
		{"Example Artist - Don't Stop", "Example Artist - Don't Stop", []string{
			"url", "https://radio.example.com/art/titles/cover.jpg",
			"json", `{"artist": "Example Artist", "title": "Don't Stop", "album": "Example \"Album\"", "year": 1997}`,
		}},
	}
	prev := ""
	for _, tt := range tests {
		setTitle(t, s, "/titles", tt.set, tt.extra...)
		// A listener joining now starts burst_size bytes back, in audio
		// sent before the title changed, so its first block carries the
		// previous title; once that audio has left the burst, joining
		// listeners start with the new title.
		if got := icyTitle(t, s, "/titles"); got != prev {
			t.Errorf("right after the title %q was set, the first ICY metadata block carries %q, want the previous title %q", tt.set, got, prev)
		}
		if got := icyTitleOnJoin(t, s, "/titles", tt.want); got != tt.want {
			t.Errorf("the first ICY metadata block carries %q for the title %q, want %q", got, tt.set, tt.want)
		}
		prev = tt.want
		if got := ffprobeTitle(t, ffprobe, s, "/titles"); got != tt.want {
			t.Errorf("ffprobe reads %q for the title %q, want %q", got, tt.set, tt.want)
		}
		if mpv != "" {
			if got := mpvTitle(t, mpv, s, "/titles"); got != tt.want {
				t.Errorf("mpv reads %q for the title %q, want %q", got, tt.set, tt.want)
			}
		}
	}
}

// TestLiquidsoapMetadata plays a tagged MP3 file through Liquidsoap,
// which sends the track's metadata to /admin/metadata itself.
func TestLiquidsoapMetadata(t *testing.T) {
	liquidsoap := need(t, "liquidsoap")
	ffmpeg := need(t, "ffmpeg")
	ffprobe := need(t, "ffprobe")
	track := filepath.Join(tempDir(t), "track.mp3")
	gen := exec.CommandContext(context.Background(), ffmpeg, "-nostdin", "-loglevel", "error", //nolint:gosec // ffmpeg is found by need; the output is in the test's directory.
		"-f", "lavfi", "-i", "sine=frequency=440:duration=60", "-c:a", "libmp3lame", "-b:a", "128k",
		"-metadata", "title=Don't Stop", "-metadata", "artist=Skywave Test", track)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("could not make the test track: %v\n%s", err, out)
	}
	s := startServer(t)
	host, port, err := net.SplitHostPort(s.addr)
	if err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf("output.icecast(%%mp3, host=%q, port=%s, password=%q, mount=%q, mksafe(single(%q)))",
		host, port, password, "/lsmeta", track)
	startSource(t, liquidsoap, script)
	eventually.True(t, 30*time.Second, "Liquidsoap to update the title", func() bool {
		return strings.Contains(s.logs.String(), "The mount's metadata was updated. mount=/lsmeta")
	})
	// Record what this Liquidsoap version sends, without assuming it.
	for line := range strings.Lines(s.logs.String()) {
		if strings.Contains(line, "mount=/lsmeta") {
			t.Logf("server: %s", strings.TrimSpace(line))
		}
	}
	if got := ffprobeTitle(t, ffprobe, s, "/lsmeta"); !strings.Contains(got, "Don't Stop") {
		t.Errorf("ffprobe reads the title %q, want it to contain the track's title", got)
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

// TestTakeover has a second ffmpeg source take over a mount whose
// on_source_conflict is replace while a listener plays it. The second
// stream can continue the first, so the listener stays connected and
// receives it after the first, at a frame boundary: for Ogg, after the
// first link's last page, as a new link; for FLAC, without a second
// STREAMINFO.
func TestTakeover(t *testing.T) {
	ffmpeg := need(t, "ffmpeg")
	for _, tt := range []struct {
		name, format string
		encode       []string
	}{
		{"mp3", "mp3", []string{"-c:a", "libmp3lame", "-b:a", "128k", "-content_type", "audio/mpeg"}},
		{"opus", "ogg", []string{"-c:a", "libopus", "-b:a", "128k", "-ar", "48000", "-content_type", "audio/ogg"}},
		{"flac", "flac", []string{"-c:a", "flac", "-content_type", "audio/flac"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := startServerWith(t, "\n[[mount]]\npath = \"/takeover\"\non_source_conflict = \"replace\"\n")
			startSource(t, ffmpeg, ffmpegArgsFor(s, "/takeover", tt.encode, tt.format)...)
			waitSource(t, s, "/takeover")
			// The second source connects four seconds into the recording.
			startSource(t, "sh", append([]string{"-c", `sleep 4 && exec "$0" "$@"`, ffmpeg},
				ffmpegArgsFor(s, "/takeover", tt.encode, tt.format)...)...)
			file := record(t, s, "/takeover", 12*time.Second)
			logs := s.logs.String()
			if !strings.Contains(logs, "took over the mount from the source that was connected") {
				t.Fatalf("the second source did not take the mount over")
			}
			if !strings.Contains(logs, "so they stayed connected. mount=/takeover") {
				t.Errorf("Skywave did not log that the listeners stayed connected")
			}
			if strings.Contains(logs, "A listener was disconnected because the stream it was playing ended. mount=/takeover") {
				t.Errorf("the listener was disconnected at the takeover")
			}
			switch tt.name {
			case "mp3":
				probe(t, file, "mp3", 10)
				decodes(t, file)
			case "opus":
				if links := oggLinks(t, file); links != 2 {
					t.Errorf("the recording holds %d links, want 2: the first source's and the second's", links)
				}
				t.Cleanup(func() {
					if t.Failed() {
						for _, line := range oggPages(t, file) {
							t.Logf("recording: %s", line)
						}
					}
				})
				oggChain(t, file)
				chainDecodes(t, file)
			case "flac":
				data, err := os.ReadFile(file) //nolint:gosec // The test's own recording.
				if err != nil {
					t.Fatal(err)
				}
				// 12 seconds at 44.1 kHz in ffmpeg's 4608-sample frames is
				// about 115 frames.
				if frames, garbage := flacUnits(data); garbage != 0 || frames < 100 {
					t.Errorf("the recording holds %d whole frames and %d bytes that are not part of one, want over 100 and none", frames, garbage)
				}
				chainDecodes(t, file)
			}
		})
	}
}

// TestFallback has a listener of /live, whose fallback is /auto, a mount
// created on the fly by its own ffmpeg source, stay connected while the
// source of /live stops, /live plays /auto after its reconnect grace
// time, and a new source connects to /live again. For Ogg, the recording
// is a chain of three links: the first source's, /auto's and the new
// source's; for FLAC, one stream without a second STREAMINFO.
func TestFallback(t *testing.T) {
	ffmpeg := need(t, "ffmpeg")
	for _, tt := range []struct {
		name, format string
		encode       []string
	}{
		{"mp3", "mp3", []string{"-c:a", "libmp3lame", "-b:a", "128k", "-content_type", "audio/mpeg"}},
		{"opus", "ogg", []string{"-c:a", "libopus", "-b:a", "128k", "-ar", "48000", "-content_type", "audio/ogg"}},
		{"flac", "flac", []string{"-c:a", "flac", "-content_type", "audio/flac"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := startServerWith(t, "\n[[mount]]\npath = \"/live\"\nfallback = \"/auto\"\nreconnect_grace = \"1s\"\n")
			startSource(t, ffmpeg, ffmpegArgsFor(s, "/auto", tt.encode, tt.format)...)
			waitSource(t, s, "/auto")
			// The first source of /live stops after four seconds; the next
			// connects eight seconds after it started.
			startSource(t, ffmpeg, ffmpegArgsFor(s, "/live", tt.encode, tt.format, "-t", "4")...)
			startSource(t, "sh", append([]string{"-c", `sleep 8 && exec "$0" "$@"`, ffmpeg},
				ffmpegArgsFor(s, "/live", tt.encode, tt.format)...)...)
			file := record(t, s, "/live", 13*time.Second)
			logs := s.logs.String()
			for _, want := range []string{
				"The mount has no source, so its listeners now receive its fallback's stream. mount=/live fallback=/auto",
				"A source connected to the mount while its listeners were receiving its fallback's stream. mount=/live",
				"so they stayed connected. mount=/live",
			} {
				if !strings.Contains(logs, want) {
					t.Errorf("logs lack %q", want)
				}
			}
			if strings.Contains(logs, "A listener was disconnected because the stream it was playing ended. mount=/live") {
				t.Errorf("the listener was disconnected")
			}
			switch tt.name {
			case "mp3":
				probe(t, file, "mp3", 11)
				decodes(t, file)
			case "opus":
				if links := oggLinks(t, file); links != 3 {
					t.Errorf("the recording holds %d links, want 3: the first source's, the fallback's and the second source's", links)
				}
				t.Cleanup(func() {
					if t.Failed() {
						for _, line := range oggPages(t, file) {
							t.Logf("recording: %s", line)
						}
					}
				})
				oggChain(t, file, 2)
				chainDecodes(t, file)
			case "flac":
				data, err := os.ReadFile(file) //nolint:gosec // The test's own recording.
				if err != nil {
					t.Fatal(err)
				}
				if frames, garbage := flacUnits(data); garbage != 0 || frames < 100 {
					t.Errorf("the recording holds %d whole frames and %d bytes that are not part of one, want over 100 and none", frames, garbage)
				}
				chainDecodes(t, file)
			}
		})
	}
}

// makeFallbackFile encodes seconds of a tone as a file named name with
// encode, the arguments of a source, and returns its path.
func makeFallbackFile(t *testing.T, ffmpeg, name string, seconds int, encode []string, format string) string {
	t.Helper()
	file := filepath.Join(tempDir(t), name)
	args := []string{"-nostdin", "-v", "error", "-f", "lavfi", "-i", fmt.Sprintf("sine=frequency=880:duration=%d", seconds)}
	for i := 0; i < len(encode); i += 2 {
		if encode[i] != "-content_type" {
			args = append(args, encode[i], encode[i+1])
		}
	}
	args = append(args, "-metadata", "title=Back soon", "-f", format, file)
	if out, err := exec.CommandContext(context.Background(), ffmpeg, args...).CombinedOutput(); err != nil { //nolint:gosec // ffmpeg is found by need; the arguments are the test's own.
		t.Fatalf("ffmpeg could not make the file: %v\n%s", err, out)
	}
	return file
}

// mpvPlays plays the mount at path with mpv for seconds and fails unless
// the audio it decoded, a mono stream at rate, is about that long. mpv's
// own clock does not tell: it starts again wherever native FLAC frame
// numbers do.
func mpvPlays(t *testing.T, mpv string, s *server, path string, rate, seconds int) {
	t.Helper()
	// It takes a moment to start, and receives a burst of up to a few
	// seconds at once.
	if played := float64(len(mpvDecodes(t, mpv, s, path, rate, seconds))) / float64(2*rate); played < float64(seconds)-2 || played > float64(seconds)+8 {
		t.Errorf("mpv decoded %.1f seconds of audio from %s in %d seconds", played, path, seconds)
	}
}

// mpvDecodes plays the mount at path with mpv for seconds, checks that it
// plays until then without decoding errors, and returns the audio it
// decoded as mono 16-bit samples at rate. With 0 seconds, the stream must
// end instead, within half a minute.
func mpvDecodes(t *testing.T, mpv string, s *server, path string, rate, seconds int) []byte {
	t.Helper()
	ends := seconds == 0
	if ends {
		seconds = 30
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(seconds)*time.Second)
	defer cancel()
	file := filepath.Join(tempDir(t), "pcm")
	cmd := exec.CommandContext(ctx, mpv, "--no-config", "--no-video", "--ao=pcm", "--ao-pcm-file="+file, "--ao-pcm-waveheader=no", //nolint:gosec // mpv is found by optional; the URL is the test server's.
		"--audio-format=s16", "--audio-samplerate="+strconv.Itoa(rate), "--audio-channels=mono", "--msg-level=all=warn", "--term-status-msg=", "http://"+s.addr+path)
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 10 * time.Second
	out, _ := cmd.CombinedOutput() // The test stops it, so its exit status says nothing.
	if ended := ctx.Err() == nil; ended != ends {
		t.Errorf("mpv stopped playing %s on its own: %v, want %v:\n%s", path, ended, ends, out)
	}
	if strings.Contains(string(out), "Error decoding") {
		t.Errorf("mpv reported errors decoding %s:\n%s", path, out)
	}
	pcm, err := os.ReadFile(file) //nolint:gosec // The path is in the test's own temporary directory.
	if err != nil {
		t.Fatalf("mpv played nothing from %s: %v\n%s", path, err, out)
	}
	return pcm
}

// TestFallbackFile streams each format to a mount with a fallback_file
// of two seconds made by ffmpeg, stops the source, and lets another
// connect after the file has started over several times. The listener
// must stay connected throughout and receive whole frames or links that
// ffmpeg decodes, and mpv must play across the file's seams.
func TestFallbackFile(t *testing.T) {
	ffmpeg := need(t, "ffmpeg")
	mpv := optional(t, "mpv")
	for _, tt := range []struct {
		name, format string
		encode       []string
	}{
		{"mp3", "mp3", []string{"-c:a", "libmp3lame", "-b:a", "128k", "-content_type", "audio/mpeg"}},
		{"aac", "adts", []string{"-c:a", "aac", "-b:a", "96k", "-content_type", "audio/aac"}},
		{"opus", "ogg", []string{"-c:a", "libopus", "-b:a", "128k", "-ar", "48000", "-content_type", "audio/ogg"}},
		{"oggflac", "ogg", []string{"-c:a", "flac", "-content_type", "audio/ogg"}},
		{"flac", "flac", []string{"-c:a", "flac", "-content_type", "audio/flac"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			file := makeFallbackFile(t, ffmpeg, "back-soon", 2, tt.encode, tt.format)
			s := startServerWith(t, fmt.Sprintf("\n[[mount]]\npath = \"/live\"\nfallback_file = %q\nreconnect_grace = \"1s\"\n"+
				"\n[[mount]]\npath = \"/file\"\nfallback_file = %q\n", file, file))
			startSource(t, ffmpeg, ffmpegArgsFor(s, "/live", tt.encode, tt.format, "-t", "4")...)
			// The mount plays the file until the source's first audio is
			// published, a moment after it connects. A listener that joined
			// before then would be set up for the file's stream, which a
			// FLAC source, with larger frames, cannot continue.
			eventually.True(t, 10*time.Second, "the first source's audio to replace the file's", func() bool {
				logs := s.logs.String()
				return strings.Contains(logs, "so they stayed connected. mount=/live") ||
					strings.Contains(logs, "new listeners receive the new one. mount=/live")
			})
			before := len(s.logs.String())
			startSource(t, "sh", append([]string{"-c", `sleep 11 && exec "$0" "$@"`, ffmpeg},
				ffmpegArgsFor(s, "/live", tt.encode, tt.format)...)...)
			if mpv != "" {
				t.Run("mpv", func(t *testing.T) {
					t.Parallel()
					rate := 44100
					if tt.name == "opus" {
						rate = 48000
					}
					mpvPlays(t, mpv, s, "/file", rate, 9)
				})
			}
			recording := record(t, s, "/live", 15*time.Second)
			logs := s.logs.String()
			if !strings.Contains(logs, "its listeners now receive its fallback_file, played in a loop. mount=/live fallback_file=back-soon") {
				t.Error("logs do not say that the file played")
			}
			for _, bad := range []string{"SW-FALLBACK", "because the stream it was playing ended. mount=/live"} {
				if strings.Contains(logs, bad) {
					t.Errorf("logs hold %q", bad)
				}
			}
			if !strings.Contains(logs[before:], "so they stayed connected. mount=/live") {
				t.Error("logs do not say that the listener stayed connected when the second source came")
			}
			switch tt.name {
			case "mp3":
				probe(t, recording, "mp3", 13)
				wholeFrames(t, recording, mp3.Parse)
				decodes(t, recording)
			case "aac":
				wholeFrames(t, recording, adts.Parse)
				decodes(t, recording)
			case "opus", "oggflac":
				if links := oggLinks(t, recording); links < 5 {
					t.Errorf("the recording holds %d links, want at least 5: the two sources' and one per pass of the file", links)
				}
				oggChain(t, recording, 1, 2)
				chainDecodes(t, recording)
			case "flac":
				data, err := os.ReadFile(recording) //nolint:gosec // The test's own recording.
				if err != nil {
					t.Fatal(err)
				}
				if frames, garbage := flacUnits(data); garbage != 0 || frames < 100 {
					t.Errorf("the recording holds %d whole frames and %d bytes that are not part of one, want over 100 and none", frames, garbage)
				}
				chainDecodes(t, recording)
			}
		})
	}
}

// TestSongLog streams three songs, each a tone of its own, to a mount,
// and has a listener join in the middle of the first. The position in
// the listener's response head and the mount's song log must lead to
// each song's tone in the audio that ffmpeg decodes from the recording.
func TestSongLog(t *testing.T) {
	ffmpeg := need(t, "ffmpeg")
	const songSeconds = 3
	tones := []int{400, 700, 1100}
	for _, tt := range []struct {
		name, contentType, format string
		encode                    []string
		tagged                    bool // Whether the stream itself carries the titles.
	}{
		{"mp3", "audio/mpeg", "mp3", []string{"-c:a", "libmp3lame", "-b:a", "128k", "-write_xing", "0", "-id3v2_version", "0"}, false},
		{"aac", "audio/aac", "adts", []string{"-c:a", "aac", "-b:a", "96k"}, false},
		{"opus", "audio/ogg", "ogg", []string{"-c:a", "libopus", "-b:a", "96k", "-ar", "48000", "-page_duration", "100000"}, true},
		{"oggflac", "audio/ogg", "ogg", []string{"-c:a", "flac", "-page_duration", "100000"}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := startServerWith(t, "\n[[mount]]\npath = \"/live\"\nburst_size = 6000\nunpaced_allowance = \"1m\"\n")
			base := "http://" + s.addr + "/live"
			songs := make([][]byte, len(tones))
			for i, hz := range tones {
				args := append([]string{"-nostdin", "-v", "error", "-f", "lavfi", "-i", fmt.Sprintf("sine=frequency=%d:duration=%d", hz, songSeconds)}, tt.encode...)
				out, err := exec.CommandContext(t.Context(), ffmpeg, append(args, "-metadata", fmt.Sprintf("title=Tone %d", hz), "-f", tt.format, "-")...).Output() //nolint:gosec // ffmpeg is found by need; the arguments are the test's own.
				if err != nil {
					t.Fatalf("ffmpeg could not make a song: %v", err)
				}
				songs[i] = out
			}

			// net/http's client stops sending a body once the answer has
			// arrived, which Skywave sends at once.
			source, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", s.addr)
			if err != nil {
				t.Fatal(err)
			}
			defer source.Close() //nolint:errcheck // Closed below when the test gets that far.
			credentials := base64.StdEncoding.EncodeToString([]byte("source:" + password))
			if _, err := fmt.Fprintf(source, "PUT /live HTTP/1.0\r\nAuthorization: Basic %s\r\nContent-Type: %s\r\n\r\n", credentials, tt.contentType); err != nil {
				t.Fatal(err)
			}
			type recording struct {
				head http.Header
				data []byte
				err  error
			}
			recorded := make(chan recording, 1)
			var during []byte // The song log while the last song plays.
			for i, song := range songs {
				if !tt.tagged && i > 0 {
					songTitle(t, base, fmt.Sprintf("Tone %d", tones[i]))
				}
				// Frames that Skywave reads at once are one chunk, and a
				// burst starts at a chunk, so the song is sent in small
				// pieces, most of them once the source has been let in.
				for n, piece := range slices.Collect(slices.Chunk(song[:len(song)/2], 1000)) {
					if _, err := source.Write(piece); err != nil {
						t.Fatal(err)
					}
					if i == 0 && n == 5 {
						waitSource(t, s, "/live")
					}
					time.Sleep(2 * time.Millisecond)
				}
				if i == 0 {
					if !tt.tagged {
						songTitle(t, base, fmt.Sprintf("Tone %d", tones[0]))
					}
					time.Sleep(300 * time.Millisecond) // Until Skywave has read it all.
					resp, err := http.Get(base)        //nolint:gosec,noctx,bodyclose // The test's own server; the stream ends with the source's, and the goroutine below closes it.
					if err != nil {
						t.Fatal(err)
					}
					go func() {
						data, err := io.ReadAll(resp.Body)
						_ = resp.Body.Close() // Read to its end.
						recorded <- recording{resp.Header, data, err}
					}()
				}
				if _, err := source.Write(song[len(song)/2:]); err != nil {
					t.Fatal(err)
				}
				// So that the next title follows this song's audio.
				time.Sleep(300 * time.Millisecond)
			}
			_, during = httpGet(t, base+"/song-log")
			if err := source.Close(); err != nil {
				t.Fatal(err)
			}
			rec := <-recorded
			if rec.err != nil {
				t.Fatalf("the listener failed: %v", rec.err)
			}
			_, after := httpGet(t, base+"/song-log")

			type logged struct {
				Timeline string
				Songs    []struct {
					Song     string
					Position float64  `json:"position_seconds"`
					Duration *float64 `json:"duration_seconds"`
				}
			}
			var log, live logged
			if err := errors.Join(json.Unmarshal(after, &log), json.Unmarshal(during, &live)); err != nil {
				t.Fatal(err)
			}
			start, err := strconv.ParseFloat(rec.head.Get("Skywave-Position"), 64)
			if err != nil || start <= 0 || log.Timeline != rec.head.Get("Skywave-Timeline") {
				t.Fatalf("the response head has Skywave-Position %q and Skywave-Timeline %q; the log is %s", rec.head.Get("Skywave-Position"), rec.head.Get("Skywave-Timeline"), after)
			}
			if len(log.Songs) != len(tones) || len(live.Songs) != len(tones) || live.Songs[0].Duration != nil {
				t.Fatalf("the log is %s\nand was %s", after, during)
			}

			file := filepath.Join(tempDir(t), "recording")
			if err := os.WriteFile(file, rec.data, 0o600); err != nil {
				t.Fatal(err)
			}
			demuxer := tt.format
			if demuxer == "adts" {
				demuxer = "aac" // ffmpeg's name for reading it.
			}
			const rate = 48000
			pcm, err := exec.CommandContext(t.Context(), ffmpeg, "-nostdin", "-v", "quiet", "-f", demuxer, "-i", file, //nolint:gosec // ffmpeg is found by need; the file is the test's own.
				"-f", "s16le", "-ac", "1", "-ar", strconv.Itoa(rate), "-").Output()
			if err != nil {
				t.Fatalf("ffmpeg could not decode the recording: %v", err)
			}
			for i, hz := range tones {
				song := log.Songs[len(tones)-1-i]
				if song.Song != fmt.Sprintf("Tone %d", hz) || song.Duration == nil {
					t.Fatalf("the log is %s, want the song of %d Hz ended, as number %d", after, hz, i)
				}
				if i > 0 && (*song.Duration < songSeconds-0.15 || *song.Duration > songSeconds+0.15) {
					t.Errorf("the log says that the song of %d Hz lasted %.3f seconds, want about %d", hz, *song.Duration, songSeconds)
				}
				// The decoder's delay is left out at each end.
				const margin = 0.12
				from, to := max(song.Position-start, 0)+margin, song.Position-start+*song.Duration-margin
				a, b := int(from*rate)*2, min(int(to*rate)*2, len(pcm))
				if b-a < rate {
					t.Fatalf("the recording holds %d bytes of audio, want the song of %d Hz from %.3f to %.3f seconds", len(pcm), hz, from, to)
				}
				if got := toneOf(pcm[a:b], rate); got < float64(hz)-5 || got > float64(hz)+5 {
					t.Errorf("from %.3f to %.3f seconds, the recording holds a tone of %.0f Hz, want %d", from, to, got, hz)
				}
			}
		})
	}
}

// songTitle sets the song of the mount at base.
func songTitle(t *testing.T, base, song string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, base+"/metadata", strings.NewReader(url.Values{"song": {song}}.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth("source", password)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() //nolint:errcheck // Only the status counts.
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("setting the song answered %s", resp.Status)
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

// TestLiquidsoapOgg plays two tagged tracks through Liquidsoap as Ogg
// Opus, with its own Opus encoder and with its ffmpeg encoder. Both
// start a new link of the chained stream for each track, with the
// track's tags in its comment header, and Skywave sets the mount's title
// from them.
func TestLiquidsoapOgg(t *testing.T) {
	liquidsoap := need(t, "liquidsoap")
	ffmpeg := need(t, "ffmpeg")
	ffprobe := need(t, "ffprobe")
	dir := tempDir(t)
	tracks := make([]string, 2)
	for i, title := range []string{"First Song", "Second Song"} {
		tracks[i] = filepath.Join(dir, fmt.Sprintf("track%d.mp3", i))
		gen := exec.CommandContext(context.Background(), ffmpeg, "-nostdin", "-loglevel", "error", //nolint:gosec // ffmpeg is found by need; the output is in the test's directory.
			"-f", "lavfi", "-i", fmt.Sprintf("sine=frequency=%d:duration=6", 440+i*110), "-c:a", "libmp3lame", "-b:a", "128k",
			"-metadata", "title="+title, "-metadata", "artist=Skywave Test", tracks[i])
		if out, err := gen.CombinedOutput(); err != nil {
			t.Fatalf("could not make a test track: %v\n%s", err, out)
		}
	}
	for _, tt := range []struct{ name, encoder string }{
		{"opus", "%ogg(%opus)"},
		// libopus encodes only at 48 kHz and below, not at Liquidsoap's 44.1.
		{"ffmpeg", `%ffmpeg(format="ogg", %audio(codec="libopus", samplerate=48000, b="128k"))`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := startServer(t)
			host, port, err := net.SplitHostPort(s.addr)
			if err != nil {
				t.Fatal(err)
			}
			path := "/ls" + tt.name
			script := fmt.Sprintf("output.icecast(%s, host=%q, port=%s, password=%q, mount=%q, mksafe(sequence([once(single(%q)), single(%q)])))",
				tt.encoder, host, port, password, path, tracks[0], tracks[1])
			startSource(t, liquidsoap, script)
			// From the start, across the change of track six seconds in.
			file := record(t, s, path, 12*time.Second)
			// Record what this Liquidsoap version sends, without assuming it.
			for line := range strings.Lines(s.logs.String()) {
				if strings.Contains(line, "mount="+path) {
					t.Logf("server: %s", strings.TrimSpace(line))
				}
			}
			if line := sourceLine(t, s, path); !strings.Contains(line, "format=ogg") {
				t.Fatalf("Liquidsoap's Ogg stream was not framed: %s", line)
			}
			links := oggLinks(t, file)
			t.Logf("the recording holds %d links", links)
			t.Cleanup(func() {
				if t.Failed() {
					for _, line := range oggPages(t, file) {
						t.Logf("recording: %s", line)
					}
				}
			})
			oggChain(t, file)
			chainDecodes(t, file)
			if links < 2 {
				t.Errorf("the stream has %d links, want a new one for the second track", links)
			}
			for _, title := range []string{"First Song", "Second Song"} {
				want := `title="Skywave Test - ` + title + `"`
				if !strings.Contains(s.logs.String(), "The source's stream set the mount's title. mount="+path) || !strings.Contains(s.logs.String(), want) {
					t.Errorf("the stream did not set the title %s", want)
				}
			}
			if got := icyTitle(t, s, path); got != "Skywave Test - Second Song" {
				t.Errorf("a listener asking for ICY metadata got the title %q, want the second track's", got)
			}
			t.Logf("ffprobe reads the ICY title %q", ffprobeTitle(t, ffprobe, s, path))
			late := record(t, s, path, 3*time.Second)
			oggJoin(t, late, "OpusHead", 1)
			oggChain(t, late, 1)
			chainDecodes(t, late)
		})
	}
}
