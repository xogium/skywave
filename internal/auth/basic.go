// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package auth

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"time"

	"github.com/xogium/skywave/internal/observe"
)

// authTimeout bounds the wait for a free password verification in
// Authenticate.
const authTimeout = 10 * time.Second

// Check describes one request to authenticate with a mount's source
// credentials.
type Check struct {
	// Request carries the Basic credentials, unless Login is set.
	Request *http.Request
	// Login, when set, holds credentials that did not come in an HTTP
	// Authorization header, such as a Shoutcast source's password line;
	// Request is then not used.
	Login *Login
	// Client is the address the request came from, as ClientAddr
	// returns it, or the zero Addr if it is not known.
	Client netip.Addr
	// Mount is the path of the mount the credentials are for.
	Mount string
	// User and Hash are the mount's source user name and password hash.
	User string
	Hash *Hash
	// Streaming, when set, is how the source streaming to the mount
	// logged in. Its credentials are accepted besides User and Hash from
	// the source's own address group, so that a source that stays
	// connected while a reload changes its password can still set its
	// metadata. Only checks for what such a source does set it.
	Streaming *SourceLogin
	// Log receives refusals at warning level with ID; Subject names what
	// is being authenticated, such as "A source", and starts each
	// message.
	Log     *slog.Logger
	Subject string
	ID      observe.MessageID
}

// Login is a user name and password given some other way than in an
// Authorization header.
type Login struct {
	User, Password string
}

// SourceLogin is how a connected source logged in: its user name, the
// hash its password matched and the address it came from.
type SourceLogin struct {
	User   string
	Hash   *Hash
	Client netip.Addr
}

// earlier returns the hash user's password may match besides c.Hash
// because the source streaming to the mount logged in with it, or nil
// when there is none for c's client or when it is c.Hash itself.
func (c Check) earlier(user string) *Hash {
	s := c.Streaming
	if s == nil || s.Hash == nil || user != s.User || !sameGroup(c.Client, s.Client) {
		return nil
	}
	if user == c.User && s.Hash.equal(c.Hash) {
		return nil
	}
	return s.Hash
}

// streamingMount returns what stands for the mount path in the
// remembered checks of a streaming source's earlier credentials, so that
// they and the mount's own are remembered apart. No mount path holds a
// zero byte.
func streamingMount(path string) string { return path + "\x00streaming" }

// credentials returns the user name and password c carries, and false
// when it carries none.
func (c Check) credentials() (user, password string, ok bool) {
	if c.Login != nil {
		return c.Login.User, c.Login.Password, true
	}
	return c.Request.BasicAuth()
}

// Outcome is the result of Authenticate.
type Outcome struct {
	// Accepted reports whether the credentials are right.
	Accepted bool
	// RetryAfter is set when the request was refused without checking
	// its password because its address group failed too often: it is
	// how long the group remains backed off.
	RetryAfter time.Duration
}

// Authenticate checks c's credentials against c.User and c.Hash,
// waiting at most 10 seconds for a free verification or until ctx ends,
// and logs a refusal. The password is verified even when the user name
// is wrong, so the time a refusal takes does not reveal which part was
// wrong.
//
// A success is remembered for 15 minutes as an HMAC of the mount path,
// user name and password, so that the same credentials for the same
// mount and hash are accepted again without argon2id until then. A
// wrong password never creates or removes such an entry.
//
// A request from an address group that is backed off is refused at
// once, without verifying the password or consulting remembered
// successes, and not logged; the group is
// checked again once a slot is free, so requests that queued before
// their group was backed off do not cost a verification either. Every
// wrong user name or password counts as a failure for the group, and
// the start of each backoff is logged once.
//
// The credentials of c.Streaming, when they apply, are checked first. A
// success with them leaves the group's failures as they are: otherwise
// someone who knows a mount's earlier password could guess its present
// one without end.
func (v *Verifier) Authenticate(ctx context.Context, c Check) Outcome {
	if d := v.backoff.blocked(c.Client, v.now()); d > 0 {
		return Outcome{RetryAfter: d}
	}
	user, password, ok := c.credentials()
	if !ok {
		c.Log.Warn(c.Subject+" sent no user name and password, so it was refused.", c.ID.Attr())
		return Outcome{}
	}
	if user == c.User && v.memory.match(c.Mount, user, password, c.Hash, v.now()) {
		v.backoff.succeed(c.Client, c.target())
		return Outcome{Accepted: true}
	}
	earlier, earlierMount := c.earlier(user), streamingMount(c.Mount)
	if earlier != nil && v.memory.match(earlierMount, user, password, earlier, v.now()) {
		return Outcome{Accepted: true}
	}
	ctx, cancel := context.WithTimeout(ctx, authTimeout)
	defer cancel()
	if earlier != nil {
		match, refused := v.verify(ctx, c, earlier, password)
		if refused != nil {
			return *refused
		}
		if match {
			v.memory.remember(earlierMount, user, password, earlier, v.now())
			return Outcome{Accepted: true}
		}
	}
	match, refused := v.verify(ctx, c, c.Hash, password)
	if refused != nil {
		return *refused
	}
	if match && user == c.User {
		v.backoff.succeed(c.Client, c.target())
		v.memory.remember(c.Mount, user, password, c.Hash, v.now())
		return Outcome{Accepted: true}
	}
	c.Log.Warn(c.Subject+" gave a wrong user name or password, so it was refused.", c.ID.Attr())
	v.Failed(c.Client, c.target(), c.Log)
	return Outcome{}
}

// verify reports whether password matches h once a slot is free. When
// it could not be checked, because ctx ended first, which it logs, or
// because c's client was backed off meanwhile, it returns the Outcome to
// refuse c with.
func (v *Verifier) verify(ctx context.Context, c Check, h *Hash, password string) (bool, *Outcome) {
	if v.waiting != nil {
		v.waiting()
	}
	if err := v.acquire(ctx); err != nil {
		c.Log.Warn(c.Subject+" was refused because its password could not be checked in time.", c.ID.Attr(), "error", err)
		return false, &Outcome{}
	}
	if d := v.backoff.blocked(c.Client, v.now()); d > 0 {
		v.release()
		return false, &Outcome{RetryAfter: d}
	}
	match := h.Verify([]byte(password))
	v.finish()
	return match, nil
}

// target identifies the credentials c checks against, for the backoff.
func (c Check) target() string { return Target(c.Mount, c.User) }

// Target identifies the credentials of user on mount, or of the
// administrator for an empty mount, for Failed and Succeeded. Other
// checks, such as of an account's second step, name their own.
func Target(mount, user string) string { return mount + "\x00" + user }

// BackedOff returns how long client's address group remains backed off
// after too many wrong credentials, or 0 when it is not. Credentials
// that something other than Authenticate checks, such as a webhook,
// must not be checked while it is.
func (v *Verifier) BackedOff(client netip.Addr) time.Duration {
	return v.backoff.blocked(client, v.now())
}

// Failed counts wrong credentials for target from client, checked by
// something other than Authenticate, such as a webhook, toward its
// address group's backoff, and logs the start of a backoff to log.
func (v *Verifier) Failed(client netip.Addr, target string, log *slog.Logger) {
	if g, count, delay := v.backoff.fail(client, target, v.now()); delay > 0 {
		log.Warn("Too many logins with wrong credentials came from these addresses, so they are refused without checking passwords for a while.",
			observe.ID("SW-AUTH-BACKOFF"), "addresses", g.String(), "failures", count, "delay", delay)
	}
}

// BackoffGroups returns how many address groups the password backoff
// table holds: those with failures it still remembers.
func (v *Verifier) BackoffGroups() int { return v.backoff.size() }

// Succeeded clears the failures of client's address group after
// credentials for target that something other than Authenticate
// accepted, when they were all against target.
func (v *Verifier) Succeeded(client netip.Addr, target string) {
	v.backoff.succeed(client, target)
}

// RetryAfterSeconds returns RetryAfter in whole seconds, rounded up, for
// a Retry-After header.
func (o Outcome) RetryAfterSeconds() int {
	return int((o.RetryAfter + time.Second - 1) / time.Second)
}

// BackedOffReply is the text of a response refusing a request whose
// address group is backed off, given the seconds to wait.
func BackedOffReply(seconds int) string {
	return fmt.Sprintf("Too many logins with a wrong user name or password came from this address; try again in %d seconds.", seconds)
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
