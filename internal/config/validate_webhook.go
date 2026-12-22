// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package config

import (
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/xogium/skywave/internal/observe"
)

// validateEventWebhook checks the [[event_webhook]] table called label.
func validateEventWebhook(label string, h EventWebhook) []Problem {
	var problems []Problem
	add := func(key, format string, args ...any) {
		problems = append(problems, Problem{Key: label + "." + key, Message: label + "." + key + " " + fmt.Sprintf(format, args...)})
	}
	if h.URL != "" {
		// The URL may carry a token, so it is not quoted.
		if u, err := url.Parse(h.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.Fragment != "" {
			add("url", "must be an absolute http or https URL with a host and without a user name or fragment.")
		}
	}
	names := observe.EventNames()
	for _, e := range h.Events {
		if !slices.Contains(names, e) {
			add("events", "contains %q, which is not an event; the events are %s.", e, strings.Join(names, ", "))
		}
	}
	seen := make(map[string]string, len(h.Headers))
	for _, name := range slices.Sorted(maps.Keys(h.Headers)) {
		canonical := http.CanonicalHeaderKey(name)
		other, twice := seen[canonical]
		seen[canonical] = name
		switch {
		case !validHeaderName(name):
			add("headers", "contains the header name %q, which is not a valid HTTP header name.", name)
		case reservedHeaders[canonical]:
			add("headers", "sets %s, which Skywave sets itself.", canonical)
		case twice:
			add("headers", "contains both %q and %q, which are the same header, since the case of its letters does not count.", other, name)
		case strings.ContainsAny(h.Headers[name], "\r\n\x00"):
			add("headers", "gives the header %s a value with a line break or a NUL byte.", name)
		}
	}
	return problems
}

// reservedHeaders are the request headers an event webhook may not set.
var reservedHeaders = map[string]bool{
	"Host": true, "Content-Length": true, "Transfer-Encoding": true, "Connection": true, "Trailer": true, "Upgrade": true,
}

// validHeaderName reports whether s is an HTTP field name: one or more
// token characters, as RFC 9110 defines them.
func validHeaderName(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range []byte(s) {
		if !tokenChar(c) {
			return false
		}
	}
	return true
}

// tokenChar reports whether c may appear in an HTTP token.
func tokenChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0
}
