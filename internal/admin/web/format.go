// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package web

import (
	"fmt"
	"html/template"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/xogium/skywave/internal/admin/api"
	"github.com/xogium/skywave/internal/meta"
)

// funcs are the functions the templates use to put figures into words.
var funcs = template.FuncMap{
	"duration":  duration,
	"bytes":     byteSize,
	"listeners": listenerCount,
	"state":     playState,
	"stateKind": stateKind,
	"fields":    fields,
	"stamp":     stamp,
	"iso":       func(t time.Time) string { return t.UTC().Format(time.RFC3339) },
	"mountURL":  mountURL,
	"actionURL": actionURL,
	"article":   article,
	"plural":    plural,
	"listenURL": listenURL,
	"seconds":   func(f float64) int64 { return int64(f) },
	"int64":     func(n int) int64 { return int64(n) },
	"clock":     clockTime,
	"deref":     func(f *float64) float64 { return *f },
}

// plural returns n followed by one or many, as n requires.
func plural(n int64, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.FormatInt(n, 10) + " " + many
}

// duration puts a number of seconds into words, with at most its two
// largest units, leaving out a zero second unit: "2 days, 3 hours",
// "4 minutes, 10 seconds", "1 hour", "0 seconds".
func duration(seconds int64) string {
	units := []struct {
		size      int64
		one, many string
	}{{86400, "day", "days"}, {3600, "hour", "hours"}, {60, "minute", "minutes"}, {1, "second", "seconds"}}
	var parts []string
	for _, u := range units {
		n := seconds / u.size
		if n <= 0 {
			if len(parts) > 0 {
				break
			}
			continue
		}
		parts = append(parts, plural(n, u.one, u.many))
		seconds -= n * u.size
		if len(parts) == 2 {
			break
		}
	}
	if len(parts) == 0 {
		return "0 seconds"
	}
	return strings.Join(parts, ", ")
}

// byteSize puts a number of bytes into words, in decimal units:
// "512 bytes", "1.5 kB", "12.3 MB".
func byteSize(n int64) string {
	if n < 1000 {
		return plural(n, "byte", "bytes")
	}
	v := float64(n)
	for _, unit := range []string{"kB", "MB", "GB", "TB"} {
		v /= 1000
		if v < 1000 || unit == "TB" {
			return strconv.FormatFloat(v, 'f', 1, 64) + " " + unit
		}
	}
	return ""
}

// listenerCount says how many listeners there are against max, 0 for
// no limit: "3 of 100", "1, no limit".
func listenerCount(n int64, max int) string {
	if max <= 0 {
		return strconv.FormatInt(n, 10) + ", no limit"
	}
	return fmt.Sprintf("%d of %d", n, max)
}

// stateKind classifies a mount for the badge's color; the badge's text,
// from state, says the same in words.
func stateKind(m api.Mount) string {
	switch {
	case m.PlayingFallback:
		return "fallback"
	case m.Source != nil:
		return "live"
	}
	return "off"
}

// playState says in words what a mount plays.
func playState(m api.Mount) string {
	switch stateKind(m) {
	case "fallback":
		if m.PlayingFallbackFile {
			return "Playing its fallback file " + m.FallbackFile
		}
		return "Playing its fallback " + m.Fallback
	case "live":
		return "Live"
	}
	return "Off air"
}

// field is an extended metadata field, labeled for display.
type field struct {
	Label, Value string
}

// fields returns a mount's extended metadata fields to list, labeled
// and in name order, without the song and the artwork address, which
// the page shows on their own.
func fields(ext map[string]string) []field {
	var out []field
	for _, name := range slices.Sorted(maps.Keys(ext)) {
		if name == meta.FieldSong || name == meta.FieldArtworkURL {
			continue
		}
		label := strings.ReplaceAll(name, "_", " ")
		if label != "" {
			label = strings.ToUpper(label[:1]) + label[1:]
		}
		out = append(out, field{Label: label, Value: ext[name]})
	}
	return out
}

// stamp writes t as a readable date and time in UTC.
func stamp(t time.Time) string { return t.UTC().Format("2 January 2006, 15:04 UTC") }

// escapeQuery escapes a query parameter's value, leaving the slashes of
// a mount path readable, which a query may hold as they are.
func escapeQuery(v string) string { return strings.ReplaceAll(url.QueryEscape(v), "%2F", "/") }

// actionURL returns the address of the action at path on the mount at
// mountPath.
func actionURL(path, mountPath string) string { return path + "?mount=" + escapeQuery(mountPath) }
