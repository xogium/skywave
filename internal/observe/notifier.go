// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package observe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// Delivery limits of event webhooks.
const (
	// EventQueue is how many events wait for one webhook at most; when
	// it is full, the oldest is dropped.
	EventQueue = 256
	// EventTimeout bounds one request to a webhook.
	EventTimeout = 5 * time.Second
	// eventAttempts is how many times an event is sent before it is
	// given up.
	eventAttempts = 3
	// eventRetry is the wait before the first retry, doubled for each
	// later one.
	eventRetry = time.Second
	// maxEventAnswer is the most of an answer's body read, so that the
	// connection can be reused.
	maxEventAnswer = 64 << 10
)

// EventFieldNames lists the placeholders an event webhook body may use,
// beyond event, time, mount and message: every field some event has.
func EventFieldNames() []string {
	return []string{"remote", "user_agent", "content_type", "format", "reason", "bytes", "duration", "drift_ppm", "jitter", "speed", "fallback", "problems"}
}

// WebhookTarget is one event webhook's settings.
type WebhookTarget struct {
	// URL receives a POST request for each event.
	URL string
	// Events names the events sent; empty sends every event.
	Events []string
	// Body is the request body with placeholders, or empty for JSON.
	Body string
	// Headers are added to every request.
	Headers map[string]string
}

func (w WebhookTarget) equal(o WebhookTarget) bool {
	return w.URL == o.URL && slices.Equal(w.Events, o.Events) && w.Body == o.Body && maps.Equal(w.Headers, o.Headers)
}

func (w WebhookTarget) wants(name string) bool {
	return len(w.Events) == 0 || slices.Contains(w.Events, name)
}

// Notifier sends events to event webhooks, each from its own queue and
// goroutine, so that Emit never waits for the network.
type Notifier struct {
	log    *slog.Logger
	client *http.Client
	// retry is the wait before the first retry.
	retry time.Duration

	mu      sync.Mutex
	ctx     context.Context
	targets []*target
	wg      sync.WaitGroup
}

// target is one webhook with its queue.
type target struct {
	WebhookTarget
	// index is the webhook's position in the configuration, from 1, for
	// log lines, which never show the URL.
	index  int
	cancel context.CancelFunc
	wake   chan struct{}

	mu      sync.Mutex
	queue   []Event
	dropped int
	// busy is set while an event taken from the queue is being sent.
	busy bool
}

// NewNotifier returns a Notifier that logs failures to log. It sends
// nothing until Start.
func NewNotifier(log *slog.Logger) *Notifier {
	return &Notifier{log: log, retry: eventRetry, client: &http.Client{
		Timeout: EventTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
}

// Start makes the Notifier deliver events until ctx ends. Wait waits
// for its goroutines.
func (n *Notifier) Start(ctx context.Context) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.ctx = ctx
	for _, t := range n.targets {
		n.run(ctx, t)
	}
}

// Set replaces the webhooks with targets. A webhook whose settings are
// unchanged keeps its queue; the queues of removed ones are dropped.
func (n *Notifier) Set(targets []WebhookTarget) {
	n.mu.Lock()
	defer n.mu.Unlock()
	old := n.targets
	n.targets = make([]*target, 0, len(targets))
	for i, wt := range targets {
		var t *target
		for j, o := range old {
			if o != nil && o.equal(wt) {
				t, old[j] = o, nil
				break
			}
		}
		if t == nil {
			t = &target{WebhookTarget: wt, wake: make(chan struct{}, 1)}
			if n.ctx != nil {
				n.run(n.ctx, t) // Webhooks added later run under the context Start was given.
			}
		}
		t.index = i + 1
		n.targets = append(n.targets, t)
	}
	for _, o := range old {
		if o != nil && o.cancel != nil {
			o.cancel()
		}
	}
}

// run starts t's goroutine, which ends with ctx. n.mu is held.
func (n *Notifier) run(ctx context.Context, t *target) {
	ctx, cancel := context.WithCancel(ctx)
	t.cancel = cancel
	n.wg.Go(func() { n.deliver(ctx, t) })
}

// Emit queues e for every webhook that wants it. It never blocks on the
// network: a full queue drops its oldest event.
func (n *Notifier) Emit(e Event) {
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, t := range n.targets {
		if !t.wants(e.Name) {
			continue
		}
		t.mu.Lock()
		if len(t.queue) == EventQueue {
			t.queue = slices.Delete(t.queue, 0, 1)
			t.dropped++
		}
		t.queue = append(t.queue, e)
		t.mu.Unlock()
		select {
		case t.wake <- struct{}{}:
		default:
		}
	}
}

// Flush waits until every queue is empty and no event is being sent,
// or until ctx ends.
func (n *Notifier) Flush(ctx context.Context) {
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		n.mu.Lock()
		idle := true
		for _, t := range n.targets {
			t.mu.Lock()
			if len(t.queue) > 0 || t.busy {
				idle = false
			}
			t.mu.Unlock()
		}
		n.mu.Unlock()
		if idle {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// Wait waits for the goroutines Start and Set started, which end when
// Start's context does.
func (n *Notifier) Wait() { n.wg.Wait() }

// deliver sends t's events in order until ctx ends.
func (n *Notifier) deliver(ctx context.Context, t *target) {
	for {
		t.mu.Lock()
		if len(t.queue) == 0 {
			t.busy = false
			t.mu.Unlock()
			select {
			case <-ctx.Done():
				return
			case <-t.wake:
				continue
			}
		}
		e := t.queue[0]
		t.queue = slices.Delete(t.queue, 0, 1)
		dropped := t.dropped
		t.dropped = 0
		t.busy = true
		t.mu.Unlock()
		if dropped > 0 {
			n.log.Warn("Events were dropped because an event webhook fell too far behind.",
				ID("SW-EVENT-DROPPED"), "webhook", t.index, "dropped", dropped, "queue", EventQueue)
		}
		n.send(ctx, t, e)
	}
}

// send delivers e to t, retrying a failure, and logs the outcome.
func (n *Notifier) send(ctx context.Context, t *target, e Event) {
	contentType, body, err := render(t.Body, e)
	if err != nil {
		n.log.Warn("An event could not be written for an event webhook, so it was given up.",
			ID("SW-EVENT-WEBHOOK-FAILED"), "webhook", t.index, "event", e.Name, "mount", e.Mount, "error", err)
		return
	}
	wait := n.retry
	for attempt := 1; attempt <= eventAttempts; attempt++ {
		if err = n.post(ctx, t, contentType, body); err == nil {
			n.log.Debug("An event was sent to an event webhook.", "webhook", t.index, "event", e.Name, "mount", e.Mount)
			return
		}
		if attempt == eventAttempts {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait *= 2
	}
	n.log.Warn("An event could not be sent to an event webhook, so it was given up.",
		ID("SW-EVENT-WEBHOOK-FAILED"), "webhook", t.index, "event", e.Name, "mount", e.Mount, "attempts", eventAttempts, "error", err)
}

// post sends one request to t.
func (n *Notifier) post(ctx context.Context, t *target, contentType string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.URL, bytes.NewReader(body))
	if err != nil {
		return errors.New("the request could not be made")
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("User-Agent", "Skywave")
	for k, v := range t.Headers {
		req.Header.Set(k, v)
	}
	resp, err := n.client.Do(req)
	if err != nil {
		var uerr *url.Error
		if errors.As(err, &uerr) {
			err = uerr.Err // The URL may hold a token.
		}
		return fmt.Errorf("the webhook could not be reached: %w", err)
	}
	defer func() { _ = resp.Body.Close() }() // The answer has been read; a close error changes nothing.
	if _, err := io.Copy(io.Discard, io.LimitReader(resp.Body, maxEventAnswer)); err != nil {
		return fmt.Errorf("the webhook's answer could not be read: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("the webhook answered with status %d", resp.StatusCode)
	}
	return nil
}

// render returns the Content-Type and body of e for the body template
// tmpl: a JSON object when tmpl is empty, and otherwise tmpl with its
// placeholders replaced.
func render(tmpl string, e Event) (string, []byte, error) {
	if tmpl == "" {
		b, err := eventJSON(e)
		return "application/json", b, err
	}
	return "text/plain; charset=utf-8", []byte(Fill(tmpl, e)), nil
}

// eventJSON returns e as a JSON object of strings, in a fixed order.
// encoding/json writes each key and value, so quotes, control
// characters and invalid UTF-8 are escaped or replaced as it does; <, >
// and & are kept as they are, since the body is not HTML.
func eventJSON(e Event) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	pairs := make([]Field, 0, 4+len(e.Fields))
	pairs = append(pairs,
		Field{"event", e.Name},
		Field{"time", e.Time.UTC().Format(time.RFC3339Nano)},
		Field{"mount", e.Mount},
		Field{"message", e.Message})
	pairs = append(pairs, e.Fields...)
	str := func(s string) error {
		if err := enc.Encode(s); err != nil {
			return err
		}
		b.Truncate(b.Len() - 1) // Encode ends each value with a newline.
		return nil
	}
	b.WriteByte('{')
	for i, f := range pairs {
		if i > 0 {
			b.WriteByte(',')
		}
		if err := str(f.Name); err != nil {
			return nil, fmt.Errorf("the field name %q of the event %s could not be written as JSON: %w", f.Name, e.Name, err)
		}
		b.WriteByte(':')
		if err := str(f.Value); err != nil {
			return nil, fmt.Errorf("the field %q of the event %s could not be written as JSON: %w", f.Name, e.Name, err)
		}
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// Fill returns tmpl with each placeholder replaced by e's value: {event},
// {time}, {mount}, {message}, and the names EventFieldNames lists, which
// become empty when e has no such field. Any other text, braces
// included, is kept as written.
func Fill(tmpl string, e Event) string {
	var b strings.Builder
	for {
		open := strings.IndexByte(tmpl, '{')
		if open < 0 {
			b.WriteString(tmpl)
			return b.String()
		}
		end := strings.IndexByte(tmpl[open:], '}')
		if end < 0 {
			b.WriteString(tmpl)
			return b.String()
		}
		name := tmpl[open+1 : open+end]
		if v, ok := placeholder(name, e); ok {
			b.WriteString(tmpl[:open])
			b.WriteString(v)
			tmpl = tmpl[open+end+1:]
			continue
		}
		b.WriteString(tmpl[:open+1])
		tmpl = tmpl[open+1:]
	}
}

// placeholder returns the value of the placeholder name for e, and
// whether name is a placeholder.
func placeholder(name string, e Event) (string, bool) {
	switch name {
	case "event":
		return e.Name, true
	case "time":
		return e.Time.UTC().Format(time.RFC3339), true
	case "mount":
		return e.Mount, true
	case "message":
		return e.Message, true
	}
	if !slices.Contains(EventFieldNames(), name) {
		return "", false
	}
	for _, f := range e.Fields {
		if f.Name == name {
			return f.Value, true
		}
	}
	return "", true
}
