// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package httpstream

import (
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/xogium/skywave/internal/hls"
	"github.com/xogium/skywave/internal/mount"
)

// Delivery directives of a blocking playlist reload
// (draft-pantos-hls-rfc8216bis section 6.2.5).
const (
	msnParam  = "_HLS_msn"
	partParam = "_HLS_part"
	skipParam = "_HLS_skip"
)

// skips reports whether q asks for a delta update. Skywave lists no date
// ranges, so v2, which also asks to skip those, means the same as YES.
func skips(q url.Values) bool {
	v := q.Get(skipParam)
	return v == "YES" || v == "v2"
}

// longestWait returns how long a request may wait for a segment or part
// that snap does not hold yet: three target durations.
func longestWait(snap *hls.Snapshot) time.Duration {
	return 3 * time.Duration(snap.Target) * time.Second
}

// awaitPlaylist waits, for a request with delivery directives, until
// the playlist that view returns holds the segment or part they ask for, starting
// from snap, as section 6.2.5.2 describes, and returns the snapshot to
// answer with and 200. A request without directives, or for a mount
// that cuts no parts and so offers no blocking reloads, is answered at
// once. Otherwise it returns 400 for directives that are malformed or
// ask too far ahead, 503 when three target durations pass first, with
// a message; and 0 with none when the player went away.
func awaitPlaylist(r *http.Request, view func() *hls.Snapshot, snap *hls.Snapshot) (*hls.Snapshot, int, string) {
	if snap.PartTarget <= 0 {
		return snap, http.StatusOK, ""
	}
	msn, part, ok, msg := parseDirectives(r.URL.Query())
	switch {
	case msg != "":
		return nil, http.StatusBadRequest, msg
	case !ok:
		return snap, http.StatusOK, ""
	}
	// The last segment or part the playlist holds is in segment last.
	last := snap.Next
	if len(snap.Current) == 0 && last > 0 {
		last--
	}
	if msn > last && msn-last > 2 {
		return nil, http.StatusBadRequest, "_HLS_msn is more than two segments ahead of the playlist.\n"
	}
	// The advance part limit: three parts, or three seconds of shorter
	// parts. A part of a later segment counts from the first part of the
	// one after the segment being cut.
	limit := 3
	if snap.PartTarget < time.Second {
		limit = int((3*time.Second + snap.PartTarget - 1) / snap.PartTarget)
	}
	switch {
	case part < 0 || msn < snap.Next:
	case msn == snap.Next && part > len(snap.Current)-1+limit, msn > snap.Next && part >= limit:
		return nil, http.StatusBadRequest, "_HLS_part is too far ahead of the playlist's last part.\n"
	}
	if holds(snap, msn, part) {
		return snap, http.StatusOK, ""
	}
	timer := time.NewTimer(longestWait(snap))
	defer timer.Stop()
	for {
		select {
		case <-r.Context().Done():
			return nil, 0, ""
		case <-timer.C:
			return nil, http.StatusServiceUnavailable, "The playlist did not reach the segment or part asked for within three target durations.\n"
		case <-snap.Changed():
			if snap = view(); snap == nil {
				return nil, http.StatusNotFound, noRewind
			}
			if holds(snap, msn, part) {
				return snap, http.StatusOK, ""
			}
		}
	}
}

// holds reports whether the playlist of snap holds part part of segment
// msn, or the whole segment when part is negative.
func holds(snap *hls.Snapshot, msn uint64, part int) bool {
	if part < 0 {
		return msn < snap.Next
	}
	return snap.HasPart(msn, part)
}

// parseDirectives parses the delivery directives of q: the media
// sequence number of _HLS_msn and the part index of _HLS_part, or -1
// without one, and whether there are any. It returns a message for the
// player when they are not valid.
func parseDirectives(q url.Values) (msn uint64, part int, ok bool, msg string) {
	msnText, partText := q.Get(msnParam), q.Get(partParam)
	if msnText == "" {
		if partText != "" {
			return 0, 0, false, "_HLS_part needs _HLS_msn.\n"
		}
		return 0, 0, false, ""
	}
	msn, err := strconv.ParseUint(msnText, 10, 64)
	if err != nil {
		return 0, 0, false, "_HLS_msn is not a media sequence number.\n"
	}
	if partText == "" {
		return msn, -1, true, ""
	}
	n, err := strconv.ParseUint(partText, 10, 16)
	if err != nil {
		return 0, 0, false, "_HLS_part is not a part index.\n"
	}
	return msn, int(n), true, ""
}

// awaitPart waits until part index of segment seq of m exists, when it
// is the part the playlist hints at next, and returns it, or nil when
// it never will, or when three target durations pass, the player goes
// away, or the mount's stream ends first.
func awaitPart(r *http.Request, m *mount.Mount, snap *hls.Snapshot, seq uint64, index int) *hls.Part {
	if p := snap.Part(seq, index); p != nil || snap.PartTarget <= 0 || !snap.Running || seq != snap.Next || index != len(snap.Current) {
		return p
	}
	timer := time.NewTimer(longestWait(snap))
	defer timer.Stop()
	for {
		select {
		case <-r.Context().Done():
			return nil
		case <-timer.C:
			return nil
		case <-snap.Changed():
			snap = m.HLS()
			if p := snap.Part(seq, index); p != nil || !snap.Running || seq != snap.Next {
				return p
			}
		}
	}
}
