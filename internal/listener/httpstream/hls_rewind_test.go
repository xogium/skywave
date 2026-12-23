// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package httpstream

import (
	"bytes"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/eventually"
	"github.com/xogium/skywave/internal/hls/hlstest"
	"github.com/xogium/skywave/internal/stream"
)

// TestHLSRewind plays a mount's rewind playlist, whose older segments
// are on disk or in memory, next to its normal one.
func TestHLSRewind(t *testing.T) {
	for _, storage := range []string{config.StorageDisk, config.StorageMemory} {
		t.Run(storage, func(t *testing.T) {
			h := newHLSHarness(t, 100, func(mc *config.Mount) {
				mc.HLSRewind, mc.HLSRewindStorage = config.Duration(time.Minute), storage
			})
			src, err := h.mount.Attach("audio/aac", func(error) {})
			if err != nil {
				t.Fatal(err)
			}
			defer src.Close()
			write := func(segments int) {
				for i := range segments {
					for range 43 {
						src.WriteMedia(adts(byte(i)), true, stream.Media{Samples: 1024, Rate: 44100})
					}
				}
			}
			// unwritten returns how many segments wait to be written to disk.
			// The rewind gives up a segment when too many do, and loses all
			// before it.
			unwritten := func() int {
				snap := h.mount.HLS()
				if storage != config.StorageDisk || len(snap.Segments) == 0 {
					return 0
				}
				_, disk := snap.Bytes()
				return len(snap.Segments) - int(disk)/snap.Segments[0].Size
			}
			for range 40 {
				write(1)
				eventually.True(t, 10*time.Second, "segments to be written to disk", func() bool { return unwritten() < 16 })
			}
			if storage == config.StorageDisk {
				eventually.True(t, 10*time.Second, "old segments to leave memory", func() bool {
					if unwritten() == 0 {
						write(1)
					}
					memory, disk := h.mount.HLS().Bytes()
					return disk > 8*memory
				})
			}
			r := h.get(t, http.MethodGet, "/live/hls-rewind.m3u8")
			v := hlstest.CheckMultivariant(t, r.body)
			if r.status != http.StatusOK || !strings.HasPrefix(v.URI, "hls-rewind.m3u8?session=") {
				t.Fatalf("the rewind playlist answered %d %s", r.status, r.body)
			}
			r = h.get(t, http.MethodGet, "/live/"+v.URI)
			m := hlstest.CheckMedia(t, r.body)
			if r.status != http.StatusOK || len(m.Segments) < 39 || m.CanSkipUntil != 6 || !m.CanBlock {
				t.Fatalf("the rewind playlist answered %d and lists %d segments:\n%s", r.status, len(m.Segments), r.body)
			}
			snap := h.mount.HLS()
			onDisk := 0
			for _, s := range m.Segments {
				seg := h.get(t, http.MethodGet, "/live/"+s.URI)
				_, audio := hlstest.Timestamp(t, seg.body)
				if seg.status != http.StatusOK || len(audio) != 4300 || !bytes.Equal(audio[:100], audio[4200:]) {
					t.Fatalf("segment %s answered %d with %d bytes", s.URI, seg.status, len(seg.body))
				}
				if got := seg.header.Get("Content-Length"); got != strconv.Itoa(len(seg.body)) || seg.header.Get("Cache-Control") != "public, max-age=121" || seg.header.Get("Content-Type") != "audio/aac" {
					t.Errorf("segment %s has the headers %v", s.URI, seg.header)
				}
				if snap.Segment(s.Seq).Data == nil {
					onDisk++
				}
			}
			if (onDisk > 30) != (storage == config.StorageDisk) {
				t.Errorf("%d of %d segments were served from disk", onDisk, len(m.Segments))
			}
			// Only segments on disk count as files, until they were sent.
			var open, files atomic.Int64
			refuse := false
			h.handler.LimitFiles(func(client netip.Addr) func() {
				if !client.IsLoopback() {
					t.Errorf("a file was opened for %s", client)
				}
				if refuse {
					return nil
				}
				open.Add(1)
				files.Add(1)
				return func() { open.Add(-1) }
			})
			oldest := "/live/" + m.Segments[0].URI
			h.get(t, http.MethodGet, oldest)
			eventually.True(t, 5*time.Second, "the file to be closed", func() bool { return open.Load() == 0 })
			if disk := storage == config.StorageDisk; (files.Load() == 1) != disk {
				t.Errorf("%d files were opened for a segment", files.Load())
			} else if refuse = true; disk {
				if r := h.get(t, http.MethodGet, oldest); r.status != http.StatusServiceUnavailable || r.header.Get("Cache-Control") != "no-store" || r.header.Get("Retry-After") == "" {
					t.Errorf("a segment beyond the limit answered %d %v", r.status, r.header)
				}
			}
			refuse = false
			// A request that shows its session counts for its listener.
			_, query, _ := strings.Cut(v.URI, "?")
			before := h.mount.ListListeners()[0].Sent
			h.get(t, http.MethodGet, "/live/"+m.Segments[0].URI+"?"+query)
			eventually.True(t, 5*time.Second, "the segment to be counted", func() bool {
				return h.mount.ListListeners()[0].Sent-before == int64(snap.Segments[0].Size)
			})
			if head := h.get(t, http.MethodHead, "/live/"+m.Segments[0].URI); head.status != http.StatusOK || head.header.Get("Content-Length") != strconv.Itoa(snap.Segments[0].Size) {
				t.Errorf("HEAD for the oldest segment answered %d %v", head.status, head.header)
			}

			// A delta update, also as the answer to a blocking reload.
			next := h.mount.HLS().Next
			go func() {
				time.Sleep(50 * time.Millisecond)
				write(1)
			}()
			for _, query := range []string{"&_HLS_skip=YES", "&_HLS_skip=v2", "&_HLS_skip=YES&_HLS_msn=" + strconv.FormatUint(next, 10)} {
				r = h.get(t, http.MethodGet, "/live/"+v.URI+query)
				if r.status != http.StatusOK || !strings.Contains(string(r.body), "\n#EXT-X-SKIP:SKIPPED-SEGMENTS=") {
					t.Errorf("%s answered %d:\n%s", query, r.status, r.body)
				}
			}
			if !strings.Contains(string(r.body), "/"+strconv.FormatUint(next, 10)+".aac") {
				t.Errorf("the blocking reload lacks segment %d:\n%s", next, r.body)
			}

			// The same session loads the normal playlist, which is short.
			r = h.get(t, http.MethodGet, "/live/hls.m3u8?"+query+"&_HLS_skip=YES")
			if m := hlstest.CheckMedia(t, r.body); r.status != http.StatusOK || len(m.Segments) != 3 || m.CanSkipUntil != 0 {
				t.Errorf("the normal playlist answered %d:\n%s", r.status, r.body)
			}
			if n := h.mount.Listeners(); n != 1 {
				t.Errorf("%d listeners, want 1", n)
			}
			// An unknown session gets a new one, at the same address.
			r = h.get(t, http.MethodHead, "/live/hls-rewind.m3u8")
			if r.status != http.StatusOK {
				t.Errorf("HEAD answered %d", r.status)
			}
		})
	}
}

// TestHLSRewindUnavailable checks the answers of a mount that keeps no
// rewind, also to a session it let in.
func TestHLSRewindUnavailable(t *testing.T) {
	h := newHLSHarness(t, 100, func(*config.Mount) {})
	writeSegments(t, h.mount, 4)
	variant := h.open(t)
	_, query, _ := strings.Cut(variant, "?")
	for _, u := range []string{"/live/hls-rewind.m3u8", "/live/hls-rewind.m3u8?" + query} {
		if r := h.get(t, http.MethodGet, u); r.status != http.StatusNotFound || string(r.body) != noRewind {
			t.Errorf("%s answered %d %q", u, r.status, r.body)
		}
	}
	if n := h.mount.Listeners(); n != 1 {
		t.Errorf("%d listeners, want 1", n)
	}
}
