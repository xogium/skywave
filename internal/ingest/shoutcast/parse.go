// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package shoutcast

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/meta"
)

// MaxLoginBytes is the longest login line a source may send, line end
// included.
const MaxLoginBytes = 1024

// maxHeaderLines is the most header lines a source may send after its
// login.
const maxHeaderLines = 100

// Errors of the parsers.
var (
	errLineTooLong  = errors.New("the line is longer than the limit")
	errControlChars = errors.New("the line holds control characters")
	errEmptyLogin   = errors.New("the login line is empty")
	errHeadTooLarge = errors.New("the headers are larger than the limit")
	errTooManyLines = errors.New("the headers have too many lines")
)

// Login is what a Shoutcast source's first line says.
type Login struct {
	// Credentials is the line without its stream ID: a password, or a
	// user name and a password joined by a colon.
	Credentials string
	// StreamID is the stream ID the line ends with, after ":#", or 0
	// when it gives none.
	StreamID int
}

// ParseLogin parses a login line, its line end already removed. A line
// ending in ":#" and digits gives a stream ID; one ending in ":#" and
// anything else is a password that happens to contain ":#".
func ParseLogin(line []byte) (Login, error) {
	if len(line) == 0 {
		return Login{}, errEmptyLogin
	}
	if hasControl(line) {
		return Login{}, errControlChars
	}
	s := string(line)
	if i := strings.LastIndex(s, ":#"); i >= 0 && allDigits(s[i+2:]) {
		digits := s[i+2:]
		id, err := strconv.Atoi(digits)
		if err != nil || id < 1 || id > config.MaxShoutcastID {
			return Login{}, fmt.Errorf("the stream ID %.20q is not a number between 1 and %d", digits, config.MaxShoutcastID)
		}
		if i == 0 {
			return Login{}, errEmptyLogin
		}
		return Login{Credentials: s[:i], StreamID: id}, nil
	}
	return Login{Credentials: s}, nil
}

// Split returns the user name and password l.Credentials gives, for a
// mount whose source user name is user: the part before the first colon
// is a user name only when it is that user name, since a password alone
// may contain colons too.
func (l Login) Split(user string) (string, string) {
	if name, password, ok := strings.Cut(l.Credentials, ":"); ok && name == user {
		return name, password
	}
	return user, l.Credentials
}

// Head holds the header lines a source sends after its login.
type Head struct {
	// ContentType is the content-type line's value, or empty.
	ContentType string
	// UserAgent is the user-agent line's value, or empty.
	UserAgent string
	// Info is what the icy- and ice- lines declare about the stream.
	Info meta.StreamInfo
}

// ReadLine reads one line from br, at most limit bytes with its line end,
// and returns it without the line end, which is "\n" or "\r\n".
func ReadLine(br *bufio.Reader, limit int) ([]byte, error) {
	var line []byte
	for {
		chunk, err := br.ReadSlice('\n')
		if len(line)+len(chunk) > limit {
			return nil, errLineTooLong
		}
		line = append(line, chunk...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			return nil, err
		}
		line = bytes.TrimSuffix(line[:len(line)-1], []byte("\r"))
		return line, nil
	}
}

// ReadHead reads header lines from br up to the empty line that ends
// them, at most limit bytes in all. Each line is a name, a colon and a
// value; names are matched without regard to case, and lines without a
// colon or with names Skywave does not use are skipped.
func ReadHead(br *bufio.Reader, limit int) (Head, error) {
	var h Head
	// declared holds the icy- and ice- lines' values by lowercase name.
	declared := make(map[string]string)
	total := 0
	for n := 0; ; n++ {
		if n == maxHeaderLines {
			return Head{}, errTooManyLines
		}
		line, err := ReadLine(br, limit-total)
		if errors.Is(err, errLineTooLong) {
			return Head{}, errHeadTooLarge
		}
		if err != nil {
			return Head{}, err
		}
		total += len(line) + 1
		if len(line) == 0 {
			h.Info = meta.ParseStreamHeaders(func(name string) string { return declared[name] })
			return h, nil
		}
		if hasControl(line) {
			return Head{}, errControlChars
		}
		name, value, ok := strings.Cut(string(line), ":")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		switch name = strings.ToLower(strings.TrimSpace(name)); {
		case name == "content-type":
			h.ContentType = value
		case name == "user-agent":
			h.UserAgent = value
		case strings.HasPrefix(name, "icy-"), strings.HasPrefix(name, "ice-"):
			declared[name] = value
		}
	}
}

// hasControl reports whether b holds an ASCII control character other
// than a tab.
func hasControl(b []byte) bool {
	for _, c := range b {
		if c < 0x20 && c != '\t' || c == 0x7f {
			return true
		}
	}
	return false
}

// allDigits reports whether s is one or more ASCII digits.
func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
