// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package observe

import (
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"sync/atomic"
)

// counterShards spreads a Counter over this many cache lines, so that
// listeners adding to it at once rarely touch the same one.
const counterShards = 16

// Counter is a monotonic count that many goroutines add to. The zero
// Counter is ready to use.
type Counter struct {
	shards [counterShards]struct {
		n atomic.Uint64
		// The padding keeps each shard on its own 64-byte cache line.
		_ [56]byte
	}
}

// Add adds n to the counter. hint chooses a shard; callers pass
// something that differs between goroutines, such as a listener's ID.
func (c *Counter) Add(hint uint64, n uint64) { c.shards[hint%counterShards].n.Add(n) }

// Value returns the sum of every addition so far.
func (c *Counter) Value() uint64 {
	var sum uint64
	for i := range c.shards {
		sum += c.shards[i].n.Load()
	}
	return sum
}

// Reasons a listener is refused, the values of the reason label of
// skywave_listener_refusals_total.
const (
	RefusedAddress     = "address"
	RefusedLogin       = "login"
	RefusedLink        = "link"
	RefusedWebhook     = "webhook"
	RefusedUnavailable = "unavailable"
	RefusedLimit       = "limit"
)

// refusalReasons lists the reasons in the order they are exposed.
var refusalReasons = []string{RefusedAddress, RefusedLogin, RefusedLink, RefusedWebhook, RefusedUnavailable, RefusedLimit}

// Counters are the server-wide counts that /metrics exposes. The zero
// Counters is ready to use.
type Counters struct {
	// ListenerSentBytes counts the bytes written to listeners, response
	// heads included.
	ListenerSentBytes Counter
	// ListenerConnections counts the listeners admitted to a stream.
	ListenerConnections atomic.Uint64
	// refusals counts refused listeners by reason, in the order of
	// refusalReasons.
	refusals [6]atomic.Uint64
	// SourceReceivedBytes counts the bytes read from sources.
	SourceReceivedBytes atomic.Uint64
	// SourceConnections counts the sources attached to a mount.
	SourceConnections atomic.Uint64
	// TLSHandshakeFailures counts TLS connections closed because their
	// handshake failed or did not finish in time.
	TLSHandshakeFailures atomic.Uint64
	// ReloadsApplied and ReloadsRejected count configuration reloads.
	ReloadsApplied, ReloadsRejected atomic.Uint64
	// ConnectionsRefusedFileLimit and ConnectionsRefusedPerAddress count
	// connections closed at once because the cap from the open-file
	// limit, or server.max_connections_per_address, was reached.
	ConnectionsRefusedFileLimit, ConnectionsRefusedPerAddress atomic.Uint64
	// ConnectionsRefusedHandshakes counts HTTP/3 connections refused
	// because too many handshakes were under way.
	ConnectionsRefusedHandshakes atomic.Uint64
	// AcceptErrors counts the failures to accept a connection.
	AcceptErrors atomic.Uint64
	// WebhookBusy counts listeners refused because the webhook requests
	// allowed at once were all under way.
	WebhookBusy atomic.Uint64
}

// RefuseListener counts a listener refused for reason, one of the
// Refused constants.
func (c *Counters) RefuseListener(reason string) {
	for i, r := range refusalReasons {
		if r == reason {
			c.refusals[i].Add(1)
			return
		}
	}
}

// Write writes the counters to w in the Prometheus text format.
func (c *Counters) Write(w *MetricWriter) {
	w.Counter("skywave_listener_sent_bytes_total", "Bytes written to listeners, response heads included.", nil, float64(c.ListenerSentBytes.Value()))
	w.Counter("skywave_listener_connections_total", "Listeners admitted to a stream.", nil, float64(c.ListenerConnections.Load()))
	for i, r := range refusalReasons {
		w.Counter("skywave_listener_refusals_total", "Listeners refused, by reason.", []Label{{"reason", r}}, float64(c.refusals[i].Load()))
	}
	w.Counter("skywave_source_received_bytes_total", "Bytes read from sources.", nil, float64(c.SourceReceivedBytes.Load()))
	w.Counter("skywave_source_connections_total", "Sources attached to a mount.", nil, float64(c.SourceConnections.Load()))
	w.Counter("skywave_tls_handshake_failures_total", "TLS connections closed because their handshake failed or did not finish in time.", nil, float64(c.TLSHandshakeFailures.Load()))
	w.Counter("skywave_reloads_total", "Configuration reloads, by result.", []Label{{"result", "applied"}}, float64(c.ReloadsApplied.Load()))
	w.Counter("skywave_reloads_total", "Configuration reloads, by result.", []Label{{"result", "rejected"}}, float64(c.ReloadsRejected.Load()))
	w.Counter("skywave_connection_refusals_total", "Connections closed at once because a connection cap was reached, by cap.", []Label{{"reason", "open_file_limit"}}, float64(c.ConnectionsRefusedFileLimit.Load()))
	w.Counter("skywave_connection_refusals_total", "Connections closed at once because a connection cap was reached, by cap.", []Label{{"reason", "per_address"}}, float64(c.ConnectionsRefusedPerAddress.Load()))
	w.Counter("skywave_connection_refusals_total", "Connections closed at once because a connection cap was reached, by cap.", []Label{{"reason", "http3_handshakes"}}, float64(c.ConnectionsRefusedHandshakes.Load()))
	w.Counter("skywave_accept_errors_total", "Failures to accept a connection on a listening address.", nil, float64(c.AcceptErrors.Load()))
	w.Counter("skywave_listener_webhook_busy_total", "Listeners refused because every webhook request allowed at once was under way.", nil, float64(c.WebhookBusy.Load()))
	w.Counter("skywave_log_lines_suppressed_total", "Log lines left out because their kind was logged too often for one address group.", nil, float64(suppressedLines.Load()))
}

// Label is one label of a sample.
type Label struct {
	Name, Value string
}

// MetricContentType is the Content-Type of the Prometheus text
// exposition format, version 0.0.4.
const MetricContentType = "text/plain; version=0.0.4; charset=utf-8"

// MetricWriter writes samples in the Prometheus text exposition format.
// The samples of one metric must be written one after another; HELP and
// TYPE lines are written before the first. The first write error is
// kept and returned by Err, and later writes do nothing.
type MetricWriter struct {
	w    io.Writer
	last string
	err  error
	buf  []byte
}

// NewMetricWriter returns a MetricWriter writing to w.
func NewMetricWriter(w io.Writer) *MetricWriter { return &MetricWriter{w: w} }

// Err returns the first error writing failed with, or nil.
func (m *MetricWriter) Err() error { return m.err }

// Gauge writes a sample of the gauge name.
func (m *MetricWriter) Gauge(name, help string, labels []Label, v float64) {
	m.sample(name, "gauge", help, labels, v)
}

// Counter writes a sample of the counter name, whose name ends in _total.
func (m *MetricWriter) Counter(name, help string, labels []Label, v float64) {
	m.sample(name, "counter", help, labels, v)
}

func (m *MetricWriter) sample(name, kind, help string, labels []Label, v float64) {
	if m.err != nil {
		return
	}
	b := m.buf[:0]
	if name != m.last {
		b = append(b, "# HELP "...)
		b = append(b, name...)
		b = append(b, ' ')
		b = appendEscaped(b, help, false)
		b = append(b, "\n# TYPE "...)
		b = append(b, name...)
		b = append(b, ' ')
		b = append(b, kind...)
		b = append(b, '\n')
		m.last = name
	}
	b = append(b, name...)
	if len(labels) > 0 {
		b = append(b, '{')
		for i, l := range labels {
			if i > 0 {
				b = append(b, ',')
			}
			b = append(b, l.Name...)
			b = append(b, `="`...)
			b = appendEscaped(b, l.Value, true)
			b = append(b, '"')
		}
		b = append(b, '}')
	}
	b = append(b, ' ')
	b = appendValue(b, v)
	b = append(b, '\n')
	m.buf = b
	if _, err := m.w.Write(b); err != nil {
		m.err = fmt.Errorf("writing the metrics failed: %w", err)
	}
}

// appendEscaped appends s with backslashes and line feeds escaped, and
// double quotes too in a label value, as the format requires.
func appendEscaped(b []byte, s string, quote bool) []byte {
	if !strings.ContainsAny(s, "\\\n\"") {
		return append(b, s...)
	}
	for i := range len(s) {
		switch c := s[i]; {
		case c == '\\':
			b = append(b, `\\`...)
		case c == '\n':
			b = append(b, `\n`...)
		case c == '"' && quote:
			b = append(b, `\"`...)
		default:
			b = append(b, c)
		}
	}
	return b
}

// appendValue appends v as the format writes numbers.
func appendValue(b []byte, v float64) []byte {
	switch {
	case math.IsNaN(v):
		return append(b, "NaN"...)
	case math.IsInf(v, 1):
		return append(b, "+Inf"...)
	case math.IsInf(v, -1):
		return append(b, "-Inf"...)
	}
	return strconv.AppendFloat(b, v, 'g', -1, 64)
}
