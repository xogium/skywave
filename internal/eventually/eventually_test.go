// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package eventually

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestTrueWaits(t *testing.T) {
	var calls atomic.Int32
	True(t, time.Second, "the third call", func() bool { return calls.Add(1) >= 3 })
	if n := calls.Load(); n != 3 {
		t.Errorf("cond was called %d times, want 3", n)
	}
}

// recorder records a failure instead of stopping the test.
type recorder struct {
	testing.TB
	failed string
}

func (r *recorder) Helper() {}

func (r *recorder) Fatalf(format string, args ...any) {
	r.failed = fmt.Sprintf(format, args...)
	panic(r)
}

func TestTrueTimesOut(t *testing.T) {
	r := &recorder{TB: t}
	func() {
		defer func() {
			if p := recover(); p != nil && p != any(r) {
				panic(p)
			}
		}()
		True(r, 10*time.Millisecond, "nothing", func() bool { return false })
	}()
	if !strings.Contains(r.failed, "nothing") {
		t.Errorf("the failure %q does not name what was awaited", r.failed)
	}
}
