// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package hls

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/eventually"
	"github.com/xogium/skywave/internal/hls/hlstest"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/observe/observetest"
)

// rewinding keeps a minute of rewind on disk, with segments of 43 AAC
// frames, just under a second.
var rewinding = Settings{Enabled: true, Segment: time.Second, Window: 3, Rewind: time.Minute, OnDisk: true}

// openCache returns a Cache below a new directory, the directory, and
// what it logs.
func openCache(t *testing.T) (*Cache, string, *observetest.Logs) {
	t.Helper()
	dir, logs := filepath.Join(t.TempDir(), "cache"), &observetest.Logs{}
	c := NewCache()
	if err := c.Open(dir, observe.NewLogger(logs, observe.Options{Level: slog.LevelDebug})); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := c.Close(); err != nil {
			t.Error(err)
		}
	})
	return c, dir, logs
}

// idle waits until c has carried out its tasks.
func idle(t *testing.T, c *Cache) {
	t.Helper()
	// A segment written after all others, in a directory of its own
	// that is then removed.
	f := &cacheFiles{cache: c, path: "/idle"}
	f.put(1, []byte("x"))
	f.close()
	eventually.True(t, 10*time.Second, "the cache to finish its work", func() bool {
		_, err := c.root.Stat(f.dir)
		return f.pending.Load() == 0 && errors.Is(err, fs.ErrNotExist)
	})
}

// feedSegments writes n whole segments of AAC, waiting after each for
// the Cache when there is one.
func feedSegments(t *testing.T, s *Segmenter, c *Cache, n int) {
	t.Helper()
	for range n {
		feed(s, aacFrames(43), 43, 44100, 1024)
		if c != nil {
			idle(t, c)
		}
	}
}

// content returns seg's bytes, from memory or disk.
func content(t *testing.T, seg *Segment) []byte {
	t.Helper()
	if seg.Data != nil {
		return seg.Data
	}
	f, err := seg.Open()
	if err != nil {
		t.Fatalf("segment %d: %v", seg.Seq, err)
	}
	defer f.Close() //nolint:errcheck // It was only read.
	data, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// segmentFiles returns how many segment files dir holds.
func segmentFiles(t *testing.T, dir string) int {
	t.Helper()
	m, err := filepath.Glob(filepath.Join(dir, cacheSubdir, "*", "*"))
	if err != nil {
		t.Fatal(err)
	}
	return len(m)
}

// TestRewind checks a Segmenter that keeps its rewind on disk against
// one that keeps the same in memory: both must list and hold the same
// segments, and only the window and a little more may stay in memory.
func TestRewind(t *testing.T) {
	c, dir, _ := openCache(t)
	disk := NewSegmenter(rewinding, 100)
	disk.SetCache(c, "/live")
	inMemory := rewinding
	inMemory.OnDisk = false
	mem := NewSegmenter(inMemory, 100)
	for _, s := range []*Segmenter{disk, mem} {
		s.now = stepClock(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), time.Second)
		s.Start("audio/aac")
	}
	for range 200 {
		feedSegments(t, disk, c, 1)
		feedSegments(t, mem, nil, 1)
	}
	a, b := disk.Snapshot(), mem.Snapshot()
	ra, rb := a.Rewind(), b.Rewind()
	if !bytes.Equal(ra.AppendMedia(nil, segURI), rb.AppendMedia(nil, segURI)) || !bytes.Equal(a.AppendMedia(nil, segURI), b.AppendMedia(nil, segURI)) {
		t.Fatal("the playlists of a rewind on disk and in memory differ")
	}
	// Three segments of 0.998 s last less than three target durations.
	if len(a.Listed()) != 4 {
		t.Errorf("the normal playlist lists %d segments, want 4", len(a.Listed()))
	}
	// 43 frames last 0.998 s, so 61 segments are needed for a minute.
	if len(ra.Listed()) != 61 || ra.Bandwidth() != rb.Bandwidth() {
		t.Errorf("the rewind lists %d segments, want 61", len(ra.Listed()))
	}
	held := 0
	for i, seg := range a.Segments {
		if !bytes.Equal(content(t, seg), b.Segments[i].Data) || seg.Size != len(b.Segments[i].Data) {
			t.Fatalf("segment %d differs between disk and memory", seg.Seq)
		}
		if seg.Data != nil {
			held++
		}
	}
	// The newest segment is evicted one cut later than it could be.
	if held < 5 || held > 6 {
		t.Errorf("%d segments are in memory, want the 4 listed and one or two more", held)
	}
	// A segment stays for as long as the playlist that last listed it.
	if n := len(a.Segments); n != len(b.Segments) || n < 121 || n > 124 || segmentFiles(t, dir) != n {
		t.Errorf("%d segments are kept and %d files, want about two minutes of them", n, segmentFiles(t, dir))
	}
	if a.Retention != 121*time.Second {
		t.Errorf("Retention = %s, want 2m1s", a.Retention)
	}
	memory, onDisk := a.Bytes()
	if memory != int64(held*a.Segments[0].Size) || onDisk != int64(len(a.Segments)*a.Segments[0].Size) {
		t.Errorf("Bytes() = %d and %d", memory, onDisk)
	}

	old := a.Segments[0]
	feedSegments(t, disk, c, 1)
	idle(t, c)
	if _, err := old.Open(); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("opening a segment that is no longer kept: %v", err)
	}
	// Turning the rewind off leaves what a mount without one keeps.
	off := rewinding
	off.Rewind = 0
	disk.SetSettings(off)
	idle(t, c)
	if s := disk.Snapshot(); s.Rewind() != nil || len(s.Segments) != 9 || segmentFiles(t, dir) != 9 {
		t.Errorf("without a rewind, %d segments and %d files are kept, want 9", len(s.Segments), segmentFiles(t, dir))
	}
	disk.Close()
	idle(t, c)
	if n := segmentFiles(t, dir); n != 0 || len(disk.Snapshot().Segments) != 0 {
		t.Errorf("after Close, %d files are left", n)
	}
	disk.SetSettings(rewinding)
	disk.Start("audio/aac")
	feedSegments(t, disk, nil, 3)
	disk.End()
	if len(disk.Snapshot().Segments) != 0 {
		t.Error("a closed Segmenter cut a segment")
	}
}

// TestLongerPlaylistNeverGoesBack checks that a longer window or rewind
// lists no segment again that had left the playlist, and that the
// playlist grows to its new length.
func TestLongerPlaylistNeverGoesBack(t *testing.T) {
	set := Settings{Enabled: true, Segment: time.Second, Window: 4, Rewind: 8 * time.Second}
	s := NewSegmenter(set, 100)
	s.Start("audio/aac")
	feedSegments(t, s, nil, 40)
	firsts := func() [2]uint64 {
		snap := s.Snapshot()
		return [2]uint64{snap.Listed()[0].Seq, snap.Rewind().Listed()[0].Seq}
	}
	before := firsts()
	set.Window, set.Rewind = 8, 20*time.Second
	s.SetSettings(set)
	if got := firsts(); got != before {
		t.Errorf("after the reload the playlists start at %d, want %d as before", got, before)
	}
	for range 30 {
		feedSegments(t, s, nil, 1)
		now := firsts()
		if now[0] < before[0] || now[1] < before[1] {
			t.Fatalf("the playlists went back from %d to %d", before, now)
		}
		before = now
	}
	snap := s.Snapshot()
	if n, r := len(snap.Listed()), len(snap.Rewind().Listed()); n != 8 || r < 20 {
		t.Errorf("the playlists grew to %d and %d segments, want 8 and at least 20", n, r)
	}
}

// TestRewindMovesToDisk checks that segments cut before a reload put the
// rewind on disk leave memory too, without any of them being lost,
// whether the rewind was kept in memory before or off.
func TestRewindMovesToDisk(t *testing.T) {
	inMemory, off := rewinding, rewinding
	inMemory.OnDisk, off.Rewind = false, 0
	for name, before := range map[string]Settings{"from memory": inMemory, "from off": off} {
		t.Run(name, func(t *testing.T) {
			c, dir, logs := openCache(t)
			s := NewSegmenter(before, 100)
			s.SetCache(c, "/live")
			s.Start("audio/aac")
			feedSegments(t, s, c, 130)
			old := s.Snapshot().Segments
			if n := segmentFiles(t, dir); n != 0 {
				t.Fatalf("%d segments are on disk before the rewind is", n)
			}
			s.SetSettings(rewinding)
			if n := s.files.pending.Load(); n > maxPending/2 {
				t.Errorf("%d segments wait to be written at once, want at most %d", n, maxPending/2)
			}
			idle(t, c)
			// 16 segments move with each one cut.
			feedSegments(t, s, c, 12)
			snap := s.Snapshot()
			held := 0
			for _, seg := range snap.Segments {
				if seg.Data != nil {
					held++
				}
				if i := seg.Seq - old[0].Seq; i < uint64(len(old)) && !bytes.Equal(content(t, seg), old[i].Data) {
					t.Errorf("segment %d changed when it moved to disk", seg.Seq)
				}
			}
			if held > 5 {
				t.Errorf("%d of %d segments are still in memory, want at most 5", held, len(snap.Segments))
			}
			if first, want := snap.Segments[0].Seq, max(old[0].Seq, snap.Next-123); first > want+1 {
				t.Errorf("the oldest segment is %d, want about %d: the move lost some", first, want)
			}
			if n := segmentFiles(t, dir); n != len(snap.Segments) {
				t.Errorf("%d files are kept for %d segments", n, len(snap.Segments))
			}
			if strings.Contains(logs.String(), "WARN") {
				t.Errorf("the move was logged as trouble:\n%s", logs)
			}
		})
	}
}

// TestRewindDelta checks that a delta update and the playlist loaded
// before it give the whole playlist, for packed audio and fMP4, with
// and without low latency.
func TestRewindDelta(t *testing.T) {
	skip := regexp.MustCompile(`(?m)^#EXT-X-SKIP:SKIPPED-SEGMENTS=(\d+)\n`)
	for _, part := range []time.Duration{0, 500 * time.Millisecond} {
		set := rewinding
		set.OnDisk, set.Part = false, part
		packed, opus := NewSegmenter(set, 0), NewSegmenter(set, 0)
		packed.Start("audio/aac")
		feed(packed, aacFrames(43*40+25), 1, 44100, 1024)
		opus.Start("audio/ogg")
		oggOpus(opus, 1, 2, 312, 50*25)
		opus.Boundary()
		oggOpus(opus, 2, 2, 312, 50*15+30)
		for name, s := range map[string]*Segmenter{"aac": packed, "opus": opus} {
			name = fmt.Sprintf("%s with parts of %s", name, part)
			snap := s.Snapshot().Rewind()
			full := string(snap.AppendLowLatency(nil, segURI, partURI, false))
			delta := string(snap.AppendLowLatency(nil, segURI, partURI, true))
			m := hlstest.CheckMedia(t, []byte(full))
			if m.CanSkipUntil != 6 || m.CanBlock != (part > 0) {
				t.Errorf("%s: CAN-SKIP-UNTIL is %v and CAN-BLOCK-RELOAD %t", name, m.CanSkipUntil, m.CanBlock)
			}
			match := skip.FindStringSubmatchIndex(delta)
			if match == nil || !strings.Contains(delta, "\n#EXT-X-VERSION:9\n") || len(delta) > len(full)/2 {
				t.Fatalf("%s: the delta update is\n%s", name, delta)
			}
			n, err := strconv.Atoi(delta[match[2]:match[3]])
			if err != nil {
				t.Fatal(err)
			}
			// Put back the first n segments, without the repeated
			// initialization segment.
			head, rest := delta[:match[0]], delta[match[1]:]
			if cut, ok := strings.CutPrefix(rest, "#EXT-X-MAP:"); ok {
				_, rest, _ = strings.Cut(cut, "\n")
			}
			at := len(head)
			body := full[at:]
			end := 0
			for range n {
				i := strings.Index(body[end:], "#EXTINF:")
				end += i
				for range 2 { // The EXTINF line and the URI.
					end += strings.IndexByte(body[end:], '\n') + 1
				}
			}
			version := regexp.MustCompile(`#EXT-X-VERSION:\d`)
			whole := version.ReplaceAllString(head+body[:end]+rest, "")
			if want := version.ReplaceAllString(full, ""); whole != want {
				t.Errorf("%s: the playlist put together from the delta update is\n%s\nwant\n%s", name, whole, want)
			}
			// More than the boundary of whole segments must follow what
			// is skipped, and no more than that needs to: AVPlayer
			// refuses an update that counts the parts after them.
			var after float64
			for _, seg := range m.Segments[n:] {
				after += seg.Duration
			}
			if part > 0 && len(snap.Current) == 0 {
				t.Fatalf("%s: no part follows the last whole segment, so the test does not show that parts are left out of the count", name)
			}
			if after <= 6 || after-m.Segments[n].Duration > 6.001 {
				t.Errorf("%s: the delta update lists %.3f s of whole segments, want just over 6", name, after)
			}
			if normal := string(s.Snapshot().AppendLowLatency(nil, segURI, partURI, true)); strings.Contains(normal, "SKIP") {
				t.Errorf("%s: the normal playlist offers delta updates", name)
			}
		}
	}
	short := NewSegmenter(rewinding, 0)
	short.Start("audio/aac")
	feed(short, aacFrames(43*5+1), 1, 44100, 1024)
	if got := string(short.Snapshot().Rewind().AppendLowLatency(nil, segURI, partURI, true)); skip.MatchString(got) {
		t.Errorf("a playlist shorter than the skip boundary skips segments:\n%s", got)
	}
}

// TestCacheFailure checks that a disk that cannot be written shortens
// the rewind, with one warning, and that it grows back afterwards.
func TestCacheFailure(t *testing.T) {
	c, dir, logs := openCache(t)
	s := NewSegmenter(rewinding, 0)
	s.SetCache(c, "/live")
	s.Start("audio/aac")
	feedSegments(t, s, c, 30)
	// A file in the place of the mount's directory makes every write
	// fail, whoever runs the test.
	mountDir := filepath.Join(dir, cacheSubdir, s.files.dir)
	if err := os.Rename(mountDir, mountDir+".away"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mountDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	feedSegments(t, s, c, 20)
	snap := s.Snapshot()
	if n := len(snap.Segments); n != 9 {
		t.Errorf("with a failing disk, %d segments are kept, want the 9 of a mount without a rewind", n)
	}
	for _, seg := range snap.Segments {
		if seg.Data == nil {
			t.Errorf("segment %d, which could not be written, is not in memory", seg.Seq)
		}
	}
	if n := strings.Count(logs.String(), "SW-HLS-CACHE-FAILED"); n != 1 {
		t.Errorf("the failure was logged %d times, want once:\n%s", n, logs)
	}
	if err := os.Remove(mountDir); err != nil {
		t.Fatal(err)
	}
	feedSegments(t, s, c, 20)
	snap = s.Snapshot()
	if n := len(snap.Segments); n < 19 || n > 21 {
		t.Errorf("after the disk works again, %d segments are kept, want about 20", n)
	}
	for _, seg := range snap.Segments {
		content(t, seg)
	}
	if !strings.Contains(logs.String(), "are kept on disk again") {
		t.Errorf("the recovery was not logged:\n%s", logs)
	}

	// Someone cuts a file short.
	name := filepath.Join(mountDir, strconv.FormatUint(snap.Segments[2].Seq, 10))
	if err := os.Truncate(name, 10); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := snap.Segments[2].Open(); err == nil {
			t.Error("a file that was cut short was opened")
		}
	}
	if n := strings.Count(logs.String(), "SW-HLS-CACHE-READ-FAILED"); n != 1 {
		t.Errorf("the read failure was logged %d times, want once:\n%s", n, logs)
	}
}

// TestCacheSlowDisk checks that segments wait in memory, up to a limit,
// while the disk does not finish, and that nothing is lost below it.
func TestCacheSlowDisk(t *testing.T) {
	logs := &observetest.Logs{}
	// A Cache whose goroutine does not run is a disk that hangs.
	c := NewCache()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c.dir, c.root, c.log = "x", root, observe.NewLogger(logs, observe.Options{Level: slog.LevelDebug})
	c.wake, c.quit, c.done = make(chan struct{}, 1), make(chan struct{}), make(chan struct{})
	c.unlock = func() error { return nil }
	s := NewSegmenter(rewinding, 0)
	s.SetCache(c, "/live")
	s.Start("audio/aac")
	feedSegments(t, s, nil, maxPending)
	if n := len(s.Snapshot().Segments); n != maxPending-1 || strings.Contains(logs.String(), "SW-HLS-CACHE-FAILED") {
		t.Errorf("%d segments are kept while they wait to be written, want %d:\n%s", n, maxPending-1, logs)
	}
	feedSegments(t, s, nil, 100)
	if n := len(s.Snapshot().Segments); n != 9 {
		t.Errorf("%d segments are kept with a disk that hangs, want 9", n)
	}
	// It is logged apart from the stream, whose locks are held.
	eventually.True(t, 5*time.Second, "the slow disk to be logged", func() bool {
		return strings.Contains(logs.String(), "SW-HLS-CACHE-FAILED")
	})
	if n := strings.Count(logs.String(), "SW-HLS-CACHE-FAILED"); n != 1 {
		t.Errorf("the slow disk was logged %d times, want once:\n%s", n, logs)
	}
	if n := len(c.ops); n > 2*maxPending {
		t.Errorf("%d tasks wait for a disk that hangs", n)
	}
	// Then it goes on.
	go c.run(root, c.wake, c.quit, c.done)
	eventually.True(t, 10*time.Second, "the waiting segments to be written", func() bool { return s.files.pending.Load() == 0 })
	feedSegments(t, s, c, 20)
	snap := s.Snapshot()
	if n := len(snap.Segments); n < 18 {
		t.Errorf("%d segments are kept once the disk works, want about 20", n)
	}
	for _, seg := range snap.Segments {
		content(t, seg)
	}
	if err := c.Close(); err != nil {
		t.Error(err)
	}
}

func TestCacheOpen(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	base := t.TempDir()
	dir := filepath.Join(base, "a", "b")
	if err := CheckCache(dir); err != nil {
		t.Errorf("CheckCache of a directory that Open would make: %v", err)
	}
	// What a server that crashed left, and what is not Skywave's.
	left, other := filepath.Join(dir, cacheSubdir, "1", "100"), filepath.Join(dir, "other")
	for _, name := range []string{left, other} {
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	a, b := NewCache(), NewCache()
	if err := a.Open(dir, log); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(left); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a segment left by an earlier server is still there: %v", err)
	}
	if err := b.Open(dir, log); err == nil || !strings.Contains(err.Error(), "is used by another running server") {
		t.Errorf("a second server opened the same cache directory: %v", err)
	}
	if err := a.Open(filepath.Join(base, "c"), log); err != nil || a.Dir() != dir {
		t.Errorf("opening an open cache: %v, directory %s", err, a.Dir())
	}
	if info, err := os.Stat(filepath.Join(dir, cacheSubdir)); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
		t.Errorf("the directory of segments: %v, %v", info, err)
	}
	f := &cacheFiles{cache: a, path: "/live"}
	file := f.put(7, []byte("data"))
	idle(t, a)
	if info, err := os.Stat(filepath.Join(dir, cacheSubdir, file.name)); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("a segment's file: %v, %v", info, err)
	}
	for range 2 {
		if err := a.Close(); err != nil {
			t.Error(err)
		}
	}
	if _, err := file.open(); !errors.Is(err, errCacheClosed) {
		t.Errorf("opening a segment of a closed cache: %v", err)
	}
	if f.put(8, []byte("data")).state.Load() != fileLost {
		t.Error("a closed cache kept a segment")
	}
	if _, err := os.Stat(filepath.Join(dir, cacheSubdir)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Close left the directory of segments: %v", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("a file that is not Skywave's was removed: %v", err)
	}
	if err := b.Open(dir, log); err != nil {
		t.Errorf("the directory cannot be used after the first server closed it: %v", err)
	}
	if err := b.Close(); err != nil {
		t.Error(err)
	}
	// A file in the directory's place.
	if err := CheckCache(other); err == nil || !strings.Contains(err.Error(), "is not a directory") {
		t.Errorf("CheckCache of a file: %v", err)
	}
	if err := b.Open(other, log); err == nil || b.Dir() != "" {
		t.Errorf("a file was opened as a cache directory: %v", err)
	}
}

// blockingWriter is a log sink that hangs until release is closed.
type blockingWriter struct{ release chan struct{} }

func (w blockingWriter) Write(p []byte) (int, error) {
	<-w.release
	return len(p), nil
}

// TestCacheSlowLogLeavesStream checks that a log sink that hangs as the
// disk does never holds up the stream, whose locks are held when the
// queue of segments to write is found full.
func TestCacheSlowLogLeavesStream(t *testing.T) {
	sink := blockingWriter{release: make(chan struct{})}
	defer close(sink.release)
	c := NewCache()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }() // Windows does not remove an open directory.
	// A Cache whose goroutine does not run is a disk that hangs.
	c.dir, c.root, c.log = "x", root, slog.New(slog.NewTextHandler(sink, nil))
	c.wake, c.quit, c.done = make(chan struct{}, 1), make(chan struct{}), make(chan struct{})
	c.unlock = func() error { return nil }
	s := NewSegmenter(rewinding, 0)
	s.SetCache(c, "/live")
	s.Start("audio/aac")
	fed := make(chan struct{})
	go func() {
		defer close(fed)
		feedSegments(t, s, nil, maxPending+20)
	}()
	select {
	case <-fed:
	case <-time.After(10 * time.Second):
		t.Fatal("the stream waited for a log sink that hangs")
	}
}

// TestCacheOpenLeavesLinksAlone checks that a link left where the
// directory of segments goes is removed, never followed, and that the
// segments then go below the cache directory.
func TestCacheOpenLeavesLinksAlone(t *testing.T) {
	dir, elsewhere := t.TempDir(), t.TempDir()
	kept := filepath.Join(elsewhere, "kept")
	if err := os.WriteFile(kept, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(dir, cacheSubdir)); err != nil {
		t.Fatal(err)
	}
	c := NewCache()
	if err := c.Open(dir, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := c.Close(); err != nil {
			t.Error(err)
		}
	}()
	if _, err := os.Stat(kept); err != nil {
		t.Errorf("a file the link led to is gone: %v", err)
	}
	info, err := os.Lstat(filepath.Join(dir, cacheSubdir))
	if err != nil || !info.IsDir() {
		t.Errorf("the directory of segments is %v, %v, want a directory", info, err)
	}
}
