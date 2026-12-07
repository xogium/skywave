// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package auth

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Limits of the listener webhook.
const (
	// HookTimeout bounds one webhook request, from sending it to reading
	// the answer.
	HookTimeout = 5 * time.Second
	// maxHookBody is the most of an answer's body read, so that the
	// connection can be reused; the body itself is ignored.
	maxHookBody = 64 << 10
	// maxHookMessage is the longest Icecast-Auth-Message kept.
	maxHookMessage = 256
)

// Answer headers of the listener webhook.
const (
	hookUserHeader      = "Icecast-Auth-User"
	hookMessageHeader   = "Icecast-Auth-Message"
	hookTimeLimitHeader = "Icecast-Auth-Timelimit"
)

// HookFields describe a listener to the webhook, as the form fields of
// Icecast's URL authentication name them.
type HookFields struct {
	// Mount is the requested path with its query string.
	Mount string
	// Server and Port are the host name the listener asked for and the
	// port it connected to.
	Server string
	Port   int
	// Client is the listener's ID.
	Client uint64
	// User and Pass are the Basic credentials the listener sent, if any.
	User, Pass string
	// IP is the listener's address and Agent its User-Agent.
	IP    string
	Agent string
}

// form returns f as form values for action.
func (f HookFields) form(action string) url.Values {
	return url.Values{
		"action": {action},
		"mount":  {f.Mount},
		"server": {f.Server},
		"port":   {strconv.Itoa(f.Port)},
		"client": {strconv.FormatUint(f.Client, 10)},
		"user":   {f.User},
		"pass":   {f.Pass},
		"ip":     {f.IP},
		"agent":  {f.Agent},
	}
}

// HookAnswer is the webhook's decision on a listener.
type HookAnswer struct {
	// Allowed reports whether the answer carried Icecast-Auth-User: 1.
	Allowed bool
	// Message is the answer's Icecast-Auth-Message, shortened.
	Message string
	// TimeLimit is how long the listener may stay, from the answer's
	// Icecast-Auth-Timelimit, or 0 for no limit.
	TimeLimit time.Duration
	// BadTimeLimit holds an Icecast-Auth-Timelimit that is not a
	// positive number of seconds, which is ignored.
	BadTimeLimit string
}

// HookClient sends requests to listener webhooks.
type HookClient struct {
	client *http.Client
}

// NewHookClient returns a HookClient whose requests time out after
// HookTimeout and that does not follow redirects.
func NewHookClient() *HookClient { return newHookClient(HookTimeout) }

// newHookClient is NewHookClient with requests timing out after timeout.
func newHookClient(timeout time.Duration) *HookClient {
	return &HookClient{client: &http.Client{
		Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
}

// Add asks the webhook at target whether the listener f may play. An
// error means no decision was made; the listener must then be refused.
// Errors never contain target, which may hold a secret.
func (c *HookClient) Add(ctx context.Context, target string, f HookFields) (HookAnswer, error) {
	h, err := c.post(ctx, target, f.form("listener_add"))
	if err != nil {
		return HookAnswer{}, err
	}
	return ParseHookAnswer(h), nil
}

// ParseHookAnswer reads the webhook's decision from the headers of its
// answer to listener_add.
func ParseHookAnswer(h http.Header) HookAnswer {
	a := HookAnswer{
		Allowed: strings.TrimSpace(h.Get(hookUserHeader)) == "1",
		Message: shorten(h.Get(hookMessageHeader), maxHookMessage),
	}
	if v := strings.TrimSpace(h.Get(hookTimeLimitHeader)); v != "" {
		if s, err := strconv.ParseInt(v, 10, 64); err == nil && s > 0 && s <= int64(maxHookTimeLimit/time.Second) {
			a.TimeLimit = time.Duration(s) * time.Second
		} else {
			a.BadTimeLimit = shorten(v, 32)
		}
	}
	return a
}

// maxHookTimeLimit is the longest time limit honored, far beyond any
// real use, so that the conversion to a Duration cannot overflow.
const maxHookTimeLimit = 100 * 365 * 24 * time.Hour

// Remove tells the webhook at target that the listener f left after
// playing for d. The answer is ignored.
func (c *HookClient) Remove(ctx context.Context, target string, f HookFields, d time.Duration) error {
	form := f.form("listener_remove")
	form.Set("duration", strconv.FormatInt(int64(d/time.Second), 10))
	_, err := c.post(ctx, target, form)
	return err
}

// post sends form to target and returns the answer's headers.
func (c *HookClient) post(ctx context.Context, target string, form url.Values) (http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, errors.New("the webhook request could not be made")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.client.Do(req)
	if err != nil {
		var uerr *url.Error
		if errors.As(err, &uerr) {
			err = uerr.Err
		}
		return nil, fmt.Errorf("the webhook could not be reached: %w", err)
	}
	defer func() { _ = resp.Body.Close() }() // The answer has been read; a close error changes nothing.
	if _, err := io.Copy(io.Discard, io.LimitReader(resp.Body, maxHookBody)); err != nil {
		return nil, fmt.Errorf("the webhook's answer could not be read: %w", err)
	}
	return resp.Header, nil
}

// shorten returns s cut to at most n bytes, at a character boundary.
func shorten(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
