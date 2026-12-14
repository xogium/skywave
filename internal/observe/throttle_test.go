// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package observe

import (
	"bytes"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestThrottleHandler(t *testing.T) {
	var buf bytes.Buffer
	h := NewThrottleHandler(NewTextHandler(&buf, nil))
	now := time.Unix(1_000_000, 0)
	h.(*throttleHandler).t.now = func() time.Time { return now }
	log := slog.New(h)
	before := suppressedLines.Load()
	for range 20 {
		log.Warn("refused", ID("SW-METRICS-REFUSED"), "remote", "192.0.2.1:4000")
		log.With("remote", "[2001:db8::1]:5000").Warn("refused", ID("SW-METRICS-REFUSED"))
		log.Warn("refused", ID("SW-METRICS-REFUSED"), "remote", "[2001:db8::2]:5000") // Same /64.
		log.Warn("not throttled", ID("SW-SOURCE-CONNECTED"), "remote", "192.0.2.1:4000")
	}
	out := buf.String()
	if n := strings.Count(out, `remote=192.0.2.1:4000`) - strings.Count(out, "not throttled"); n != ThrottleLines {
		t.Errorf("one IPv4 address got %d throttled lines, want %d", n, ThrottleLines)
	}
	if n := strings.Count(out, "remote=[2001:db8::"); n != ThrottleLines {
		t.Errorf("one IPv6 /64 got %d lines, want %d", n, ThrottleLines)
	}
	if n := strings.Count(out, "not throttled"); n != 20 {
		t.Errorf("an ID that is not throttled was written %d times, want 20", n)
	}
	if strings.Contains(out, SuppressedKey) {
		t.Errorf("a line carries a count before any line was written after the ones left out:\n%s", out)
	}
	// The /64 sent 40 lines and the IPv4 address 20, each with
	// ThrottleLines written.
	if n, want := suppressedLines.Load()-before, uint64(40-ThrottleLines+20-ThrottleLines); n != want {
		t.Errorf("counted %d lines left out, want %d", n, want)
	}
	buf.Reset()
	now = now.Add(ThrottleWindow)
	log.Warn("refused", ID("SW-METRICS-REFUSED"), "remote", "192.0.2.1:4000")
	if want := fmt.Sprintf("%s=%d", SuppressedKey, 20-ThrottleLines); !strings.Contains(buf.String(), want) {
		t.Errorf("the first line of a new window lacks %s:\n%s", want, buf.String())
	}
}

func TestThrottleBounded(t *testing.T) {
	th := &throttle{counts: make(map[throttleKey]*throttleCount), now: time.Now}
	for i := range maxThrottleKeys + 100 {
		a := netip.AddrFrom4([4]byte{10, byte(i >> 16), byte(i >> 8), byte(i)})
		for range ThrottleLines + 1 {
			th.allow("SW-METRICS-REFUSED", a)
		}
	}
	if n := len(th.counts); n > maxThrottleKeys+1 {
		t.Errorf("%d keys are remembered, want at most %d", n, maxThrottleKeys+1)
	}
	if ok, _ := th.allow("SW-METRICS-REFUSED", netip.MustParseAddr("192.0.2.99")); ok {
		t.Error("a new address past the bound was not counted with the others")
	}
}

// TestThrottleForgets checks that a table filled by addresses that never
// come back has room for others once their windows have ended, and that
// the number of lines left out for them is not lost.
func TestThrottleForgets(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	th := &throttle{counts: make(map[throttleKey]*throttleCount), now: func() time.Time { return now }}
	for i := range maxThrottleKeys {
		for range ThrottleLines + 1 {
			th.allow("SW-METRICS-REFUSED", netip.AddrFrom4([4]byte{10, 0, byte(i >> 8), byte(i)}))
		}
	}
	now = now.Add(ThrottleWindow)
	for i := range 100 {
		if ok, _ := th.allow("SW-METRICS-REFUSED", netip.AddrFrom4([4]byte{192, 0, 2, byte(i)})); !ok {
			t.Fatalf("the first line of new address %d was left out, with %d addresses remembered", i, len(th.counts))
		}
	}
	if _, suppressed := th.allow("SW-METRICS-REFUSED", netip.Addr{}); suppressed != maxThrottleKeys {
		t.Errorf("the next line without an address says that %d were left out, want %d", suppressed, maxThrottleKeys)
	}
}

// TestThrottledIDsDocumented checks that docs/troubleshooting.md lists
// exactly the throttled message IDs.
func TestThrottledIDsDocumented(t *testing.T) {
	data, err := os.ReadFile("../../docs/troubleshooting.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(data)
	start := strings.Index(doc, "## Lines left out of the log")
	if start < 0 {
		t.Fatal(`docs/troubleshooting.md has no "## Lines left out of the log" section`)
	}
	section := doc[start:]
	if end := strings.Index(section[3:], "\n## "); end >= 0 {
		section = section[:end+3]
	}
	listed := map[string]bool{}
	for _, id := range regexp.MustCompile(`SW-[A-Z0-9-]*[A-Z0-9]`).FindAllString(section, -1) {
		listed[id] = true
	}
	for id := range throttledIDs {
		if !listed[id] {
			t.Errorf("%s is throttled but not listed in the section", id)
		}
	}
	for id := range listed {
		if !throttledIDs[id] {
			t.Errorf("%s is listed in the section but not throttled", id)
		}
	}
}
