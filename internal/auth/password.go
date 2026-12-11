// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package auth hashes and verifies passwords with argon2id.
//
// Hashes are stored as PHC strings:
//
//	$argon2id$v=19$m=65536,t=3,p=4$<salt>$<key>
//
// where m is the memory in KiB, t the number of passes, p the number of
// lanes, and salt and key are unpadded standard base64.
package auth

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/argon2"
)

// Params are argon2id cost parameters.
type Params struct {
	// Memory is the memory cost in KiB.
	Memory uint32
	// Time is the number of passes over the memory.
	Time uint32
	// Threads is the number of lanes.
	Threads uint8
	// SaltLen and KeyLen are the salt and derived key lengths in bytes.
	SaltLen, KeyLen uint32
}

// DefaultParams returns the second recommended option of RFC 9106
// section 4: 64 MiB of memory, 3 passes and 4 lanes, with a 16-byte salt
// and a 32-byte key.
func DefaultParams() Params {
	return Params{Memory: 64 * 1024, Time: 3, Threads: 4, SaltLen: 16, KeyLen: 32}
}

// Bounds accepted when making or parsing a hash, so that a hash string
// cannot ask for unbounded memory or time.
const (
	// MaxMemory is the largest memory cost, in KiB: 1 GiB.
	MaxMemory = 1 << 20
	// MaxTime is the largest number of passes.
	MaxTime = 64
	// MinMemoryPerThread is the smallest memory cost per lane, in KiB,
	// that argon2 allows.
	MinMemoryPerThread = 8

	minSaltLen = 8
	maxSaltLen = 64
	minKeyLen  = 16
	maxKeyLen  = 64
)

// Hash is a parsed argon2id password hash.
type Hash struct {
	params Params
	salt   []byte
	key    []byte
}

// ErrMalformedHash is wrapped by every error ParseHash returns.
var ErrMalformedHash = errors.New("not an argon2id hash in PHC format")

// HashPassword derives a hash of password with params and a salt read
// from random, and returns it as a PHC string.
func HashPassword(password []byte, params Params, random io.Reader) (string, error) {
	if err := params.check(); err != nil {
		return "", err
	}
	salt := make([]byte, params.SaltLen)
	if _, err := io.ReadFull(random, salt); err != nil {
		return "", fmt.Errorf("could not read random bytes for the salt: %w", err)
	}
	h := &Hash{params: params, salt: salt}
	h.key = h.derive(password)
	return h.String(), nil
}

// ParseHash parses a PHC string produced by HashPassword or by another
// argon2id implementation using the same format.
func ParseHash(s string) (*Hash, error) {
	fail := func(format string, args ...any) (*Hash, error) {
		return nil, fmt.Errorf("%w: %s", ErrMalformedHash, fmt.Sprintf(format, args...))
	}
	fields := strings.Split(s, "$")
	if len(fields) != 6 || fields[0] != "" {
		return fail("expected six fields separated by $")
	}
	if fields[1] != "argon2id" {
		return fail("the algorithm is %q, not argon2id", fields[1])
	}
	if fields[2] != "v=19" {
		return fail("the version is %q, not v=19", fields[2])
	}
	var p Params
	parts := strings.Split(fields[3], ",")
	if len(parts) != 3 {
		return fail("expected the parameters m, t and p")
	}
	for i, want := range []string{"m=", "t=", "p="} {
		value, ok := strings.CutPrefix(parts[i], want)
		if !ok {
			return fail("expected the parameter %s at position %d", strings.TrimSuffix(want, "="), i+1)
		}
		n, err := strconv.ParseUint(value, 10, 32)
		if err != nil || value != strconv.FormatUint(n, 10) {
			return fail("the parameter %s is not a plain decimal number", strings.TrimSuffix(want, "="))
		}
		switch i {
		case 0:
			p.Memory = uint32(n)
		case 1:
			p.Time = uint32(n)
		case 2:
			if n > 255 {
				return fail("p is %d, more than 255", n)
			}
			p.Threads = uint8(n)
		}
	}
	salt, err := decodeBase64(fields[4])
	if err != nil {
		return fail("the salt is not unpadded base64")
	}
	key, err := decodeBase64(fields[5])
	if err != nil {
		return fail("the key is not unpadded base64")
	}
	if len(salt) > maxSaltLen || len(key) > maxKeyLen {
		return fail("the salt or key is longer than %d bytes", max(maxSaltLen, maxKeyLen))
	}
	p.SaltLen, p.KeyLen = uint32(len(salt)), uint32(len(key)) //nolint:gosec // Both lengths were bounded just above.
	if err := p.check(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrMalformedHash, err)
	}
	return &Hash{params: p, salt: salt, key: key}, nil
}

// decodeBase64 decodes unpadded standard base64, rejecting every byte
// outside the alphabet. The standard decoder skips carriage returns and
// newlines, which would let two different strings parse to one hash.
func decodeBase64(s string) ([]byte, error) {
	for i := range len(s) {
		if !isBase64Byte(s[i]) {
			return nil, fmt.Errorf("byte %d is not in the base64 alphabet", i)
		}
	}
	return base64.RawStdEncoding.Strict().DecodeString(s)
}

// isBase64Byte reports whether c belongs to the standard base64 alphabet.
func isBase64Byte(c byte) bool {
	switch {
	case 'A' <= c && c <= 'Z', 'a' <= c && c <= 'z', '0' <= c && c <= '9':
		return true
	}
	return c == '+' || c == '/'
}

// check reports whether p lies within the accepted bounds.
func (p Params) check() error {
	switch {
	case p.Threads < 1:
		return errors.New("p must be at least 1")
	case p.Memory < MinMemoryPerThread*uint32(p.Threads) || p.Memory > MaxMemory:
		return fmt.Errorf("m must be between 8 times p and %d KiB, but it is %d", MaxMemory, p.Memory)
	case p.Time < 1 || p.Time > MaxTime:
		return fmt.Errorf("t must be between 1 and %d, but it is %d", MaxTime, p.Time)
	case p.SaltLen < minSaltLen || p.SaltLen > maxSaltLen:
		return fmt.Errorf("the salt must be %d to %d bytes, but it is %d", minSaltLen, maxSaltLen, p.SaltLen)
	case p.KeyLen < minKeyLen || p.KeyLen > maxKeyLen:
		return fmt.Errorf("the key must be %d to %d bytes, but it is %d", minKeyLen, maxKeyLen, p.KeyLen)
	}
	return nil
}

// Params returns the cost parameters of h.
func (h *Hash) Params() Params {
	return h.params
}

// String formats h as a PHC string.
func (h *Hash) String() string {
	enc := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s",
		h.params.Memory, h.params.Time, h.params.Threads, enc.EncodeToString(h.salt), enc.EncodeToString(h.key))
}

// Verify reports whether password matches h, comparing in constant time.
// It costs as much memory and time as h's parameters say; use a Verifier
// to bound how many run at once.
func (h *Hash) Verify(password []byte) bool {
	return subtle.ConstantTimeCompare(h.derive(password), h.key) == 1
}

func (h *Hash) derive(password []byte) []byte {
	return argon2.IDKey(password, h.salt, h.params.Time, h.params.Memory, h.params.Threads, h.params.KeyLen)
}

// Verifier bounds the number of password verifications running at once,
// since each one holds the hash's full memory cost, backs off addresses
// that fail too often, and remembers recent successes.
type Verifier struct {
	slots   chan struct{}
	backoff *backoff
	memory  *memory
	// now is the clock; tests replace it.
	now func() time.Time
	// waiting, when set by a test, is called when Authenticate starts
	// waiting for a slot.
	waiting func()
	// collect returns freed memory to the operating system, and reclaim
	// frees it for reuse without returning it; tests replace them.
	collect func()
	reclaim func()
}

// NewVerifier returns a Verifier running at most n verifications at once.
func NewVerifier(n int) *Verifier {
	now := time.Now()
	return &Verifier{slots: make(chan struct{}, max(n, 1)), backoff: newBackoff(now), memory: newMemory(now), now: time.Now, collect: debug.FreeOSMemory, reclaim: runtime.GC}
}

// Forget drops every remembered success, so that the next request from
// each source is checked with argon2id again. Remembered successes are
// already ignored once their mount's hash changes; this is for dropping
// them all at once, such as when the configuration is replaced.
func (v *Verifier) Forget() {
	v.memory.forget()
}

// Verify waits for a free slot, then reports whether password matches h.
// It returns ctx's error if ctx ends while waiting.
func (v *Verifier) Verify(ctx context.Context, h *Hash, password []byte) (bool, error) {
	if err := v.acquire(ctx); err != nil {
		return false, err
	}
	defer v.finish()
	return h.Verify(password), nil
}

// acquire waits for a free verification slot, or returns an error if ctx
// ends first.
func (v *Verifier) acquire(ctx context.Context) error {
	select {
	case v.slots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("gave up waiting to verify a password: %w", context.Cause(ctx))
	}
}

// release frees a slot taken by acquire.
func (v *Verifier) release() { <-v.slots }

// finish frees a slot taken by acquire once a hash has been derived in
// it, and reclaims the hash's memory. Each derivation allocates its
// hash's whole memory cost, 64 MiB with the default parameters, and
// leaves it as garbage. The garbage collector paces itself on the
// largest heap it has seen, so without this one login lets the
// streaming garbage that follows grow the process by several times its
// live data before the next collection, and the memory stays resident
// long after.
//
// The memory is freed by a collection before the slot is, so that a
// derivation waiting for the slot, as when every source logs in at once
// after a restart, reuses it instead of taking as much again from the
// operating system: the process then holds about as many derivations'
// memory as run at once, instead of one more for each login of the
// burst. When no other derivation is running afterwards, the memory is
// also returned to the operating system.
func (v *Verifier) finish() {
	v.reclaim()
	v.release()
	if len(v.slots) == 0 {
		v.collect()
	}
}

// Probe returns once it has taken the locks of the address backoff and
// of the remembered checks, which every password check takes, and
// released them, which shows that nothing holds them.
func (v *Verifier) Probe() {
	v.backoff.size()
	v.memory.mu.Lock()
	defer v.memory.mu.Unlock()
}
