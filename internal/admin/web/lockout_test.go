// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package web

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/state"
)

// TestLockoutsReserve checks that codes reserved with begin count
// toward a lock before they are checked, that cancel releases one
// without counting it, and that a right code forgets the wrong ones.
func TestLockoutsReserve(t *testing.T) {
	l := newLockouts()
	now := time.Unix(1_000_000, 0)
	for i := range lockAfter {
		if d, busy := l.begin("r", now); d > 0 || busy {
			t.Fatalf("reservation %d refused: locked %v, busy %v", i+1, d, busy)
		}
	}
	if _, busy := l.begin("r", now); !busy {
		t.Fatalf("a reservation beyond %d codes being checked was allowed", lockAfter)
	}
	l.cancel("r")
	if _, busy := l.begin("r", now); busy {
		t.Fatal("a canceled reservation still counted")
	}
	for i := range lockAfter - 1 {
		if d := l.end("r", now, true); d != 0 {
			t.Fatalf("wrong code %d locked the account for %v", i+1, d)
		}
	}
	if d := l.end("r", now, true); d != lockFirst {
		t.Fatalf("the wrong code that completes %d locked for %v, want %v", lockAfter, d, lockFirst)
	}
	if d, _ := l.begin("r", now); d != lockFirst {
		t.Errorf("a reservation during the lock got %v, want the lock's %v", d, lockFirst)
	}
	later := now.Add(lockFirst)
	if d, busy := l.begin("r", later); d > 0 || busy {
		t.Fatalf("a reservation after the lock was refused: locked %v, busy %v", d, busy)
	}
	l.end("r", later, false)
	if len(l.m) != 0 {
		t.Errorf("a right code left %d entries behind", len(l.m))
	}
}

// TestLockoutsForget checks that wrong codes and locks are forgotten
// lockForget after the last wrong code or lock, and not before.
func TestLockoutsForget(t *testing.T) {
	l := newLockouts()
	now := time.Unix(1_000_000, 0)
	wrong := func(n int) time.Duration {
		var d time.Duration
		for range n {
			d = l.fail("r", now)
		}
		return d
	}
	wrong(lockAfter - 1)
	now = now.Add(lockForget - time.Second)
	if d := wrong(1); d != lockFirst {
		t.Fatalf("a wrong code within %v of the others locked for %v, want %v", lockForget, d, lockFirst)
	}
	// The second lock, within lockForget of the first, lasts twice as long.
	now = now.Add(lockFirst)
	if d := wrong(lockAfter); d != 2*lockFirst {
		t.Fatalf("the second lock lasted %v, want %v", d, 2*lockFirst)
	}
	// Once lockForget has passed since that lock ended, both the wrong
	// codes and the locks are forgotten.
	now = now.Add(2*lockFirst + lockForget)
	if d := wrong(lockAfter - 1); d != 0 {
		t.Fatalf("wrong codes after a quiet %v locked for %v", lockForget, d)
	}
	now = now.Add(lockForget)
	if d := wrong(lockAfter - 1); d != 0 {
		t.Fatalf("%d wrong codes %v apart locked for %v", 2*(lockAfter-1), lockForget, d)
	}
	if d := wrong(1); d != lockFirst {
		t.Errorf("a lock after the locks were forgotten lasted %v, want %v", d, lockFirst)
	}
}

// heldCode starts a POST of code to the code page with cookie, from
// remote, holding
// back the body's last byte. It returns a function that waits until
// the page has read the rest of the body, or answered without reading
// it; one that sends the last byte; and one that returns the status the
// page answered.
func heldCode(f *fixture, cookie *http.Cookie, remote, code string) (ready, release func(), status func() int) {
	pr, pw := io.Pipe()
	r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, CodePath, pr)
	r.RemoteAddr = remote
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	body := "code=" + code
	r.ContentLength = int64(len(body))
	r.AddCookie(cookie)
	got := make(chan int, 1)
	go func() {
		w := httptest.NewRecorder()
		f.h.ServeCode(w, r)
		// A page that answered without reading the body leaves the
		// writes below nobody to read them.
		_ = pr.Close() // A pipe's Close returns no error.
		got <- w.Code
	}()
	wrote := make(chan struct{})
	go func() {
		defer close(wrote)
		_, _ = pw.Write([]byte(body[:len(body)-1])) // Fails only once the page answered.
	}()
	ready = func() { <-wrote }
	release = func() {
		ready()
		_, _ = pw.Write([]byte(body[len(body)-1:])) // Fails only once the page answered.
		_ = pw.Close()                              // A pipe's Close returns no error.
	}
	return ready, release, func() int { return <-got }
}

// TestCodesHeldOpenCountTogether checks that holding many code requests
// open past the refusal checks, then sending their last bytes together,
// gets no more than lockAfter codes checked against the secret: the
// rest are refused, and the account is locked.
func TestCodesHeldOpenCountTogether(t *testing.T) {
	f := newFixture(t, true)
	f.withState(t, false)
	f.enroll(t, f.signIn(t, "admin", "admin-pw", ""))
	f.clock.add(30 * time.Second)
	pending := f.startSignIn(t, "admin", "admin-pw", "")

	const n = 50
	releases := make([]func(), n)
	statuses := make([]func() int, n)
	for i := range n {
		var ready func()
		ready, releases[i], statuses[i] = heldCode(f, pending, f.remote, "000000")
		ready() // The request is past the checks made before the body.
	}
	var wg sync.WaitGroup
	for _, release := range releases {
		wg.Go(release)
	}
	wg.Wait()
	var checked, refused atomic.Int64
	for _, status := range statuses {
		switch got := status(); got {
		case http.StatusUnauthorized:
			checked.Add(1)
		case http.StatusTooManyRequests:
			refused.Add(1)
		default:
			t.Errorf("a held wrong code got status %d, want 401 or 429", got)
		}
	}
	if checked.Load() > lockAfter {
		t.Errorf("%d of %d held wrong codes were checked, want at most %d", checked.Load(), n, lockAfter)
	}
	if checked.Load()+refused.Load() != n {
		t.Errorf("%d checked and %d refused of %d", checked.Load(), refused.Load(), n)
	}
	if d := f.h.locks.locked(state.AdminRole, f.clock.now()); d == 0 && checked.Load() == lockAfter {
		t.Errorf("%d wrong codes were checked but the account is not locked", lockAfter)
	}
}

// TestHeldRightCodeAfterLock checks that a right code whose request was
// held open while wrong codes locked the account does not sign in once
// it arrives.
func TestHeldRightCodeAfterLock(t *testing.T) {
	f := newFixture(t, true)
	f.withState(t, false)
	secret, _, _ := f.enroll(t, f.signIn(t, "admin", "admin-pw", ""))
	f.clock.add(30 * time.Second)
	pending := f.startSignIn(t, "admin", "admin-pw", "")

	rightReady, releaseRight, rightStatus := heldCode(f, pending, f.remote, f.code(secret, 0))
	rightReady() // The right code is past the checks made before the body.
	// Each wrong code comes from an address of its own, as from an
	// attacker with several, so that only the account's lock applies.
	for i := range lockAfter {
		_, release, status := heldCode(f, pending, fmt.Sprintf("192.0.2.%d:40000", 100+i), "000000")
		release()
		if got := status(); got != http.StatusUnauthorized {
			t.Fatalf("a wrong code got status %d, want 401", got)
		}
	}
	if f.h.locks.locked(state.AdminRole, f.clock.now()) == 0 {
		t.Fatalf("%d wrong codes did not lock the account", lockAfter)
	}
	releaseRight()
	if got := rightStatus(); got == http.StatusSeeOther {
		t.Errorf("a right code held open while the account locked signed in (status %d)", got)
	}
}
