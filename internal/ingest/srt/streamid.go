// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package srt reads the stream IDs of sources that stream over SRT
// (Secure Reliable Transport), which name the mount they stream to.
package srt

import (
	"errors"
	"fmt"
	"strings"
)

// MaxStreamIDBytes is the longest stream ID SRT carries in a handshake.
const MaxStreamIDBytes = 512

// accessControlPrefix starts a stream ID written in the SRT Access
// Control form: comma-separated key=value pairs.
const accessControlPrefix = "#!::"

// StreamID is what a source's stream ID asks for.
type StreamID struct {
	// Path is the mount path the source streams to, starting with a
	// slash.
	Path string
	// User is the user name the source gives, if any. It is logged, not
	// checked: the passphrase is what authenticates an SRT source.
	User string
}

// Errors ParseStreamID returns, which callers may log. errBadMode and
// errNotStream are wrapped, so that callers can tell them apart with
// errors.Is and refuse with the matching SRT rejection reason.
var (
	errEmpty     = errors.New("the stream ID is empty, but it must name the mount")
	errTooLong   = fmt.Errorf("the stream ID is longer than %d bytes", MaxStreamIDBytes)
	errNoMount   = errors.New("the stream ID has no r key naming the mount")
	errBadMode   = errors.New("only the mode publish, which sources use, is accepted")
	errNotStream = errors.New("the stream ID's t key asks for something other than a stream")
)

// ParseStreamID reads a stream ID. It is either a mount path, with or
// without its leading slash, or the SRT Access Control form
// "#!::r=/path,m=publish", whose r key names the mount. In that form m
// may be left out or be publish, since Skywave only takes sources; t
// may be left out or be stream; u gives a user name; other standard
// keys (h, s) and keys of other programs are ignored. A key given twice,
// a pair without "=", or an empty r refuses the stream ID.
func ParseStreamID(s string) (StreamID, error) {
	switch {
	case s == "":
		return StreamID{}, errEmpty
	case len(s) > MaxStreamIDBytes:
		return StreamID{}, errTooLong
	}
	rest, ok := strings.CutPrefix(s, accessControlPrefix)
	if !ok {
		if strings.HasPrefix(s, "#!") {
			return StreamID{}, errors.New("the stream ID starts with #! but not with #!::, the only Access Control form Skywave reads")
		}
		return StreamID{Path: withSlash(s)}, nil
	}
	var id StreamID
	seen := make(map[string]bool)
	for pair := range strings.SplitSeq(rest, ",") {
		key, value, ok := strings.Cut(pair, "=")
		if !ok {
			return StreamID{}, fmt.Errorf("the stream ID holds %q, which is not a key=value pair", pair)
		}
		if seen[key] {
			return StreamID{}, fmt.Errorf("the stream ID gives the key %q more than once", key)
		}
		seen[key] = true
		switch key {
		case "r":
			if value == "" {
				return StreamID{}, errNoMount
			}
			id.Path = withSlash(value)
		case "m":
			if value != "publish" {
				return StreamID{}, fmt.Errorf("the stream ID's mode is %q, but %w", value, errBadMode)
			}
		case "t":
			if value != "stream" {
				return StreamID{}, errNotStream
			}
		case "u":
			id.User = value
		}
	}
	if id.Path == "" {
		return StreamID{}, errNoMount
	}
	return id, nil
}

// readKeys are the Access Control keys whose values Skywave reads, and
// so logs.
var readKeys = map[string]bool{"r": true, "m": true, "t": true, "u": true}

// LoggedStreamID returns raw as it may be logged: in the Access Control
// form, the value of every key Skywave does not read is replaced by
// "hidden", and a part that is not a key=value pair by "(hidden)",
// since senders may put tokens there. A stream ID in the plain form is
// a mount path, and is returned as it is.
func LoggedStreamID(raw string) string {
	rest, ok := strings.CutPrefix(raw, accessControlPrefix)
	if !ok {
		return raw
	}
	var b strings.Builder
	b.WriteString(accessControlPrefix)
	for i, pair := range strings.Split(rest, ",") {
		if i > 0 {
			b.WriteByte(',')
		}
		key, _, ok := strings.Cut(pair, "=")
		switch {
		case !ok:
			b.WriteString("(hidden)")
		case readKeys[key]:
			b.WriteString(pair)
		default:
			b.WriteString(key + "=hidden")
		}
	}
	return b.String()
}

// withSlash returns path with a leading slash.
func withSlash(path string) string {
	if strings.HasPrefix(path, "/") {
		return path
	}
	return "/" + path
}
