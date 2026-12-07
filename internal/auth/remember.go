// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"hash"
	"sync"
	"time"
)

// Limits of remembered successful checks. They are fixed rather than
// configurable: the lifetime bounds how long a memory dump of Skywave
// would hold something faster to test guesses against than argon2id,
// and the size bounds memory.
const (
	// rememberFor is how long after an argon2id check a success is
	// remembered. Matches do not extend it.
	rememberFor = 15 * time.Minute
	// rememberSize is the most successes remembered at once.
	rememberSize = 1024
)

// rememberKey identifies a remembered success: one per mount and user
// name.
type rememberKey struct {
	mount, user string
}

// remembered is a success: an HMAC of the credentials, never the
// password itself, the hash they were checked against, and when the
// entry expires, as an offset from the table's creation on the monotonic
// clock.
type remembered struct {
	mac     [sha256.Size]byte
	hash    *Hash
	expires time.Duration
}

// memory remembers successful checks for rememberFor, so that a source
// that sends the same credentials again, as encoders do with every
// metadata update, is not checked with argon2id each time. The HMAC key
// is random, made when the table is, and never leaves memory. The mutex
// is only held for map operations; HMACs are computed outside it.
type memory struct {
	key [32]byte

	mu      sync.Mutex
	start   time.Time
	entries map[rememberKey]remembered
}

// newMemory returns an empty table with a new random key.
func newMemory(now time.Time) *memory {
	m := &memory{start: now, entries: make(map[rememberKey]remembered)}
	if _, err := rand.Read(m.key[:]); err != nil {
		// crypto/rand.Read is documented never to return an error; without
		// randomness from the operating system nothing here is safe.
		panic("crypto/rand failed to supply a key for remembered logins: " + err.Error())
	}
	return m
}

// mac returns the HMAC-SHA256 of mount, user and password under m's key.
// Each field is preceded by its length, so that no two different triples
// give the same input.
func (m *memory) mac(mount, user, password string) [sha256.Size]byte {
	h := hmac.New(sha256.New, m.key[:])
	for _, field := range []string{mount, user, password} {
		writeField(h, field)
	}
	var out [sha256.Size]byte
	h.Sum(out[:0])
	return out
}

// writeField writes s to h, preceded by its length.
func writeField(h hash.Hash, s string) {
	var n [8]byte
	binary.BigEndian.PutUint64(n[:], uint64(len(s)))
	// Writes to a hash.Hash never return an error.
	h.Write(n[:])
	h.Write([]byte(s))
}

// match reports whether a success with these credentials against h is
// remembered for mount and has not expired. An expired entry, or one for
// a different hash, is dropped.
func (m *memory) match(mount, user, password string, h *Hash, now time.Time) bool {
	k := rememberKey{mount: mount, user: user}
	at := now.Sub(m.start)
	m.mu.Lock()
	e, ok := m.entries[k]
	if ok && (at >= e.expires || !e.hash.equal(h)) {
		delete(m.entries, k)
		ok = false
	}
	m.mu.Unlock()
	if !ok {
		return false
	}
	mac := m.mac(mount, user, password)
	return hmac.Equal(mac[:], e.mac[:])
}

// remember records a successful check of these credentials against h for
// mount. When the table is full, the entry that expires soonest makes
// room.
func (m *memory) remember(mount, user, password string, h *Hash, now time.Time) {
	e := remembered{mac: m.mac(mount, user, password), hash: h, expires: now.Sub(m.start) + rememberFor}
	k := rememberKey{mount: mount, user: user}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.entries[k]; !ok && len(m.entries) >= rememberSize {
		m.evict()
	}
	m.entries[k] = e
}

// evict removes the entry that expires soonest. The caller holds m.mu.
func (m *memory) evict() {
	var soonest rememberKey
	var at time.Duration
	first := true
	for k, e := range m.entries {
		if first || e.expires < at {
			soonest, at, first = k, e.expires, false
		}
	}
	delete(m.entries, soonest)
}

// forget drops every remembered success.
func (m *memory) forget() {
	m.mu.Lock()
	defer m.mu.Unlock()
	clear(m.entries)
}

// size returns the number of remembered successes.
func (m *memory) size() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.entries)
}

// equal reports whether h and o are the same hash: the same costs, salt
// and key.
func (h *Hash) equal(o *Hash) bool {
	if h == o {
		return true
	}
	if h == nil || o == nil || h.params != o.params {
		return false
	}
	return subtle.ConstantTimeCompare(h.salt, o.salt) == 1 && subtle.ConstantTimeCompare(h.key, o.key) == 1
}
