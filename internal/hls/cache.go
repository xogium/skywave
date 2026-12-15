// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package hls

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xogium/skywave/internal/filelock"
	"github.com/xogium/skywave/internal/observe"
)

const (
	// cacheSubdir is the directory in the cache directory that holds
	// the segments. A Cache empties it, so nothing else may use it.
	cacheSubdir = "skywave-hls"
	// cacheLock is the file in the cache directory that a server locks
	// while it uses the directory.
	cacheLock = ".skywave-hls.lock"
	// maxPending is how many segments of one mount may wait to be
	// written; with a disk slower than that, further ones are not kept.
	maxPending = 32
	// cacheCloseWait is how long Close waits for a write under way.
	cacheCloseWait = 5 * time.Second
)

// errCacheClosed is returned for a segment's file once the Cache that
// holds it is closed.
var errCacheClosed = errors.New("the cache of HLS segments is closed")

// Cache keeps HLS segments in files, for the mounts whose rewind is kept
// on disk. One goroutine writes and removes them all, so that neither
// ever delays a stream. The files do not outlive the Cache.
type Cache struct {
	// opening is held while Open or Close runs.
	opening sync.Mutex

	// mu guards the fields below. It is never held during file I/O.
	mu     sync.Mutex
	dir    string
	root   *os.Root // Nil until Open and after Close.
	log    *slog.Logger
	unlock func() error
	ops    []cacheOp
	mounts uint64 // Numbers the mounts' directories.

	wake chan struct{} // Holds one token while ops may hold work.
	quit chan struct{}
	done chan struct{}
}

// cacheOp is one task of a Cache's goroutine: write data to file, or,
// without data, remove file, or, without file, remove the directory of
// files.
type cacheOp struct {
	files *cacheFiles
	file  *cacheFile
	data  []byte
}

// NewCache returns a Cache that keeps nothing until it is opened.
func NewCache() *Cache { return &Cache{} }

// CheckCache returns the error that would keep Open from using dir, as
// far as can be told without making or changing anything.
func CheckCache(dir string) error {
	info, err := os.Stat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil // Open makes it.
	case err != nil:
		return fmt.Errorf("the cache directory cannot be used: %w", err)
	case !info.IsDir():
		return fmt.Errorf("the cache directory %s is not a directory", dir)
	}
	return nil
}

// Open makes c keep its files below dir, which it makes if it does not
// exist, and removes those a server that did not stop cleanly left. An
// open Cache stays as it is. It fails when the directory cannot be
// used or another server uses it.
func (c *Cache) Open(dir string, log *slog.Logger) (err error) {
	c.opening.Lock()
	defer c.opening.Unlock()
	if c.Dir() != "" {
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("the cache directory %s could not be made: %w", dir, err)
	}
	unlock, held, err := filelock.Try(filepath.Join(dir, cacheLock))
	if err != nil {
		return fmt.Errorf("the cache directory %s cannot be used: %w", dir, err)
	}
	if held {
		return fmt.Errorf("the cache directory %s is used by another running server", dir)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, unlock())
		}
	}()
	// The directory of segments is removed, made and opened through a
	// Root on dir, which follows no link out of it, so that someone who
	// may write in dir cannot swap in a link between those steps and
	// have the server, which may run as root, write elsewhere.
	parent, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("the cache directory %s cannot be used: %w", dir, err)
	}
	defer func() { _ = parent.Close() }() // Only opened; a close error changes nothing.
	sub := filepath.Join(dir, cacheSubdir)
	if err := parent.RemoveAll(cacheSubdir); err != nil {
		return fmt.Errorf("the old HLS segments in %s could not be removed: %w", sub, err)
	}
	if err := parent.Mkdir(cacheSubdir, 0o700); err != nil {
		return fmt.Errorf("the directory %s for HLS segments could not be made: %w", sub, err)
	}
	root, err := parent.OpenRoot(cacheSubdir)
	if err != nil {
		return fmt.Errorf("the directory %s for HLS segments cannot be used: %w", sub, err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dir, c.root, c.unlock, c.log = dir, root, unlock, log
	c.wake, c.quit, c.done = make(chan struct{}, 1), make(chan struct{}), make(chan struct{})
	go c.run(root, c.wake, c.quit, c.done)
	return nil
}

// Dir returns the directory c was opened with, or "" while it is not
// open.
func (c *Cache) Dir() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.dir
}

// Close removes the files c keeps and lets another server use the
// directory. A write that a disk does not finish within a few seconds
// is abandoned, and the files then stay until the next server removes
// them.
func (c *Cache) Close() error {
	c.opening.Lock()
	defer c.opening.Unlock()
	c.mu.Lock()
	root, dir, unlock, quit, done := c.root, c.dir, c.unlock, c.quit, c.done
	c.root, c.dir, c.ops = nil, "", nil
	c.mu.Unlock()
	if root == nil {
		return nil
	}
	close(quit)
	timer := time.NewTimer(cacheCloseWait)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		return fmt.Errorf("the disk did not finish writing an HLS segment in %s within %s", dir, cacheCloseWait)
	}
	return errors.Join(root.Close(), os.RemoveAll(filepath.Join(dir, cacheSubdir)), unlock())
}

// add gives the Cache's goroutine op, and reports false when c is not
// open.
func (c *Cache) add(op cacheOp) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.root == nil {
		return false
	}
	c.ops = append(c.ops, op)
	select {
	case c.wake <- struct{}{}:
	default:
	}
	return true
}

// take returns the oldest task, or false when there is none.
func (c *Cache) take() (cacheOp, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.ops) == 0 {
		return cacheOp{}, false
	}
	op := c.ops[0]
	c.ops[0] = cacheOp{} // Lets its data go.
	if c.ops = c.ops[1:]; len(c.ops) == 0 {
		c.ops = nil
	}
	return op, true
}

// run carries out the tasks in order until quit is closed.
func (c *Cache) run(root *os.Root, wake, quit <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	for {
		select {
		case <-quit:
			return
		case <-wake:
		}
		for {
			select {
			case <-quit:
				return
			default:
			}
			op, ok := c.take()
			if !ok {
				break
			}
			switch {
			case op.file == nil:
				// What cannot be removed is removed at the next start.
				_ = root.RemoveAll(op.files.dir)
			case op.data == nil:
				_ = root.Remove(op.file.name)
			default:
				op.files.written(op.file, writeFile(root, op.files.dir, op.file.name, op.data))
			}
		}
	}
}

// writeFile writes data to a new file name in the directory dir of root,
// leaving no file behind when it fails.
func writeFile(root *os.Root, dir, name string, data []byte) error {
	// Made each time, so that a directory someone removed comes back.
	if err := root.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err != nil {
		_ = root.Remove(name) // The write's error is what matters.
	}
	return err
}

// cacheFiles is one mount's directory in a Cache. It takes part in no
// file I/O itself, so it may be used with a Segmenter's lock held.
type cacheFiles struct {
	cache *Cache
	// path is the mount's, for the log.
	path string
	// dir is the directory's name, set when the first file is made.
	dir     string
	pending atomic.Int32
	// failing is set while segments cannot be kept, so that each
	// trouble is logged once.
	failing atomic.Bool
	// readFailed is the Unix time of the last logged read failure.
	readFailed atomic.Int64
}

// The states of a cacheFile.
const (
	fileWaiting = iota // Not written yet.
	fileKept
	fileLost // It could not be written.
)

// cacheFile is the file of one segment.
type cacheFile struct {
	files *cacheFiles
	name  string
	size  int64
	state atomic.Int32
}

// put starts writing data as the segment numbered seq and returns its
// file, which is lost at once when too many segments wait already.
func (f *cacheFiles) put(seq uint64, data []byte) *cacheFile {
	if f.dir == "" {
		f.cache.mu.Lock()
		f.cache.mounts++
		f.dir = strconv.FormatUint(f.cache.mounts, 10)
		f.cache.mu.Unlock()
	}
	file := &cacheFile{files: f, name: f.dir + "/" + strconv.FormatUint(seq, 10), size: int64(len(data))}
	if f.pending.Load() >= maxPending {
		file.state.Store(fileLost)
		if !f.failing.Swap(true) {
			// The Segmenter's lock, and the Output's above it, are held
			// here, and logging must not hold up the stream when the
			// log's own disk is as slow. The goroutine ends once the
			// line is written; failing lets one start per trouble.
			go f.warn(fmt.Errorf("%d segments already wait to be written, because the disk is too slow", maxPending))
		}
		return file
	}
	f.pending.Add(1)
	if !f.cache.add(cacheOp{files: f, file: file, data: data}) {
		f.pending.Add(-1)
		file.state.Store(fileLost)
	}
	return file
}

// written records the outcome of writing file.
func (f *cacheFiles) written(file *cacheFile, err error) {
	f.pending.Add(-1)
	if err != nil {
		file.state.Store(fileLost)
		f.report(err)
		return
	}
	file.state.Store(fileKept)
	if f.pending.Load() < maxPending/2 && f.failing.Swap(false) {
		f.logger().Info("HLS segments are kept on disk again, so the mount's rewind grows back.", "mount", f.path)
	}
}

// report logs that a segment could not be kept, once per trouble.
func (f *cacheFiles) report(err error) {
	if f.failing.Swap(true) {
		return
	}
	f.warn(err)
}

// warn logs that a segment could not be kept on disk because of err.
func (f *cacheFiles) warn(err error) {
	f.logger().Warn("An HLS segment could not be kept on disk, so the mount's rewind reaches less far back; the stream itself goes on.",
		observe.ID("SW-HLS-CACHE-FAILED"), "mount", f.path, "error", err)
}

// logger returns the Cache's logger.
func (f *cacheFiles) logger() *slog.Logger {
	f.cache.mu.Lock()
	defer f.cache.mu.Unlock()
	if f.cache.log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return f.cache.log
}

// remove removes file, once it is written.
func (f *cacheFiles) remove(file *cacheFile) {
	if file.state.Load() != fileLost {
		f.cache.add(cacheOp{files: f, file: file})
	}
}

// close removes the mount's directory.
func (f *cacheFiles) close() {
	if f.dir != "" {
		f.cache.add(cacheOp{files: f})
	}
}

// open opens the file for reading.
func (file *cacheFile) open() (*os.File, error) {
	c := file.files.cache
	c.mu.Lock()
	root := c.root
	c.mu.Unlock()
	if root == nil {
		return nil, errCacheClosed
	}
	f, err := root.Open(file.name)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil && info.Size() != file.size {
		err = fmt.Errorf("the file %s holds %d bytes instead of %d", file.name, info.Size(), file.size)
	}
	if err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return f, nil
}

// readLogInterval is how often at most a mount's read failures are
// logged.
const readLogInterval = time.Minute

// Open returns the file of a segment whose Data is not in memory, which
// the caller closes. It fails with fs.ErrNotExist when the segment was
// removed because it is too old.
func (seg *Segment) Open() (*os.File, error) {
	if seg.file == nil {
		return nil, fs.ErrNotExist
	}
	f, err := seg.file.open()
	if err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, errCacheClosed) {
		files, now := seg.file.files, time.Now().Unix()
		if last := files.readFailed.Load(); now-last >= int64(readLogInterval/time.Second) && files.readFailed.CompareAndSwap(last, now) {
			files.logger().Warn("An HLS segment kept on disk could not be read, so a listener that went back to it did not get it.",
				observe.ID("SW-HLS-CACHE-READ-FAILED"), "mount", files.path, "segment", seg.Seq, "error", err)
		}
	}
	return f, err
}
