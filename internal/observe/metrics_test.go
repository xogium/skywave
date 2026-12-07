// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package observe

import (
	"errors"
	"math"
	"strings"
	"sync"
	"testing"
)

func TestMetricWriter(t *testing.T) {
	var b strings.Builder
	m := NewMetricWriter(&b)
	m.Gauge("test_listeners", "Listeners, with a \\ and\na line feed.", []Label{{"mount", `/a"b\c` + "\n"}}, 3)
	m.Gauge("test_listeners", "Listeners, with a \\ and\na line feed.", []Label{{"mount", "/b"}, {"kind", "x"}}, 0.5)
	m.Counter("test_bytes_total", "Bytes.", nil, 1e21)
	m.Gauge("test_odd", "Odd values.", nil, math.NaN())
	m.Gauge("test_odd", "Odd values.", nil, math.Inf(1))
	m.Gauge("test_odd", "Odd values.", nil, math.Inf(-1))
	want := `# HELP test_listeners Listeners, with a \\ and\na line feed.
# TYPE test_listeners gauge
test_listeners{mount="/a\"b\\c\n"} 3
test_listeners{mount="/b",kind="x"} 0.5
# HELP test_bytes_total Bytes.
# TYPE test_bytes_total counter
test_bytes_total 1e+21
# HELP test_odd Odd values.
# TYPE test_odd gauge
test_odd NaN
test_odd +Inf
test_odd -Inf
`
	if b.String() != want {
		t.Errorf("output:\n%s\nwant:\n%s", b.String(), want)
	}
	if m.Err() != nil {
		t.Error(m.Err())
	}
}

type failingWriter struct{ calls int }

func (f *failingWriter) Write([]byte) (int, error) {
	f.calls++
	return 0, errors.New("gone")
}

func TestMetricWriterKeepsFirstError(t *testing.T) {
	f := &failingWriter{}
	m := NewMetricWriter(f)
	m.Gauge("a", "A.", nil, 1)
	m.Gauge("b", "B.", nil, 1)
	if m.Err() == nil || f.calls != 1 {
		t.Errorf("Err = %v after %d writes; want an error after one", m.Err(), f.calls)
	}
}

func TestCounters(t *testing.T) {
	var c Counters
	var wg sync.WaitGroup
	for i := range uint64(32) {
		wg.Go(func() {
			for range 1000 {
				c.ListenerSentBytes.Add(i, 2)
			}
		})
	}
	wg.Wait()
	c.RefuseListener(RefusedLink)
	c.RefuseListener(RefusedLink)
	c.RefuseListener("nonsense")
	c.ReloadsRejected.Add(1)
	var b strings.Builder
	c.Write(NewMetricWriter(&b))
	for _, want := range []string{
		"skywave_listener_sent_bytes_total 64000\n",
		`skywave_listener_refusals_total{reason="link"} 2` + "\n",
		`skywave_listener_refusals_total{reason="address"} 0` + "\n",
		`skywave_reloads_total{result="rejected"} 1` + "\n",
		`skywave_reloads_total{result="applied"} 0` + "\n",
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("the counters lack %q:\n%s", want, b.String())
		}
	}
	if n := strings.Count(b.String(), "# TYPE skywave_listener_refusals_total counter"); n != 1 {
		t.Errorf("the refusals have %d TYPE lines, want 1", n)
	}
}
