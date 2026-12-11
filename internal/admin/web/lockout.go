// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package web

import (
	"sync"
	"time"
)

// Lockout of an account's TOTP after wrong codes.
const (
	// lockAfter is how many wrong codes in a row lock an account's TOTP.
	lockAfter = 5
	// lockFirst is how long the first lock lasts; each further lock
	// lasts twice as long as the one before, up to lockMax.
	lockFirst = 15 * time.Minute
	lockMax   = 24 * time.Hour
	// lockForget is how long after its last wrong code, or the end of
	// its last lock, an account's wrong codes and locks are forgotten,
	// so that occasional typos never add up to a lock. It is as long as
	// the longest lock, so that waiting it out gains a guesser no more
	// codes than the locks allow.
	lockForget = lockMax
)

// lockouts counts wrong TOTP and recovery codes per account. A right
// password clears the address backoff, so without this anyone who knew
// the password could try codes without end. A code is reserved with
// begin before it is checked and counted with end after, so that codes
// checked at the same time count together: however many requests arrive
// at once, no more than lockAfter codes are checked before a lock.
type lockouts struct {
	mu sync.Mutex
	m  map[string]*lockout
}

// lockout is one account's wrong codes.
type lockout struct {
	// wrong counts wrong codes since the last lock or right code.
	wrong int
	// locks counts the locks since the last right code.
	locks int
	until time.Time
	// last is when the last wrong code was counted.
	last time.Time
	// checking counts the codes reserved with begin and not yet ended.
	checking int
}

func newLockouts() *lockouts { return &lockouts{m: make(map[string]*lockout)} }

// locked returns how long role's TOTP stays locked at now, or 0.
func (l *lockouts) locked(role string, now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if lo, ok := l.m[role]; ok && now.Before(lo.until) {
		return lo.until.Sub(now)
	}
	return 0
}

// begin reserves the check of one code for role at now. It returns how
// long role is still locked, when it is, or reports busy when the codes
// being checked, counted as if wrong, would reach a lock; otherwise the
// code may be checked, and end must be called once it has been.
func (l *lockouts) begin(role string, now time.Time) (locked time.Duration, busy bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	lo := l.get(role)
	if now.Before(lo.until) {
		return lo.until.Sub(now), false
	}
	lo.decay(now)
	if lo.wrong+lo.checking >= lockAfter {
		return 0, true
	}
	lo.checking++
	return 0, false
}

// end ends a check begin reserved for role, counting a wrong code when
// wrong is set or forgetting role's wrong codes otherwise. It returns
// how long role is now locked, or 0 when this code did not lock it.
func (l *lockouts) end(role string, now time.Time, wrong bool) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	lo := l.get(role)
	lo.checking = max(lo.checking-1, 0)
	if !wrong {
		lo.wrong, lo.locks, lo.until, lo.last = 0, 0, time.Time{}, time.Time{}
		l.forget(role, lo)
		return 0
	}
	return lo.count(now)
}

// cancel ends a check begin reserved for role without counting it, for
// a code that could not be checked.
func (l *lockouts) cancel(role string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if lo, ok := l.m[role]; ok {
		lo.checking = max(lo.checking-1, 0)
		l.forget(role, lo)
	}
}

// get returns role's entry, adding one. l.mu is held.
func (l *lockouts) get(role string) *lockout {
	lo, ok := l.m[role]
	if !ok {
		lo = &lockout{}
		l.m[role] = lo
	}
	return lo
}

// forget removes role's entry lo when it holds nothing. l.mu is held.
func (l *lockouts) forget(role string, lo *lockout) {
	if lo.wrong == 0 && lo.locks == 0 && lo.checking == 0 {
		delete(l.m, role)
	}
}

// fail counts a wrong code for role at now and returns how long role is
// now locked, or 0 when this code did not lock it.
func (l *lockouts) fail(role string, now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.get(role).count(now)
}

// count counts a wrong code at now and returns how long the account is
// now locked, or 0 when this code did not lock it. The lockouts' mu is
// held.
func (lo *lockout) count(now time.Time) time.Duration {
	lo.decay(now)
	lo.last = now
	lo.wrong++
	if lo.wrong < lockAfter {
		return 0
	}
	lo.wrong = 0
	lo.locks++
	d := lockMax
	if lo.locks <= 7 {
		d = min(lockFirst<<(lo.locks-1), lockMax)
	}
	lo.until = now.Add(d)
	return d
}

// decay forgets the wrong codes and locks when lockForget has passed
// since the last wrong code and the end of the last lock. The lockouts'
// mu is held.
func (lo *lockout) decay(now time.Time) {
	quiet := lo.last
	if lo.until.After(quiet) {
		quiet = lo.until
	}
	if !quiet.IsZero() && now.Sub(quiet) >= lockForget {
		lo.wrong, lo.locks, lo.until, lo.last = 0, 0, time.Time{}, time.Time{}
	}
}

// succeed forgets role's wrong codes.
func (l *lockouts) succeed(role string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if lo, ok := l.m[role]; ok {
		lo.wrong, lo.locks, lo.until, lo.last = 0, 0, time.Time{}, time.Time{}
		l.forget(role, lo)
	}
}
