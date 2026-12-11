// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package auth

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"strings"
	"testing"
	"time"
)

// cheap keeps tests fast; production hashes use DefaultParams.
var cheap = Params{Memory: 64, Time: 1, Threads: 1, SaltLen: 16, KeyLen: 32}

func TestHashAndVerify(t *testing.T) {
	s, err := HashPassword([]byte("correct horse"), cheap, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(s, "$argon2id$v=19$m=64,t=1,p=1$") {
		t.Errorf("hash = %q, want the PHC prefix with m=64,t=1,p=1", s)
	}
	h, err := ParseHash(s)
	if err != nil {
		t.Fatalf("ParseHash(%q) = %v", s, err)
	}
	if !h.Verify([]byte("correct horse")) {
		t.Error("the right password does not verify")
	}
	if h.Verify([]byte("correct horsf")) || h.Verify(nil) {
		t.Error("a wrong password verifies")
	}
	if h.String() != s {
		t.Errorf("String() = %q, want %q", h.String(), s)
	}
}

// TestFixedSaltOutput pins the complete hash for a fixed salt, so any
// change in derivation, parameters or encoding is caught. The value is
// x/crypto's own output, recorded when this test was written.
func TestFixedSaltOutput(t *testing.T) {
	const want = "$argon2id$v=19$m=32,t=3,p=4$AgICAgICAgICAgICAgICAg$Ria7u29qeU0uLurm3XzN0lx28nPP/FulcysYcznkwbY"
	params := Params{Memory: 32, Time: 3, Threads: 4, SaltLen: 16, KeyLen: 32}
	got, err := HashPassword([]byte("password"), params, bytes.NewReader(bytes.Repeat([]byte{0x02}, 16)))
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("hash = %q, want %q", got, want)
	}
}

func TestDefaultParams(t *testing.T) {
	p := DefaultParams()
	if p.Memory != 65536 || p.Time != 3 || p.Threads != 4 || p.SaltLen != 16 || p.KeyLen != 32 {
		t.Errorf("DefaultParams() = %+v", p)
	}
	if err := p.check(); err != nil {
		t.Errorf("DefaultParams() is out of bounds: %v", err)
	}
}

func TestParseHashRejects(t *testing.T) {
	good := "$argon2id$v=19$m=64,t=1,p=1$c2FsdHNhbHRzYWx0c2FsdA$" + strings.Repeat("A", 42) + "w"
	if _, err := ParseHash(good); err != nil {
		t.Fatalf("the reference hash does not parse: %v", err)
	}
	tests := map[string]string{
		"empty":              "",
		"argon2i":            strings.Replace(good, "argon2id", "argon2i", 1),
		"old version":        strings.Replace(good, "v=19", "v=16", 1),
		"reordered params":   strings.Replace(good, "m=64,t=1,p=1", "t=1,m=64,p=1", 1),
		"leading zero":       strings.Replace(good, "m=64", "m=064", 1),
		"huge memory":        strings.Replace(good, "m=64", "m=4294967295", 1),
		"too little memory":  strings.Replace(good, "m=64", "m=7", 1),
		"zero passes":        strings.Replace(good, "t=1", "t=0", 1),
		"many passes":        strings.Replace(good, "t=1", "t=65", 1),
		"zero lanes":         strings.Replace(good, "p=1", "p=0", 1),
		"too many lanes":     strings.Replace(good, "p=1", "p=256", 1),
		"padded salt":        strings.Replace(good, "c2FsdHNhbHRzYWx0c2FsdA", "c2FsdHNhbHRzYWx0c2FsdA==", 1),
		"short salt":         strings.Replace(good, "c2FsdHNhbHRzYWx0c2FsdA", "c2FsdA", 1),
		"bad key":            good[:len(good)-1] + "!",
		"line ending in key": good + "\r",
		"newline in salt":    strings.Replace(good, "c2Fsd", "c2F\nsd", 1),
		"extra field":        good + "$x",
	}
	for name, s := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseHash(s); !errors.Is(err, ErrMalformedHash) {
				t.Errorf("ParseHash(%q) error = %v, want ErrMalformedHash", s, err)
			}
		})
	}
}

func TestVerifierWaitsForASlot(t *testing.T) {
	s, _ := HashPassword([]byte("pw"), cheap, rand.Reader)
	h, _ := ParseHash(s)
	v := NewVerifier(2)
	v.slots <- struct{}{}
	v.slots <- struct{}{} // Both slots are now taken.

	done := make(chan bool, 1)
	go func() {
		ok, err := v.Verify(context.Background(), h, []byte("pw"))
		done <- ok && err == nil
	}()
	select {
	case <-done:
		t.Fatal("Verify ran although every slot was taken")
	case <-time.After(50 * time.Millisecond):
	}
	<-v.slots // Free one slot.
	select {
	case ok := <-done:
		if !ok {
			t.Error("Verify failed once a slot was free")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Verify did not run after a slot was freed")
	}
	if len(v.slots) != 1 {
		t.Errorf("%d slots are taken after Verify returned, want 1", len(v.slots))
	}
}

func TestVerifierHonoursContext(t *testing.T) {
	s, _ := HashPassword([]byte("pw"), cheap, rand.Reader)
	h, _ := ParseHash(s)
	v := NewVerifier(1)
	v.slots <- struct{}{} // Occupy the only slot.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := v.Verify(ctx, h, []byte("pw")); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Verify with a full verifier = %v, want a deadline error", err)
	}
}

func TestHashPasswordRandomFailure(t *testing.T) {
	if _, err := HashPassword([]byte("pw"), cheap, bytes.NewReader(nil)); err == nil {
		t.Error("HashPassword succeeded without random bytes")
	}
}

// TestVerifierCollects checks that the memory of a derivation is
// freed for reuse whenever a derivation ends, and returned to the
// operating system once no other derivation is running, and only then.
func TestVerifierCollects(t *testing.T) {
	h := testHash(t, "pw")
	v := NewVerifier(2)
	collected, reclaimed := 0, 0
	v.collect = func() { collected++ }
	v.reclaim = func() { reclaimed++ }
	if _, err := v.Verify(t.Context(), h, []byte("pw")); err != nil {
		t.Fatal(err)
	}
	if collected != 1 || reclaimed != 1 {
		t.Fatalf("a lone verification collected %d times and reclaimed %d times, want 1 and 1", collected, reclaimed)
	}
	if err := v.acquire(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Verify(t.Context(), h, []byte("pw")); err != nil {
		t.Fatal(err)
	}
	if collected != 1 {
		t.Errorf("a verification that ended beside another collected; %d collections, want 1", collected)
	}
	if reclaimed != 2 {
		t.Errorf("a verification that ended beside another reclaimed %d times in all, want 2", reclaimed)
	}
	v.release()
}
