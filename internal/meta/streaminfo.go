// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package meta

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

// MaxInfoField is the longest stream information text kept, in bytes
// of UTF-8.
const MaxInfoField = 512

// maxBitrate is the largest bitrate accepted, in kbit/s.
const maxBitrate = 100000

// StreamInfo describes a station: what a source declares about its
// stream, what a mount's configuration says instead, and the audio
// parameters read from the stream's frames. Empty strings and zeros are
// unknown.
type StreamInfo struct {
	// Name, Description, Genre and URL are the station's name, a
	// description of it, its genres and its website.
	Name, Description, Genre, URL string
	// Public is "1" when the station asks to be listed in directories,
	// "0" when it asks not to be, and empty when it says nothing.
	Public string
	// Bitrate is in kbit/s.
	Bitrate int
	// SampleRate is in Hz.
	SampleRate int
	// Channels is the number of audio channels.
	Channels int
}

// Override returns info with each field that o sets replacing info's.
func (info StreamInfo) Override(o StreamInfo) StreamInfo {
	for _, f := range [...]struct {
		dst *string
		src string
	}{
		{&info.Name, o.Name}, {&info.Description, o.Description}, {&info.Genre, o.Genre},
		{&info.URL, o.URL}, {&info.Public, o.Public},
	} {
		if f.src != "" {
			*f.dst = f.src
		}
	}
	for _, f := range [...]struct {
		dst *int
		src int
	}{
		{&info.Bitrate, o.Bitrate}, {&info.SampleRate, o.SampleRate}, {&info.Channels, o.Channels},
	} {
		if f.src > 0 {
			*f.dst = f.src
		}
	}
	return info
}

// ParseStreamHeaders reads the stream information a source or another
// server declares in its headers, where get returns a header's value or
// an empty string. Both the ice- headers Icecast sources send and the
// icy- headers of Shoutcast sources and servers are read, the ice- one
// first. Text is read as Text reads it, cleaned like a title and cut to
// MaxInfoField bytes;
// numbers that do not parse are ignored.
func ParseStreamHeaders(get func(name string) string) StreamInfo {
	first := func(names ...string) string {
		for _, n := range names {
			if v := strings.TrimSpace(get(n)); v != "" {
				return Text(v)
			}
		}
		return ""
	}
	info := StreamInfo{
		Name:        CleanInfo(first("ice-name", "icy-name")),
		Description: CleanInfo(first("ice-description", "icy-description")),
		Genre:       CleanInfo(first("ice-genre", "icy-genre")),
		URL:         CleanInfo(first("ice-url", "icy-url")),
		Public:      ParsePublic(first("ice-public", "icy-pub", "icy-public")),
		Bitrate:     parseCount(first("ice-bitrate", "icy-br"), maxBitrate),
	}
	audio := ParseAudioInfo(first("ice-audio-info"))
	if info.Bitrate == 0 {
		info.Bitrate = audio.Bitrate
	}
	info.SampleRate = audio.SampleRate
	if info.SampleRate == 0 {
		info.SampleRate = parseCount(first("icy-samplerate"), 1000000)
	}
	info.Channels = audio.Channels
	if info.Channels == 0 {
		info.Channels = parseCount(first("icy-channels"), 255)
	}
	return info
}

// ParseAudioInfo reads an ice-audio-info value: name=value pairs
// separated by semicolons, such as "ice-samplerate=44100;ice-bitrate=128;ice-channels=2",
// where the ice- prefix may be left out. Only the bitrate, sample rate
// and channels are kept; other pairs are ignored.
func ParseAudioInfo(v string) StreamInfo {
	var info StreamInfo
	for pair := range strings.SplitSeq(v, ";") {
		name, value, ok := strings.Cut(pair, "=")
		if !ok {
			continue
		}
		name = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(name)), "ice-")
		switch name {
		case "bitrate":
			info.Bitrate = parseCount(value, maxBitrate)
		case "samplerate":
			info.SampleRate = parseCount(value, 1000000)
		case "channels":
			info.Channels = parseCount(value, 255)
		}
	}
	return info
}

// ParsePublic reads a directory listing flag: "1" for 1, true or yes,
// "0" for 0, false or no, and "" for anything else.
func ParsePublic(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes":
		return "1"
	case "0", "false", "no":
		return "0"
	}
	return ""
}

// parseCount returns v as a whole number from 1 to limit, or 0.
func parseCount(v string, limit int) int {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n < 1 || n > limit {
		return 0
	}
	return n
}

// CleanInfo cleans stream information text as Clean does for titles,
// trims spaces around it and cuts it to MaxInfoField bytes at a
// character boundary.
func CleanInfo(s string) string {
	s = strings.TrimSpace(Clean(s))
	if len(s) > MaxInfoField {
		n := MaxInfoField
		for n > 0 && !utf8.RuneStart(s[n]) {
			n--
		}
		s = strings.TrimSpace(s[:n])
	}
	return s
}

// AudioInfo returns the ice-audio-info value describing info's channels,
// sample rate and bitrate, those that are known, or "".
func (info StreamInfo) AudioInfo() string {
	var parts []string
	if info.Channels > 0 {
		parts = append(parts, "channels="+strconv.Itoa(info.Channels))
	}
	if info.SampleRate > 0 {
		parts = append(parts, "samplerate="+strconv.Itoa(info.SampleRate))
	}
	if info.Bitrate > 0 {
		parts = append(parts, "bitrate="+strconv.Itoa(info.Bitrate))
	}
	return strings.Join(parts, ";")
}
