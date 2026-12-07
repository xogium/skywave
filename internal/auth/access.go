// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package auth

import "net/netip"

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
}

// NewAccess returns an Access that lets in only addresses in allow, or
// every address when allow is empty, except addresses in deny. When
// users is not nil, a listener must also log in as one of them.
func NewAccess(allow, deny []netip.Prefix, users Users) *Access {
	a := &Access{allow: allow, deny: deny, users: users}
	for _, h := range users {
		a.decoy = h
		break
	}
	return a
}

// Restricted reports whether a listener must prove who it is, beyond
// passing the address lists.
func (a *Access) Restricted() bool { return a.users != nil }

// HasUsers reports whether listeners may log in with an account.
func (a *Access) HasUsers() bool { return a.users != nil }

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
