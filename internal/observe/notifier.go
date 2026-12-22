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
	"net"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// Delivery limits of event webhooks.
const (
	// EventQueue is how many events wait for one webhook at most; when
	// it is full, the oldest is dropped.
	EventQueue = 256
	// EventTimeout bounds one request to a webhook.
	EventTimeout = 5 * time.Second
	// eventLifetime is how long after it happened an event is still
	// tried again; one that waited longer for its turn is sent once.
	eventLifetime = 10 * time.Minute
	// eventRetry is the wait before the first retry, doubled for each
	// later one up to eventMaxRetry.
	eventRetry    = time.Second
	eventMaxRetry = time.Minute
	// eventWarnAfter is how many failures in a row a webhook may have
	// before a warning says that its events are late.
	eventWarnAfter = 3
	// maxEventAnswer is the most of an answer's body read, so that the
	// connection can be reused.
	maxEventAnswer = 64 << 10
)

// WebhookTarget is one event webhook's settings.
type WebhookTarget struct {
	// URL receives a POST request for each event.
	URL string
	// Events names the events sent; empty sends every event.
	Events []string
	// Headers are added to every request.
	Headers map[string]string
}

func (w WebhookTarget) equal(o WebhookTarget) bool {
	return w.URL == o.URL && slices.Equal(w.Events, o.Events) && maps.Equal(w.Headers, o.Headers)
}

func (w WebhookTarget) wants(name string) bool {
	return len(w.Events) == 0 || slices.Contains(w.Events, name)
}

// Notifier sends events to event webhooks, each from its own queue and
// goroutine, so that Emit never waits for the network.
type Notifier struct {
	log    *slog.Logger
	client *http.Client
	// retry is the wait before the first retry, and lifetime how long an
	// event is tried.
	retry, lifetime time.Duration
	// hurry is closed by Flush, so that retries no longer wait longer
	// than retry.
	hurry     chan struct{}
	hurryOnce sync.Once
	// sent, failed and dropped count the events of every webhook by what
	// became of them.
	sent, failed, dropped atomic.Uint64

	mu      sync.Mutex
	ctx     context.Context
	targets []*target
	wg      sync.WaitGroup
}

// target is one webhook with its queue.
type target struct {
	WebhookTarget
	// index is the webhook's position in the configuration, from 1, for
	// log lines, which never show the URL. Set changes it on a reload
	// while the webhook's goroutine logs it, so it is atomic.
	index  atomic.Int64
	cancel context.CancelFunc
	wake   chan struct{}

	mu      sync.Mutex
	queue   []queued
	dropped int
	// busy is set while an event taken from the queue is being sent.
	busy bool

	// failures counts the failures since the webhook last accepted an
	// event. Only the webhook's goroutine uses it.
	failures int
}

// queued is an event waiting for a webhook since at.
type queued struct {
	Event
	at time.Time
}

// NewNotifier returns a Notifier that logs failures to log. It sends
// nothing until Start. dial, when set, opens its connections, and
// requests then go to the webhook's own address, never through a proxy
// named in the environment, so that dial judges the address a request
// reaches rather than a proxy's.
func NewNotifier(log *slog.Logger, dial func(ctx context.Context, network, address string) (net.Conn, error)) *Notifier {
	client := &http.Client{
		Timeout: EventTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	if dial != nil {
		if base, ok := http.DefaultTransport.(*http.Transport); ok {
			tr := base.Clone()
			tr.Proxy = nil
			tr.DialContext = dial
			client.Transport = tr
		} else {
			client.Transport = &http.Transport{DialContext: dial}
		}
	}
	return &Notifier{log: log, retry: eventRetry, lifetime: eventLifetime, hurry: make(chan struct{}), client: client}
}

// refusedDestination is the error of a connection refused for the
// address it would reach, as netx.DestinationError is.
type refusedDestination interface {
	error
	DestinationRefused()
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
		t.index.Store(int64(i + 1))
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
	now := time.Now()
	if e.Time.IsZero() {
		e.Time = now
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
			n.dropped.Add(1)
		}
		t.queue = append(t.queue, queued{e, now})
		t.mu.Unlock()
		select {
		case t.wake <- struct{}{}:
		default:
		}
	}
}

// Flush waits until every queue is empty and no event is being sent,
// or until ctx ends. It is for the shutdown: from then on, a failed
// request is tried again without the longer waits.
func (n *Notifier) Flush(ctx context.Context) {
	n.hurryOnce.Do(func() { close(n.hurry) })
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

// Write writes the counts of events to w in the Prometheus text format.
func (n *Notifier) Write(w *MetricWriter) {
	for _, c := range []struct {
		result string
		n      *atomic.Uint64
	}{{"sent", &n.sent}, {"failed", &n.failed}, {"dropped", &n.dropped}} {
		w.Counter("skywave_event_webhook_events_total", "Events for event webhooks, by what became of them.", []Label{{"result", c.result}}, float64(c.n.Load()))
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
				ID("SW-EVENT-DROPPED"), "webhook", t.index.Load(), "dropped", dropped, "queue", EventQueue)
		}
		n.send(ctx, t, e)
	}
}

// statusError is an answer of a webhook that is not a success.
type statusError int

func (s statusError) Error() string {
	return fmt.Sprintf("the webhook answered with status %d", int(s))
}

// lasting reports whether err is an answer that trying again would not
// change: a redirect, which is not followed, or a request refused for
// what it is rather than for when it came.
func lasting(err error) bool {
	var s statusError
	return errors.As(err, &s) && s >= 300 && s < 500 && s != http.StatusRequestTimeout && s != http.StatusTooManyRequests
}

// send delivers e to t, retrying a failure until n.lifetime after e was
// queued, and logs the outcome.
func (n *Notifier) send(ctx context.Context, t *target, e queued) {
	body, err := eventJSON(e.Event)
	if err != nil {
		n.failed.Add(1)
		n.log.Warn("An event could not be written for an event webhook, so it was given up.",
			ID("SW-EVENT-WEBHOOK-FAILED"), "webhook", t.index.Load(), "event", e.Name, "mount", e.Mount, "error", err)
		return
	}
	wait := n.retry
	attempt := 1
	for ; ; attempt++ {
		if err = n.post(ctx, t, body); err == nil {
			n.sent.Add(1)
			if t.failures >= eventWarnAfter {
				n.log.Info("An event webhook accepts events again.", "webhook", t.index.Load(), "failures", t.failures)
			}
			t.failures = 0
			n.log.Debug("An event was sent to an event webhook.", "webhook", t.index.Load(), "event", e.Name, "mount", e.Mount)
			return
		}
		var refused refusedDestination
		if errors.As(err, &refused) {
			// Trying again would reach the same address.
			n.failed.Add(1)
			n.log.Warn("Skywave refused to connect to an address of this machine or of a private network; server.allow_private_destinations set to true allows it.",
				ID("SW-DESTINATION-REFUSED"), "webhook", t.index.Load(), "event", e.Name, "mount", e.Mount, "error", refused)
			return
		}
		if ctx.Err() != nil {
			return
		}
		left := n.lifetime - time.Since(e.at)
		if lasting(err) || left <= 0 {
			break
		}
		if t.failures++; t.failures == eventWarnAfter {
			n.log.Warn("An event webhook keeps failing, so its events are late; Skywave tries each one again for 10 minutes.",
				ID("SW-EVENT-WEBHOOK-RETRYING"), "webhook", t.index.Load(), "event", e.Name, "mount", e.Mount, "failures", t.failures, "error", err)
		}
		if !n.pause(ctx, min(wait, left)) {
			return
		}
		wait = min(2*wait, eventMaxRetry)
	}
	n.failed.Add(1)
	n.log.Warn("An event could not be sent to an event webhook, so it was given up.",
		ID("SW-EVENT-WEBHOOK-FAILED"), "webhook", t.index.Load(), "event", e.Name, "mount", e.Mount, "attempts", attempt, "error", err)
}

// pause waits for d, or for n.retry at most once Flush was called, and
// reports false when ctx ended first.
func (n *Notifier) pause(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	case <-n.hurry:
	}
	timer.Reset(min(d, n.retry))
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// post sends one request to t.
func (n *Notifier) post(ctx context.Context, t *target, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.URL, bytes.NewReader(body))
	if err != nil {
		return errors.New("the request could not be made")
	}
	req.Header.Set("Content-Type", "application/json")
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
		return statusError(resp.StatusCode)
	}
	return nil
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
