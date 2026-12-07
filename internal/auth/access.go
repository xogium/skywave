// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package auth

import "net/netip"

// Access decides which listeners may play a mount. The zero Access lets
// everyone in.
type Access struct {
	allow, deny []netip.Prefix
}

// NewAccess returns an Access that lets in only addresses in allow, or
// every address when allow is empty, except addresses in deny.
func NewAccess(allow, deny []netip.Prefix) *Access {
	return &Access{allow: allow, deny: deny}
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
