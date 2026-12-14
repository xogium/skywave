// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package config

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/xogium/skywave/internal/auth"
)

// Limits on mount values.
const (
	maxMountPathLen = 256
	minBufferSize   = 64 << 10
	maxBufferSize   = 64 << 20
	maxSourceUser   = 128 // Also the limit of admin.user.
	minIcyMetaint   = 1024
	maxIcyMetaint   = 65536
	// maxMetadataHistory bounds a mount's metadata_history, as
	// meta.MaxHistory does.
	maxMetadataHistory = 100
	// minSongLog and maxSongLog bound a song_log that is on.
	minSongLog = time.Minute
	maxSongLog = 24 * time.Hour
	// maxDriftWarningPPM is a clock running at double speed.
	maxDriftWarningPPM = 1000000
	// minSilenceWarning and maxSilenceWarning bound a silence_warning
	// that is on: a day of silence is beyond any station's pause.
	minSilenceWarning = time.Second
	maxSilenceWarning = 24 * time.Hour
	// The unpaced allowance must cover an encoder's buffer sent on
	// connect, and stays within what a mount's buffer is meant for.
	// minDejitterBuffer and maxDejitterBuffer bound a de-jitter buffer
	// that is on: shorter cannot cover jitter, longer delays listeners
	// and holds more of each mount's audio in memory.
	minDejitterBuffer = 100 * time.Millisecond
	maxDejitterBuffer = 10 * time.Second
	// minHLSSegment and maxHLSSegment bound hls_segment; minHLSWindow,
	// the three target durations a live playlist must at least last
	// (RFC 8216 section 6.2.2), and maxHLSWindow bound hls_window, which
	// with the segments kept after it sets a mount's HLS memory.
	minHLSSegment = time.Second
	maxHLSSegment = 30 * time.Second
	minHLSWindow  = 3
	// minHLSPart bounds hls_part from below: shorter parts multiply the
	// requests each player makes for little less delay.
	minHLSPart   = 200 * time.Millisecond
	maxHLSWindow = 60
	// minHLSRewind and maxHLSRewind bound an hls_rewind that is on.
	minHLSRewind        = time.Minute
	maxHLSRewind        = 3 * time.Hour
	minUnpacedAllowance = time.Second
	maxUnpacedAllowance = time.Hour
	// maxReconnectGrace bounds how long listeners wait silently.
	maxReconnectGrace = time.Hour
	// maxPrerollRepeatAfter bounds how long a listener who left is
	// remembered.
	maxPrerollRepeatAfter = 24 * time.Hour
	// maxMidrollFiles bounds midroll_files, which are all kept in
	// memory, and minMidrollInterval and maxMidrollInterval a
	// midroll_interval that is on.
	maxMidrollFiles    = 100
	minMidrollInterval = time.Minute
	maxMidrollInterval = 24 * time.Hour
)

// minListenerDuration and MaxListenerDuration bound a
// max_listener_duration that is on; the upper bound is a year.
const (
	minListenerDuration = time.Second
	MaxListenerDuration = 365 * 24 * time.Hour
)

// MaxShoutcastID is the largest stream ID a Shoutcast source may give.
const MaxShoutcastID = 65535

// ReservedFirstSegments returns the first path segments that Skywave
// keeps for its own endpoints, so that no mount path may start with
// them.
func ReservedFirstSegments() []string {
	return []string{"admin", "admin.cgi", "api", "art", "health", "hls", "metrics", "status-json.xsl"}
}

// ReservedSubresources returns the names of the endpoints that each
// mount has under its own path, as in /live/metadata, so that no
// segment of a mount path after the first may be one of them.
func ReservedSubresources() []string {
	return []string{"metadata", "metadata-history", "song-log", "manage", "hls.m3u8", "hls-rewind.m3u8", "listen"}
}

// boundBy names the settings whose valid range depends on another
// setting: the key each is bounded by. A mount that sets the bound
// itself can make an inherited value invalid, so the value is checked
// again on the mount.
var boundBy = map[string]string{
	"burst_size": "buffer_size",
	"hls_part":   "hls_segment",
}

// validateMounts checks [mount_defaults] and every [[mount]] table. A
// value a mount inherits is checked only on [mount_defaults], so that a
// bad default is reported once rather than once per mount, except for
// the settings boundBy lists, when the mount sets their bound.
func validateMounts(cfg *Config, mountKeys []map[string]bool) []Problem {
	var problems []Problem
	problems = append(problems, validateSettings("mount_defaults", cfg.MountDefaults, func(string) bool { return true })...)
	paths := make(map[string]int, len(cfg.Mounts))
	ids := make(map[int]int)
	for i, m := range cfg.Mounts {
		label := fmt.Sprintf("mount[%d]", i+1)
		if m.ShoutcastID != 0 {
			if m.ShoutcastID < 1 || m.ShoutcastID > MaxShoutcastID {
				problems = append(problems, Problem{Key: label + ".shoutcast_id", Message: fmt.Sprintf("%s.shoutcast_id must be 0 or between 1 and %d, but it is %d.", label, MaxShoutcastID, m.ShoutcastID)})
			} else if first, dup := ids[m.ShoutcastID]; dup {
				problems = append(problems, Problem{Key: label + ".shoutcast_id", Message: fmt.Sprintf("%s.shoutcast_id is %d, which mount[%d] already uses.", label, m.ShoutcastID, first)})
			} else {
				ids[m.ShoutcastID] = i + 1
			}
		}
		problems = append(problems, validateRelay(label, m)...)
		problems = append(problems, validateStreamInfo(label, m)...)
		problems = append(problems, validateFiles(label, m)...)
		if m.Path != "" {
			if msg := CheckMountPath(m.Path); msg != "" {
				problems = append(problems, Problem{Key: label + ".path", Message: fmt.Sprintf("%s.path is %q, which %s.", label, m.Path, msg)})
			} else if first, dup := paths[m.Path]; dup {
				problems = append(problems, Problem{Key: label + ".path", Message: fmt.Sprintf("%s.path is %q, which mount[%d] already uses.", label, m.Path, first)})
			} else {
				paths[m.Path] = i + 1
			}
		}
		var given map[string]bool
		if i < len(mountKeys) {
			given = mountKeys[i]
		}
		check := func(key string) bool {
			bound, ok := boundBy[key]
			return given == nil || given[key] || ok && given[bound]
		}
		problems = append(problems, validateSettings(label, m.MountSettings, check)...)
		if m.Fallback != "" {
			if msg := CheckMountPath(m.Fallback); msg != "" {
				problems = append(problems, Problem{Key: label + ".fallback", Message: fmt.Sprintf("%s.fallback is %q, which %s.", label, m.Fallback, msg)})
			} else if m.Fallback == m.Path {
				problems = append(problems, Problem{Key: label + ".fallback", Message: fmt.Sprintf("%s.fallback names the mount's own path, %q.", label, m.Path)})
			}
		}
	}
	return append(problems, fallbackCycles(cfg)...)
}

// validateRelay checks the relay keys of the [[mount]] table m, named
// label in problems.
func validateRelay(label string, m Mount) []Problem {
	var problems []Problem
	add := func(key, msg string) {
		problems = append(problems, Problem{Key: label + "." + key, Message: label + "." + key + " " + msg})
	}
	if m.RelayURL == "" {
		if m.RelayPasswordFile != "" {
			add("relay_password_file", "is set, but the mount has no relay_url to send the password to.")
		}
		return problems
	}
	if m.SRTPassphraseFile != "" {
		add("srt_passphrase_file", "is set, but the mount has a relay_url, so it takes no SRT source.")
	}
	// The URL may carry a password or a token, so it is not quoted.
	u, err := url.Parse(m.RelayURL)
	switch {
	case err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Fragment != "":
		add("relay_url", "must be an absolute http or https URL with a host and without a fragment.")
	case u.User != nil && func() bool { _, set := u.User.Password(); return set }():
		add("relay_url", "holds a password; put the password in a file named by relay_password_file instead, so that it stays out of logs and status pages.")
	case m.RelayPasswordFile != "" && u.User.Username() == "":
		add("relay_password_file", "is set, but relay_url has no user name to send the password with, as in https://relay@example.com/live.")
	}
	if m.ShoutcastID != 0 {
		add("shoutcast_id", "is set, but the mount has a relay_url, so it takes no Shoutcast source.")
	}
	return problems
}

// validateFiles checks the keys about the audio files of the [[mount]]
// table m, named label in problems. The files themselves are checked
// when they are read.
func validateFiles(label string, m Mount) []Problem {
	var problems []Problem
	add := func(key, format string, args ...any) {
		key = label + "." + key
		problems = append(problems, Problem{Key: key, Message: key + " " + fmt.Sprintf(format, args...)})
	}
	midrolls := strings.Join(m.MidrollFiles, "")
	for _, f := range []struct{ key, title, fileKey, file string }{
		{"fallback_file_title", m.FallbackFileTitle, "fallback_file", m.FallbackFile},
		{"preroll_title", m.PrerollTitle, "preroll_file", m.PrerollFile},
		{"midroll_title", m.MidrollTitle, "midroll_files", midrolls},
		{"postroll_title", m.PostrollTitle, "postroll_file", m.PostrollFile},
	} {
		switch {
		case f.title == "":
		case f.file == "":
			add(f.key, "is set, but the mount has no %s for it to be the title of.", f.fileKey)
		case len(f.title) > maxStreamText:
			add(f.key, "is %d bytes long; it may be at most %d.", len(f.title), maxStreamText)
		case !utf8.ValidString(f.title) || strings.ContainsFunc(f.title, unicode.IsControl):
			add(f.key, "holds a control character or text that is not UTF-8; a title is one line of text.")
		}
	}
	if n := len(m.MidrollFiles); n > maxMidrollFiles {
		add("midroll_files", "names %d files; it may name at most %d.", n, maxMidrollFiles)
	}
	if slices.Contains(m.MidrollFiles, "") {
		add("midroll_files", "holds an empty file name.")
	}
	switch d := m.MidrollInterval.Std(); {
	case d != 0 && (d < minMidrollInterval || d > maxMidrollInterval):
		add("midroll_interval", "must be 0s, which starts no file on its own, or between %s and %s, but it is %s.", minMidrollInterval, maxMidrollInterval, d)
	case d != 0 && len(m.MidrollFiles) == 0:
		add("midroll_interval", "is set, but the mount has no midroll_files to play.")
	}
	if d := m.PrerollRepeatAfter.Std(); d < 0 || d > maxPrerollRepeatAfter {
		add("preroll_repeat_after", "must be between 0s, which plays the file on every connection, and %s, but it is %s.", maxPrerollRepeatAfter, d)
	}
	return problems
}

// maxStreamText is the longest stream_name, stream_description,
// stream_genre, stream_url or title of a file accepted, in bytes.
const maxStreamText = 512

// validateStreamInfo checks the stream information keys of the [[mount]]
// table m, named label in problems.
func validateStreamInfo(label string, m Mount) []Problem {
	var problems []Problem
	add := func(key, msg string) {
		problems = append(problems, Problem{Key: label + "." + key, Message: label + "." + key + " " + msg})
	}
	for _, f := range []struct{ key, value string }{
		{"stream_name", m.StreamName}, {"stream_description", m.StreamDescription},
		{"stream_genre", m.StreamGenre}, {"stream_url", m.StreamURL},
	} {
		switch {
		case len(f.value) > maxStreamText:
			add(f.key, fmt.Sprintf("is %d bytes long; it may be at most %d.", len(f.value), maxStreamText))
		case !utf8.ValidString(f.value) || strings.ContainsFunc(f.value, unicode.IsControl):
			add(f.key, "holds a control character or text that is not UTF-8; it is sent to listeners in a response header, which must be one line.")
		}
	}
	if m.StreamURL != "" {
		if u, err := url.Parse(m.StreamURL); err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
			add("stream_url", fmt.Sprintf("is %.100q, which is not an absolute http or https URL.", m.StreamURL))
		}
	}
	switch m.StreamPublic {
	case "", PublicYes, PublicNo:
	default:
		add("stream_public", fmt.Sprintf("is %.40q; it must be %q, %q, or empty to keep what the source declares.", m.StreamPublic, PublicYes, PublicNo))
	}
	if m.StreamBitrate < 0 || m.StreamBitrate > 100000 {
		add("stream_bitrate", fmt.Sprintf("is %d; it must be a bitrate in kbit/s from 1 to 100000, or 0 to keep what the source declares.", m.StreamBitrate))
	}
	return problems
}

// fallbackCycles reports every chain of fallbacks between listed mounts
// that leads back to a mount already in it, once per cycle, at the first
// mount of the cycle in the file. Mounts created on the fly have no
// fallback, so only listed mounts can form a cycle.
func fallbackCycles(cfg *Config) []Problem {
	index := make(map[string]int, len(cfg.Mounts))
	for i, m := range cfg.Mounts {
		if _, dup := index[m.Path]; !dup {
			index[m.Path] = i
		}
	}
	var problems []Problem
	reported := make(map[int]bool)
	for start, m := range cfg.Mounts {
		if m.Fallback == "" || m.Fallback == m.Path || reported[start] {
			continue
		}
		chain := []string{m.Path}
		seen := map[int]bool{start: true}
		for i := start; ; {
			next, ok := index[cfg.Mounts[i].Fallback]
			if !ok || cfg.Mounts[i].Fallback == "" {
				break
			}
			chain = append(chain, cfg.Mounts[next].Path)
			if next == start {
				for j := range seen {
					reported[j] = true
				}
				label := fmt.Sprintf("mount[%d]", start+1)
				problems = append(problems, Problem{Key: label + ".fallback", Message: fmt.Sprintf("%s.fallback makes a cycle: %s, so none of these mounts would ever reach a stream.", label, describeChain(chain))})
				break
			}
			if seen[next] {
				break // A cycle that does not include start, found from its own first mount.
			}
			seen[next] = true
			i = next
		}
	}
	return problems
}

// describeChain describes a chain of fallbacks in words.
func describeChain(chain []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s falls back to %s", chain[0], chain[1])
	for _, p := range chain[2:] {
		fmt.Fprintf(&b, ", which falls back to %s", p)
	}
	return b.String()
}

// validateSettings checks the mount settings s of the table called label,
// skipping the keys for which check returns false.
func validateSettings(label string, s MountSettings, check func(key string) bool) []Problem {
	var problems []Problem
	add := func(key, format string, args ...any) {
		if check(key) {
			problems = append(problems, Problem{Key: label + "." + key, Message: label + "." + key + " " + fmt.Sprintf(format, args...)})
		}
	}
	if msg := checkUser(s.SourceUser); msg != "" {
		add("source_user", "%s", msg)
	}
	if s.SourcePasswordHash != "" {
		if _, err := auth.ParseHash(s.SourcePasswordHash); err != nil {
			add("source_password_hash", "is not a valid hash (%v); generate one with skywave hash-password.", err)
		}
	}
	if s.SourceTimeout <= 0 {
		add("source_timeout", "must be greater than zero, but it is %s.", s.SourceTimeout.Std())
	}
	if s.BufferSize < minBufferSize || s.BufferSize > maxBufferSize {
		add("buffer_size", "must be between %d and %d bytes, but it is %d.", minBufferSize, maxBufferSize, s.BufferSize)
	}
	if s.BurstSize < 0 || s.BurstSize > s.BufferSize {
		add("burst_size", "must be between 0 and buffer_size (%d bytes), but it is %d.", s.BufferSize, s.BurstSize)
	}
	if s.MaxListeners < 0 || s.MaxListeners > maxListeners {
		add("max_listeners", "must be between 0 and %d, but it is %d.", maxListeners, s.MaxListeners)
	}
	if d := s.MaxListenerDuration.Std(); d != 0 && (d < minListenerDuration || d > MaxListenerDuration) {
		add("max_listener_duration", "must be 0s, which sets no limit, or between %s and %s, but it is %s.", minListenerDuration, MaxListenerDuration, d)
	}
	if s.OnSourceConflict != ConflictReject && s.OnSourceConflict != ConflictReplace {
		add("on_source_conflict", "must be %s or %s, but it is %q.", ConflictReject, ConflictReplace, s.OnSourceConflict)
	}
	if s.ReconnectGrace < 0 || s.ReconnectGrace.Std() > maxReconnectGrace {
		add("reconnect_grace", "must be between 0s and %s, but it is %s.", maxReconnectGrace, s.ReconnectGrace.Std())
	}
	if s.IcyMetaint < minIcyMetaint || s.IcyMetaint > maxIcyMetaint {
		add("icy_metaint", "must be between %d and %d bytes, but it is %d.", minIcyMetaint, maxIcyMetaint, s.IcyMetaint)
	}
	if s.MetadataHistory < 0 || s.MetadataHistory > maxMetadataHistory {
		add("metadata_history", "must be between 0 and %d, but it is %d.", maxMetadataHistory, s.MetadataHistory)
	}
	if d := s.SongLog.Std(); d != 0 && (d < minSongLog || d > maxSongLog) {
		add("song_log", "must be 0s, which turns it off, or between %s and %s, but it is %s.", minSongLog, maxSongLog, d)
	}
	if s.DriftWarningPPM < 1 || s.DriftWarningPPM > maxDriftWarningPPM {
		add("drift_warning_ppm", "must be between 1 and %d, but it is %d.", maxDriftWarningPPM, s.DriftWarningPPM)
	}
	if d := s.SilenceWarning.Std(); d != 0 && (d < minSilenceWarning || d > maxSilenceWarning) {
		add("silence_warning", "must be 0s, which turns it off, or between %s and %s, but it is %s.", minSilenceWarning, maxSilenceWarning, d)
	}
	if s.UnpacedSource != UnpacedThrottle && s.UnpacedSource != UnpacedRefuse {
		add("unpaced_source", "must be %s or %s, but it is %q.", UnpacedThrottle, UnpacedRefuse, s.UnpacedSource)
	}
	if s.UnpacedAllowance.Std() < minUnpacedAllowance || s.UnpacedAllowance.Std() > maxUnpacedAllowance {
		add("unpaced_allowance", "must be between %s and %s, but it is %s.", minUnpacedAllowance, maxUnpacedAllowance, s.UnpacedAllowance.Std())
	}
	if d := s.DejitterBuffer.Std(); d != 0 && (d < minDejitterBuffer || d > maxDejitterBuffer) {
		add("dejitter_buffer", "must be 0s, which turns it off, or between %s and %s, but it is %s.", minDejitterBuffer, maxDejitterBuffer, d)
	}
	segmentOK := true
	if d := s.HLSSegment.Std(); d < minHLSSegment || d > maxHLSSegment {
		add("hls_segment", "must be between %s and %s, but it is %s.", minHLSSegment, maxHLSSegment, d)
		segmentOK = false
	}
	if s.HLSWindow < minHLSWindow || s.HLSWindow > maxHLSWindow {
		add("hls_window", "must be between %d and %d segments, but it is %d.", minHLSWindow, maxHLSWindow, s.HLSWindow)
	}
	// A part is compared with hls_segment only once that is valid, so
	// that one mistake gives one problem.
	if d := s.HLSPart.Std(); d != 0 && (d < minHLSPart || (segmentOK && d > s.HLSSegment.Std())) {
		add("hls_part", "must be 0s, which turns low-latency HLS off, or between %s and hls_segment, %s, but it is %s.", minHLSPart, s.HLSSegment.Std(), d)
	}
	if d := s.HLSRewind.Std(); d != 0 && (d < minHLSRewind || d > maxHLSRewind) {
		add("hls_rewind", "must be 0s, which turns it off, or between %s and %s, but it is %s.", minHLSRewind, maxHLSRewind, d)
	}
	if s.HLSRewindStorage != StorageDisk && s.HLSRewindStorage != StorageMemory {
		add("hls_rewind_storage", "must be %s or %s, but it is %q.", StorageDisk, StorageMemory, s.HLSRewindStorage)
	}
	for _, l := range []struct {
		key  string
		list []string
	}{{"listener_allow_from", s.ListenerAllowFrom}, {"listener_deny_from", s.ListenerDenyFrom}} {
		for _, p := range l.list {
			if _, err := parsePrefix(p); err != nil {
				add(l.key, "contains %q, which is not an IP address or CIDR range: %v.", p, err)
			}
		}
	}
	if s.ListenerWebhookURL != "" {
		// The URL may carry a token, so it is not quoted.
		if u, err := url.Parse(s.ListenerWebhookURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.Fragment != "" {
			add("listener_webhook_url", "must be an absolute http or https URL with a host and without a user name or fragment.")
		}
	}
	return problems
}

// CheckMountPath returns why p is not a usable mount path, or an empty
// string if it is.
func CheckMountPath(p string) string {
	if len(p) > maxMountPathLen {
		return fmt.Sprintf("is longer than %d bytes", maxMountPathLen)
	}
	if !strings.HasPrefix(p, "/") || p == "/" {
		return "does not start with / followed by a name"
	}
	for _, c := range []byte(p) {
		if !isPathByte(c) {
			return "contains a character other than letters, digits, /, ., _, ~ and -"
		}
	}
	segments := strings.Split(p[1:], "/")
	for _, s := range segments {
		if s == "" || s == "." || s == ".." {
			return "contains an empty, . or .. segment"
		}
	}
	if slices.Contains(ReservedFirstSegments(), segments[0]) {
		return fmt.Sprintf("starts with /%s, which Skywave reserves for its own endpoints", segments[0])
	}
	for _, s := range segments[1:] {
		if slices.Contains(ReservedSubresources(), s) {
			return fmt.Sprintf("contains the segment %s, which Skywave reserves for the endpoints of each mount", s)
		}
	}
	return ""
}

// isPathByte reports whether c may appear in a mount path.
func isPathByte(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	default:
		return strings.IndexByte("/._~-", c) >= 0
	}
}
