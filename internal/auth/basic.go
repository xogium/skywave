// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package auth

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/netip"
	"time"

	"github.com/xogium/skywave/internal/observe"
)

// authTimeout bounds the wait for a free password verification in
// Authenticate.
const authTimeout = 10 * time.Second

// Errors CheckBasic returns for credentials that do not match.
var (
	// ErrNoCredentials means the request has no Basic Authorization
	// header.
	ErrNoCredentials = errors.New("the request has no user name and password")
	// ErrWrongCredentials means the user name or the password is wrong.
	ErrWrongCredentials = errors.New("the user name or password is wrong")
)

// CheckBasic checks the HTTP Basic credentials of r against user and
// the password hash h. It returns nil if both match, ErrNoCredentials or
// ErrWrongCredentials if they do not, and Verify's error if the password
// could not be checked before ctx ended. The password is verified even
// when the user name is wrong, so the time a refusal takes does not
// reveal which part was wrong.
func (v *Verifier) CheckBasic(ctx context.Context, r *http.Request, user string, h *Hash) error {
	gotUser, password, ok := r.BasicAuth()
	if !ok {
		return ErrNoCredentials
	}
	match, err := v.Verify(ctx, h, []byte(password))
	if err != nil {
		return err
	}
	if !match || gotUser != user {
		return ErrWrongCredentials
	}
	return nil
}

// Check describes one request to authenticate with a mount's source
// credentials.
type Check struct {
	// Request carries the Basic credentials.
	Request *http.Request
	// Client is the address the request came from, as ClientAddr
	// returns it, or the zero Addr if it is not known.
	Client netip.Addr
	// Mount is the path of the mount the credentials are for.
	Mount string
	// User and Hash are the mount's source user name and password hash.
	User string
	Hash *Hash
	// Log receives refusals at warning level with ID; Subject names what
	// is being authenticated, such as "A source", and starts each
	// message.
	Log     *slog.Logger
	Subject string
	ID      observe.MessageID
}

// Authenticate checks c's Basic credentials against c.User and c.Hash, as
// CheckBasic does, waiting at most 10 seconds for a free verification or
// until ctx ends, and logs a refusal.
func (v *Verifier) Authenticate(ctx context.Context, c Check) bool {
	ctx, cancel := context.WithTimeout(ctx, authTimeout)
	defer cancel()
	err := v.CheckBasic(ctx, c.Request, c.User, c.Hash)
	switch {
	case err == nil:
		return true
	case errors.Is(err, ErrNoCredentials):
		c.Log.Warn(c.Subject+" sent no user name and password, so it was refused.", c.ID.Attr())
	case errors.Is(err, ErrWrongCredentials):
		c.Log.Warn(c.Subject+" gave a wrong user name or password, so it was refused.", c.ID.Attr())
	default:
		c.Log.Warn(c.Subject+" was refused because its password could not be checked in time.", c.ID.Attr(), "error", err)
	}
	return false
}

// ClientAddr returns the address r came from, with any IPv4 address
// written in IPv6 form unmapped, or the zero Addr if r.RemoteAddr is not
// an IP address and port. Once Skywave accepts the PROXY protocol, the
// connection's remote address is the client's as the proxy reported it,
// so this needs no change.
func ClientAddr(r *http.Request) netip.Addr {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return netip.Addr{}
	}
	return ap.Addr().Unmap()
}
