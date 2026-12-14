// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package auth

import (
	"net/netip"
	"net/url"
	"time"
)

// Access decides which listeners may play a mount. The zero Access lets
// everyone in.
type Access struct {
	allow, deny []netip.Prefix
	// users holds the listener accounts, or is nil when the mount has
	// no users file.
	users Users
	// decoy is a hash that a login with an unknown user name is checked
	// against, so that it takes as long as one with a known name.
	decoy *Hash
	// urlKey signs the URLs that let listeners in, or is nil when the
	// mount has no key file.
	urlKey []byte
	// webhook is the URL asked about each listener, or empty.
	webhook string
}

// Methods are the ways a mount lets listeners prove who they are,
// beyond its address lists. A nil field turns its method off.
type Methods struct {
	// Users holds the accounts listeners may log in as.
	Users Users
	// URLKey signs the URLs that let listeners in.
	URLKey []byte
	// Webhook is the URL asked about each listener; empty turns it off.
	Webhook string
}

// NewAccess returns an Access that lets in only addresses in allow, or
// every address when allow is empty, except addresses in deny. When any
// of methods is set, a listener must also pass one of them.
func NewAccess(allow, deny []netip.Prefix, methods Methods) *Access {
	a := &Access{allow: allow, deny: deny, users: methods.Users, urlKey: methods.URLKey, webhook: methods.Webhook}
	a.decoy = decoyFor(methods.Users)
	return a
}

// decoyFor returns the hash that unknown user names are checked
// against: one with the costs most of users' hashes have, so that a
// wrong name takes as long as a wrong password for most accounts, and
// with the highest costs among those equally common. It is chosen the
// same way whatever the order of the map, or nil when users is empty.
func decoyFor(users Users) *Hash {
	counts := make(map[Params]int)
	for _, h := range users {
		counts[h.Params()]++
	}
	var decoy *Hash
	for _, h := range users {
		if decoy == nil || better(h, decoy, counts) {
			decoy = h
		}
	}
	return decoy
}

// better reports whether h makes a better decoy than cur: its costs are
// more common, or as common and higher, or, all else equal, its text
// sorts first.
func better(h, cur *Hash, counts map[Params]int) bool {
	hp, cp := h.Params(), cur.Params()
	if counts[hp] != counts[cp] {
		return counts[hp] > counts[cp]
	}
	hc := uint64(hp.Memory) * uint64(hp.Time) * uint64(hp.Threads)
	cc := uint64(cp.Memory) * uint64(cp.Time) * uint64(cp.Threads)
	if hc != cc {
		return hc > cc
	}
	return h.String() < cur.String()
}

// Restricted reports whether a listener must prove who it is, beyond
// passing the address lists.
func (a *Access) Restricted() bool { return a.users != nil || a.urlKey != nil || a.webhook != "" }

// Open reports whether anyone may play the mount, whoever and wherever
// they are, so that a shared cache may keep what listeners get and give
// it to others.
func (a *Access) Open() bool { return !a.Restricted() && len(a.allow) == 0 && len(a.deny) == 0 }

// Webhook returns the URL asked about each listener, or an empty string
// when the mount has none.
func (a *Access) Webhook() string { return a.webhook }

// HasUsers reports whether listeners may log in with an account.
func (a *Access) HasUsers() bool { return a.users != nil }

// CheckURL checks the signature that query carries for the mount at
// mountPath. Without a key file every query is URLUnsigned.
func (a *Access) CheckURL(mountPath string, query url.Values, now time.Time) URLCheck {
	if a.urlKey == nil {
		return URLUnsigned
	}
	return CheckURL(a.urlKey, mountPath, query, now)
}

// noUser is a user name that no request can carry, because Basic
// authentication ends the name at the first colon.
const noUser = ":"

// UserCheck returns the user name and hash that the listener login
// named user is checked against. An unknown name gets a user name that
// never matches and a real hash, so its check costs as much as a known
// one; when there are no accounts at all, hash is nil.
func (a *Access) UserCheck(user string) (name string, hash *Hash) {
	if h, ok := a.users[user]; ok {
		return user, h
	}
	return noUser, a.decoy
}

// AllowsAddr reports whether a listener from addr passes the address
// lists. An address that is not known, the zero Addr, passes only when
// neither list is set.
func (a *Access) AllowsAddr(addr netip.Addr) bool {
	if len(a.allow) == 0 && len(a.deny) == 0 {
		return true
	}
	if !addr.IsValid() {
		return false
	}
	addr = addr.Unmap()
	for _, p := range a.deny {
		if p.Contains(addr) {
			return false
		}
	}
	if len(a.allow) == 0 {
		return true
	}
	for _, p := range a.allow {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}
