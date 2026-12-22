// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/eventually"
	"github.com/xogium/skywave/internal/observe/observetest"
	"github.com/xogium/skywave/internal/stream"
)

// TestHLSCache follows the directory of HLS segments through reloads
// that turn a mount's rewind on and remove the mount, and through a
// stop.
func TestHLSCache(t *testing.T) {
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr := fmt.Sprintf("%q", freeAddr(t))
	dir := filepath.Join(t.TempDir(), "cache")
	server := fmt.Sprintf("cache_dir = %q\n", dir)
	rewindIn := func(dir string) string {
		return fmt.Sprintf("cache_dir = %q\n", dir) + "\n[[mount]]\npath = \"/live\"\nhls_segment = \"1s\"\nhls_rewind = \"1h\"\n"
	}
	rewind := rewindIn(dir)
	s, path := reloadable(t, &logs, addr, server)
	_, done := start(ctx, t, s)
	exists := func(name string) bool {
		t.Helper()
		_, err := os.Stat(name)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
		return err == nil
	}
	if exists(dir) {
		t.Error("a server without a rewind made the cache directory")
	}

	// A directory that cannot be used keeps the old configuration.
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	writeTOML(t, path, addr, rewindIn(file))
	var rej *RejectedError
	if _, err := s.Reload(ctx); !errors.As(err, &rej) || !strings.Contains(err.Error(), file) {
		t.Errorf("a cache directory that is a file gave %v", err)
	}
	if s.mounts.Lookup("/live") != nil {
		t.Error("a rejected reload added the mount")
	}

	writeTOML(t, path, addr, rewind)
	if _, err := s.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	m := s.mounts.Lookup("/live")
	src, err := m.Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	frame := append([]byte{0xFF, 0xFB, 0x90, 0x00}, make([]byte, 413)...)
	files := func() int {
		names, err := filepath.Glob(filepath.Join(dir, "skywave-hls", "*", "*"))
		if err != nil {
			t.Fatal(err)
		}
		return len(names)
	}
	eventually.True(t, 10*time.Second, "segments on disk", func() bool {
		for range 39 {
			src.WriteMedia(frame, true, stream.Media{Samples: 1152, Rate: 44100})
		}
		return files() > 20
	})
	if st := m.Status(); st.HLSDiskBytes < 20*38*417 || st.HLSBytes <= 0 {
		t.Errorf("the mount's status has %d bytes of segments on disk and %d in memory", st.HLSDiskBytes, st.HLSBytes)
	}

	// Another directory applies at the next start.
	writeTOML(t, path, addr, rewindIn(dir+"2"))
	if _, err := s.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if exists(dir+"2") || !strings.Contains(logs.String(), "The new server.cache_dir applies when Skywave next starts") {
		t.Errorf("a changed cache_dir: the new directory exists %t, log:\n%s", exists(dir+"2"), &logs)
	}

	// Another server cannot use it meanwhile.
	var otherLogs observetest.Logs
	other, _ := reloadable(t, &otherLogs, fmt.Sprintf("%q", freeAddr(t)), rewind)
	if err := other.Run(ctx); err == nil || !strings.Contains(err.Error(), "is used by another running server") {
		t.Errorf("a second server with the same cache directory ran: %v", err)
	}

	// Removing the mount removes its files, also when its source kept it
	// for a while.
	writeTOML(t, path, addr, server)
	if _, err := s.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if files() == 0 {
		t.Error("a mount kept for its source lost its segments")
	}
	src.Close()
	eventually.True(t, 10*time.Second, "the removed mount's segments to be removed", func() bool { return files() == 0 })

	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(dir, "skywave-hls")) {
		t.Error("the directory of segments is left after a stop")
	}
}

// TestCheckCacheDir checks that skywave check reports a cache directory
// that cannot be used, and makes none.
func TestCheckCacheDir(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		dir, rewind string
		problems    int
	}{{file, "1h", 1}, {file, "0s", 0}, {filepath.Join(dir, "new"), "1h", 0}} {
		path := filepath.Join(dir, "skywave.toml")
		writeTOML(t, path, `"127.0.0.1:8000"`, fmt.Sprintf("cache_dir = %q\n[[mount]]\npath = \"/live\"\nhls_rewind = %q\n", tt.dir, tt.rewind))
		cfg, err := config.Load(path)
		if err != nil {
			t.Fatal(err)
		}
		if errs := CheckFiles(cfg); len(errs) != tt.problems {
			t.Errorf("cache_dir %s with hls_rewind %s gave %v", tt.dir, tt.rewind, errs)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "new")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the check made the cache directory: %v", err)
	}
}
