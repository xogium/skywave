// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package pump

import (
	"bytes"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/observe"
)

// eventLog records the events it receives.
type eventLog struct {
	mu     sync.Mutex
	events []observe.Event
}

func (l *eventLog) Emit(e observe.Event) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, e)
}

// get returns the events received so far.
func (l *eventLog) get() []observe.Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]observe.Event(nil), l.events...)
}

// field returns the value of e's field name.
func field(e observe.Event, name string) string {
	for _, f := range e.Fields {
		if f.Name == name {
			return f.Value
		}
	}
	return ""
}

func TestReportDrift(t *testing.T) {
	var logs bytes.Buffer
	events := &eventLog{}
	st := &streamer{log: slog.New(slog.NewTextHandler(&logs, nil)), driftLimit: 500, events: events, mount: "/live", remote: "192.0.2.1:5000"}
	st.reportDrift(800, 0, false)
	if logs.Len() != 0 {
		t.Errorf("a drift without an estimate was logged: %s", logs.String())
	}
	st.reportDrift(650, 12*time.Millisecond, true)
	if !strings.Contains(logs.String(), "it sends audio faster than real time, about 2.3 seconds per hour.") ||
		!strings.Contains(logs.String(), "id=SW-SOURCE-DRIFT drift_ppm=650 drift_warning_ppm=500 jitter=12ms") {
		t.Errorf("a drift of 650 ppm was logged as:\n%s", logs.String())
	}
	if got := events.get(); len(got) != 1 || got[0].Name != observe.EventSourceDrift || got[0].Mount != "/live" ||
		field(got[0], "remote") != "192.0.2.1:5000" || field(got[0], "drift_ppm") != "650" || field(got[0], "jitter") != "12ms" ||
		!strings.Contains(got[0].Message, "about 2.3 seconds per hour") {
		t.Errorf("a drift of 650 ppm sent the events %+v", got)
	}
	logs.Reset()
	st.reportDrift(700, 0, true)
	st.reportDrift(450, 0, true) // Above four fifths of the limit.
	if logs.Len() != 0 {
		t.Errorf("a drift that stayed high was logged again: %s", logs.String())
	}
	st.reportDrift(300, 0, true)
	if !strings.Contains(logs.String(), "back within drift_warning_ppm") {
		t.Errorf("the return within the limit was not logged: %s", logs.String())
	}
	logs.Reset()
	st.reportDrift(-900, 0, true)
	if !strings.Contains(logs.String(), "it sends audio slower than real time, about 3.2 seconds per hour.") {
		t.Errorf("a slow clock was logged as:\n%s", logs.String())
	}
}

func TestTagsBlockYear(t *testing.T) {
	for date, want := range map[string]string{"1997-05-20": "1997", "2001": "2001", "97": "", "c. 1997": "", "": ""} {
		b, err := tagsBlock(codec.Tags{Title: "T", Date: date})
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		for _, f := range b.Fields() {
			if f.Name == "year" {
				got = f.Value
			}
		}
		if got != want {
			t.Errorf("DATE=%q gave year %q, want %q", date, got, want)
		}
	}
}
