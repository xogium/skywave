// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package web

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/netip"
	"sync"
	"time"

	"github.com/xogium/skywave/internal/keys"
)

const (
	// maxKeyBody is the largest JSON body a ceremony accepts. A
	// browser's answer is a few kilobytes at most.
	maxKeyBody = 64 << 10
	// ceremonyLifetime is how long a started ceremony may be finished.
	ceremonyLifetime = 5 * time.Minute
	// maxCeremonies is how many ceremonies of each kind are kept at
	// once: those of a session, and passkey sign-ins, which anyone may
	// start. Starting one more of a kind drops the oldest of that kind,
	// so that passkey sign-ins can never crowd out a session's.
	maxCeremonies = 1000
	// maxPerSession and maxPerAccount are how many ceremonies one
	// session, and the sessions of one account together, may have
	// started at once; starting one more drops their oldest, so that
	// one account, such as a source user's, cannot crowd out another
	// account's ceremony however many it starts.
	maxPerSession = 4
	maxPerAccount = 16
	// maxPasskeysPerAddress is how many passkey sign-ins one address
	// group may have started at once; starting one more drops its
	// oldest, so that one client cannot crowd out others' sign-ins.
	maxPasskeysPerAddress = 16
)

// purpose is what a ceremony is for.
type purpose int

const (
	purposeRegister purpose = iota + 1
	purposeSecondStep
	purposePasskey
	// purposeConfirm confirms a key before a second step is added.
	purposeConfirm
)

// pending is a WebAuthn ceremony started and not yet finished.
type pending struct {
	purpose  purpose
	ceremony keys.Ceremony
	// owner is the SHA-256 of the session token that started it, or
	// zero for a passkey sign-in, which has no session yet.
	owner [sha256.Size]byte
	// account is the role of the session that started it, empty for a
	// passkey sign-in.
	account string
	// passkey is set when a registration adds a passkey.
	passkey bool
	// group is the address group that started a passkey sign-in, or
	// the zero Prefix.
	group netip.Prefix
	at    time.Time
}

// anonymous reports whether p is a passkey sign-in, which has no
// session.
func (p *pending) anonymous() bool { return p.owner == [sha256.Size]byte{} }

// ceremonies holds the pending ceremonies by the SHA-256 of their IDs.
// An ID is used once: taking it removes it, right or wrong.
type ceremonies struct {
	mu sync.Mutex
	m  map[[sha256.Size]byte]*pending
	// owned and anonymous count the ceremonies of sessions and the
	// passkey sign-ins in m, and groups the passkey sign-ins of each
	// address group that has any.
	owned, anonymous int
	groups           map[netip.Prefix]int
	now              func() time.Time
}

func newCeremonies(now func() time.Time) *ceremonies {
	return &ceremonies{m: make(map[[sha256.Size]byte]*pending), groups: make(map[netip.Prefix]int), now: now}
}

// remove deletes the ceremony under key, which m holds, and uncounts
// it. c.mu is held.
func (c *ceremonies) remove(key [sha256.Size]byte) {
	p := c.m[key]
	delete(c.m, key)
	if !p.anonymous() {
		c.owned--
		return
	}
	c.anonymous--
	if p.group.IsValid() {
		if c.groups[p.group]--; c.groups[p.group] <= 0 {
			delete(c.groups, p.group)
		}
	}
}

// full reports whether c holds maxCeremonies passkey sign-ins, when
// anon is true, or ceremonies of sessions otherwise. c.mu is held.
func (c *ceremonies) full(anon bool) bool {
	if anon {
		return c.anonymous >= maxCeremonies
	}
	return c.owned >= maxCeremonies
}

// evictOldest removes the oldest ceremony for which match is true, if
// any. c.mu is held.
func (c *ceremonies) evictOldest(match func(*pending) bool) {
	var oldest [sha256.Size]byte
	found := false
	for k, v := range c.m {
		if match(v) && (!found || v.at.Before(c.m[oldest].at)) {
			oldest, found = k, true
		}
	}
	if found {
		c.remove(oldest)
	}
}

// limit drops the oldest ceremony for which match is true when there
// are most of them already. c.mu is held.
func (c *ceremonies) limit(match func(*pending) bool, most int) {
	n := 0
	for _, v := range c.m {
		if match(v) {
			n++
		}
	}
	if n >= most {
		c.evictOldest(match)
	}
}

// start keeps p and returns its new ID. A ceremony of a session must
// name its account.
func (c *ceremonies) start(p *pending) (string, error) {
	raw := make([]byte, tokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("making a ceremony ID: %w", err)
	}
	id := base64.RawURLEncoding.EncodeToString(raw)
	now := c.now()
	p.at = now
	c.mu.Lock()
	defer c.mu.Unlock()
	anon := p.anonymous()
	if anon && p.group.IsValid() && c.groups[p.group] >= maxPasskeysPerAddress {
		c.evictOldest(func(v *pending) bool { return v.anonymous() && v.group == p.group })
	}
	if !anon {
		if p.account == "" {
			return "", errors.New("a ceremony of a session was started without its account")
		}
		c.limit(func(v *pending) bool { return v.owner == p.owner }, maxPerSession)
		c.limit(func(v *pending) bool { return !v.anonymous() && v.account == p.account }, maxPerAccount)
	}
	if c.full(anon) {
		for k, v := range c.m {
			if now.Sub(v.at) >= ceremonyLifetime {
				c.remove(k)
			}
		}
		if c.full(anon) {
			c.evictOldest(func(v *pending) bool { return v.anonymous() == anon })
		}
	}
	c.m[sha256.Sum256([]byte(id))] = p
	if !anon {
		c.owned++
	} else {
		c.anonymous++
		if p.group.IsValid() {
			c.groups[p.group]++
		}
	}
	return id, nil
}

// take removes and returns the ceremony with id, when it is for want,
// belongs to owner and has not expired.
func (c *ceremonies) take(id string, want purpose, owner [sha256.Size]byte) (*pending, bool) {
	key := sha256.Sum256([]byte(id))
	c.mu.Lock()
	defer c.mu.Unlock()
	p, ok := c.m[key]
	if !ok {
		return nil, false
	}
	c.remove(key)
	if p.purpose != want || p.owner != owner || c.now().Sub(p.at) >= ceremonyLifetime {
		return nil, false
	}
	return p, true
}

// ownerOf returns the owner of ceremonies started by the session with
// token.
func ownerOf(token string) [sha256.Size]byte { return sha256.Sum256([]byte(token)) }
