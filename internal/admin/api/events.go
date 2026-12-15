// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/netx"
)

// eventKeepalive is how often a metadata event stream with nothing new
// sends a comment, so that proxies and clients do not close it as idle.
// Tests shorten it.
var eventKeepalive = 15 * time.Second

// eventWriteTimeout is how long a client of a metadata event stream may
// take to accept one write before it is disconnected. Tests shorten it.
var eventWriteTimeout = 10 * time.Second

// wantsEvents reports whether r asks for Server-Sent Events: whether
// its Accept header lists text/event-stream.
func wantsEvents(r *http.Request) bool {
	for _, accept := range r.Header.Values("Accept") {
		for item := range strings.SplitSeq(accept, ",") {
			mediaType, _, err := mime.ParseMediaType(strings.TrimSpace(item))
			if err == nil && mediaType == "text/event-stream" {
				return true
			}
		}
	}
	return false
}

// event returns the Server-Sent Event for b: the JSON GET
// /{mount}/metadata answers with, compact, and its id, the 64-bit
// FNV-1a hash of that JSON, so that the same metadata has the same id
// across reconnections and restarts.
func event(b *meta.Block) (data []byte, id string, err error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(MountMetadata{Metadata: song(b), MetadataExt: extended(b)}); err != nil {
		return nil, "", fmt.Errorf("the metadata could not be encoded: %w", err)
	}
	data = bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	h := fnv.New64a()
	if _, err := h.Write(data); err != nil {
		return nil, "", fmt.Errorf("the metadata could not be hashed: %w", err)
	}
	return data, strconv.FormatUint(h.Sum64(), 10), nil
}

// serveMetadataEvents answers GET /{mount}/metadata with Accept:
// text/event-stream: a Server-Sent Events stream of the mount's
// metadata, one unnamed event each time it changes, starting with the
// current metadata unless the client's Last-Event-ID already names it.
// It ends when the client leaves or is too slow, when the mount is
// removed, or when Skywave shuts down.
func (s *Service) serveMetadataEvents(w http.ResponseWriter, r *http.Request, m *mount.Mount) {
	addr := netx.RemoteAddr(r.RemoteAddr)
	if !s.eventsPerAddress.Acquire(addr) {
		Error(w, http.StatusServiceUnavailable, "Your address already has as many metadata event streams open as server.max_listeners_per_address allows.")
		return
	}
	defer s.eventsPerAddress.Release(addr)
	if n := s.events.Add(1); n > int64(s.settings.Load().maxListeners) {
		s.events.Add(-1)
		Error(w, http.StatusServiceUnavailable, "The server already has as many metadata event streams open as server.max_listeners allows.")
		return
	}
	defer s.events.Add(-1)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache, no-store")
	h.Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	write := func(chunk []byte) bool {
		if err := rc.SetWriteDeadline(time.Now().Add(eventWriteTimeout)); err != nil {
			return false
		}
		if _, err := w.Write(chunk); err != nil {
			return false
		}
		if rc.Flush() != nil {
			return false
		}
		// The deadline bounds the write alone. Over HTTP/2 one that
		// passes while the stream waits for news resets it, and so does
		// the server's own write timeout, which a zero deadline also
		// cancels.
		return rc.SetWriteDeadline(time.Time{}) == nil
	}
	w.WriteHeader(http.StatusOK)
	if !write(nil) {
		return
	}
	out := m.Output()
	last := r.Header.Get("Last-Event-ID")
	keepalive := time.NewTicker(eventKeepalive)
	defer keepalive.Stop()
	for {
		changed := out.MetadataChanged()
		data, id, err := event(out.Metadata())
		if err != nil {
			return
		}
		if id != last {
			last = id
			frame := make([]byte, 0, len(data)+len(id)+16)
			frame = append(frame, "data: "...)
			frame = append(frame, data...)
			frame = append(frame, "\nid: "...)
			frame = append(frame, id...)
			frame = append(frame, "\n\n"...)
			if !write(frame) {
				return
			}
		}
		for waiting := true; waiting; {
			select {
			case <-r.Context().Done():
				return
			case <-changed:
				waiting = false
			case <-keepalive.C:
				if s.opt.Mounts.Lookup(m.Path()) != m || !write([]byte(": keepalive\n\n")) {
					return
				}
			}
		}
	}
}
