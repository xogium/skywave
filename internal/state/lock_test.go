// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package state

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// TestStoresUpdateInTurn checks that two stores of one directory, as
// the server and a command such as skywave reset-two-step each open,
// never lose each other's changes: every update starts from the other's
// last write.
func TestStoresUpdateInTurn(t *testing.T) {
	dir := t.TempDir()
	a, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.UpdateTOTP(AdminRole, func(*TOTP) (*TOTP, bool, error) { return newTOTP(t), true, nil }); err != nil {
		t.Fatal(err)
	}
	const each = 25
	var wg sync.WaitGroup
	errs := make(chan error, 2*each)
	for _, s := range []*Store{a, b} {
		wg.Go(func() {
			for range each {
				errs <- s.UpdateTOTP(AdminRole, func(cur *TOTP) (*TOTP, bool, error) {
					cur.LastStep++
					return cur, true, nil
				})
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	c, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.TOTP(AdminRole)
	if err != nil {
		t.Fatal(err)
	}
	if got.LastStep != 2*each {
		t.Errorf("after %d updates from two stores, the file counts %d: updates were lost", 2*each, got.LastStep)
	}
}

// TestOpenMakesNothing checks that opening a store, and resetting a
// role in one, leave a missing state directory missing, and that the
// first update makes it.
func TestOpenMakesNothing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if hadTOTP, hadKeys, err := s.ResetTwoStep(AdminRole); hadTOTP || hadKeys || err != nil {
		t.Errorf("ResetTwoStep without a state directory = %v, %v, %v", hadTOTP, hadKeys, err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Open or ResetTwoStep made the state directory: %v", err)
	}
	if err := s.UpdateTOTP(AdminRole, func(*TOTP) (*TOTP, bool, error) { return newTOTP(t), true, nil }); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		t.Errorf("the first update did not make the state directory: %v", err)
	}
}

// TestUpdateWaitsForLock checks that an update waits while another
// process holds the state file's lock, and then goes ahead.
func TestUpdateWaitsForLock(t *testing.T) {
	dir := t.TempDir()
	a, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := a.lock()
	if err != nil {
		t.Fatal(err)
	}
	const hold = 200 * time.Millisecond
	released := make(chan error, 1)
	go func() {
		time.Sleep(hold)
		released <- unlock()
	}()
	start := time.Now()
	if err := b.UpdateTOTP(AdminRole, func(*TOTP) (*TOTP, bool, error) { return newTOTP(t), true, nil }); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d < hold {
		t.Errorf("the update went ahead after %s while the lock was held for %s", d, hold)
	}
	if err := <-released; err != nil {
		t.Errorf("releasing the lock failed: %v", err)
	}
}
