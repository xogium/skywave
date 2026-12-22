// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package httpstream

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/netx"
	"github.com/xogium/skywave/internal/observe"
)

// Log IDs of listener access.
var (
	listenerAuthID      = observe.NewMessageID("SW-LISTENER-AUTH-FAILED")
	webhookFailedID     = observe.NewMessageID("SW-LISTENER-WEBHOOK-FAILED")
	webhookRefusedID    = observe.NewMessageID("SW-LISTENER-WEBHOOK-REFUSED")
	urlRefusedID        = observe.NewMessageID("SW-LISTENER-URL-REFUSED")
	addressRefusedID    = observe.NewMessageID("SW-LISTENER-ADDRESS-REFUSED")
	errTimeLimitEnded   = errors.New("the time the mount's webhook allowed the listener has passed")
	errListenerDuration = errors.New("the mount's max_listener_duration has passed")
)

// maxHooksPerAddress is the most webhook requests one address group may
// have under way at once, so that one client sending requests without
// end cannot hold all auth.MaxHookRequests of them and keep other
// listeners waiting.
const maxHooksPerAddress = auth.MaxHookRequests / 8

// rememberPrefix starts the key under which listener logins are
// remembered, so that they never share an entry with the source login
// of the same mount and user name.
const rememberPrefix = "listener "

// grant is what an admitted listener was allowed.
type grant struct {
	// limit is how long the listener may stay, or 0 for no limit.
	limit time.Duration
	// hook is the webhook that admitted the listener, which is told when
	// it leaves, or empty.
	hook   string
	fields auth.HookFields
	since  time.Time
}

// open is the grant of a listener admitted without a webhook.
var open = &grant{}

// authorize applies m's access rules to the listener request r, whose
// record is rec. It answers a refused listener and returns nil, or
// returns what the listener was granted and leaves w untouched. The
// address lists come first; then, when the mount restricts its
// listeners, one of its methods must accept the listener: a signed URL,
// checked first because it costs one HMAC, a login, or the webhook.
func (h *Handler) authorize(w http.ResponseWriter, r *http.Request, m *mount.Mount, rec *mount.Listener) *grant {
	access := m.Access()
	if !access.AllowsAddr(auth.ClientAddr(r)) {
		h.log.Warn("A listener was refused because its address may not play this mount.",
			addressRefusedID.Attr(), "mount", m.Path(), "remote", r.RemoteAddr)
		h.counters.RefuseListener(observe.RefusedAddress)
		reply(w, http.StatusForbidden, "This address may not play this mount.\n")
		return nil
	}
	if !access.Restricted() {
		return open
	}
	signed := access.CheckURL(m.Path(), r.URL.Query(), time.Now())
	if signed == auth.URLValid {
		return open
	}
	user, pass, hasCredentials := r.BasicAuth()
	if access.HasUsers() && hasCredentials {
		out := h.login(r, m, access, user)
		switch {
		case out.Accepted:
			return open
		case out.RetryAfter > 0:
			// Logged once per backoff by Authenticate, not per request.
			backedOff(w, out)
			h.counters.RefuseListener(observe.RefusedLogin)
			return nil
		}
	}
	hookFailed := false
	if hook := access.Webhook(); hook != "" {
		// Credentials the webhook checks count toward the same backoff
		// as logins, unless a login already counted them.
		counts := hasCredentials && !access.HasUsers()
		if counts {
			if d := h.verifier.BackedOff(auth.ClientAddr(r)); d > 0 {
				backedOff(w, auth.Outcome{RetryAfter: d})
				h.counters.RefuseListener(observe.RefusedLogin)
				return nil
			}
		}
		// A listener that would be refused for its address's limit is
		// refused before the webhook is asked, so that one address
		// cannot make it ask without end.
		if r.Method == http.MethodGet && h.perAddress.Full(netx.RemoteAddr(r.RemoteAddr)) {
			h.refuse(w, r, m, "server.max_listeners_per_address", addressLimitReply)
			return nil
		}
		addr, request := netx.RemoteAddr(r.RemoteAddr), requestSum(r)
		switch {
		case !hasCredentials && h.refused.refused(addr, m.Path(), request, time.Now()):
			// Refused as the webhook refused the same request moments
			// ago, or many others from the address, without asking it.
		case !h.hooksPerAddress.Acquire(addr):
			h.log.Warn(fmt.Sprintf("A listener was refused because its address already has %d requests to the mount's webhook under way.", maxHooksPerAddress),
				webhookFailedID.Attr(), "mount", m.Path(), "remote", r.RemoteAddr)
			h.counters.WebhookBusy.Add(1)
			hookFailed = true
		case !h.hooksPerNetwork.Acquire(network(addr)):
			h.hooksPerAddress.Release(addr)
			h.log.Warn(fmt.Sprintf("A listener was refused because its IPv6 /48 network already has %d requests to the mount's webhook under way.", maxHooksPerNetwork),
				webhookFailedID.Attr(), "mount", m.Path(), "remote", r.RemoteAddr)
			h.counters.WebhookBusy.Add(1)
			hookFailed = true
		default:
			m.ReserveID(rec)
			f := hookFields(r, rec.ID(), user, pass)
			g, failed := h.askWebhook(r.Context(), m, hook, f)
			h.hooksPerAddress.Release(addr)
			h.hooksPerNetwork.Release(network(addr))
			switch {
			case g == nil && !failed && !hasCredentials:
				h.refused.remember(addr, m.Path(), request, time.Now())
			case g != nil && hasCredentials:
				h.verifier.Succeeded(auth.ClientAddr(r), auth.Target(rememberPrefix+m.Path(), user))
			case g == nil && !failed && counts:
				h.verifier.Failed(auth.ClientAddr(r), auth.Target(rememberPrefix+m.Path(), user), h.log.With("mount", m.Path(), "remote", r.RemoteAddr))
			}
			if g != nil {
				return g
			}
			hookFailed = failed
		}
	}
	needsLogin := access.HasUsers() || access.Webhook() != ""
	h.counters.RefuseListener(refusalReason(hookFailed, hasCredentials, needsLogin, access.Webhook() != "", signed))
	switch {
	case hookFailed:
		reply(w, http.StatusServiceUnavailable, "This mount could not check whether you may listen; try again later.\n")
	case hasCredentials && needsLogin:
		w.Header().Set("WWW-Authenticate", `Basic realm="Skywave", charset="UTF-8"`)
		reply(w, http.StatusUnauthorized, "The user name or password is wrong.\n")
	case signed != auth.URLUnsigned:
		reason := "its signature is wrong"
		if signed == auth.URLExpired {
			reason = "its signed link has expired"
		}
		h.log.Warn("A listener was refused because "+reason+".", urlRefusedID.Attr(), "mount", m.Path(), "remote", r.RemoteAddr)
		reply(w, http.StatusForbidden, "This link has expired or is not valid.\n")
	case needsLogin:
		// A player first asks without credentials and sends them once it
		// is asked to, so this refusal is not logged.
		w.Header().Set("WWW-Authenticate", `Basic realm="Skywave", charset="UTF-8"`)
		reply(w, http.StatusUnauthorized, "This mount needs a user name and password.\n")
	default:
		reply(w, http.StatusForbidden, "This mount needs a signed link.\n")
	}
	return nil
}

// backedOff answers a listener refused because its address group is
// backed off, as out says.
func backedOff(w http.ResponseWriter, out auth.Outcome) {
	w.Header().Set("Retry-After", strconv.Itoa(out.RetryAfterSeconds()))
	reply(w, http.StatusTooManyRequests, auth.BackedOffReply(out.RetryAfterSeconds())+"\n")
}

// refusalReason names, for /metrics, why authorize refused a listener
// that no method admitted, in the order of authorize's answers.
func refusalReason(hookFailed, hasCredentials, needsLogin, hook bool, signed auth.URLCheck) string {
	switch {
	case hookFailed:
		return observe.RefusedUnavailable
	case hasCredentials && needsLogin, signed == auth.URLUnsigned && needsLogin:
		if hook {
			return observe.RefusedWebhook
		}
		return observe.RefusedLogin
	case signed != auth.URLUnsigned:
		return observe.RefusedLink
	default:
		// Only a key file, and no link.
		return observe.RefusedLink
	}
}

// login checks the Basic credentials of r, which name user, against the
// accounts of access, logging a refusal.
func (h *Handler) login(r *http.Request, m *mount.Mount, access *auth.Access, user string) auth.Outcome {
	log := h.log.With("mount", m.Path(), "remote", r.RemoteAddr, "user", user)
	name, hash := access.UserCheck(user)
	if hash == nil {
		log.Warn("A listener gave a wrong user name or password, so it was refused.", listenerAuthID.Attr())
		return auth.Outcome{}
	}
	// The request's context bounds the check: it ends when the listener
	// disconnects while waiting.
	return h.verifier.Authenticate(r.Context(), auth.Check{
		Request: r, Client: auth.ClientAddr(r), Mount: rememberPrefix + m.Path(), User: name, Hash: hash,
		Log: log, Subject: "A listener", ID: listenerAuthID,
	})
}

// askWebhook asks the webhook at hook whether the listener f may play m.
// It returns the grant of an allowed listener, or nil and whether the
// webhook could not be asked at all.
func (h *Handler) askWebhook(ctx context.Context, m *mount.Mount, hook string, f auth.HookFields) (*grant, bool) {
	log := h.log.With("mount", m.Path(), "remote", f.IP, "client", f.Client, "user", f.User)
	since := time.Now()
	a, err := h.hooks.Add(ctx, hook, f)
	if errors.Is(err, auth.ErrHookBusy) {
		h.counters.WebhookBusy.Add(1)
	}
	if err != nil {
		log.Warn("A listener was refused because the mount's webhook could not be asked whether it may play.", webhookFailedID.Attr(), "error", err)
		return nil, true
	}
	if !a.Allowed {
		log.Info("The mount's webhook refused a listener.", webhookRefusedID.Attr(), "message", a.Message)
		return nil, false
	}
	if a.BadTimeLimit != "" {
		log.Warn("The mount's webhook gave a time limit that is not a positive number of seconds, so the listener has no limit.",
			webhookFailedID.Attr(), "timelimit", a.BadTimeLimit)
	}
	if a.Message != "" || a.TimeLimit > 0 {
		log.Info("The mount's webhook allowed a listener.", "message", a.Message, "time_limit", a.TimeLimit)
	}
	return &grant{limit: a.TimeLimit, hook: hook, fields: f, since: since}, false
}

// hookFields describes the listener request r with the ID client and
// the credentials it sent to a webhook.
func hookFields(r *http.Request, client uint64, user, pass string) auth.HookFields {
	f := auth.HookFields{
		Mount: r.URL.RequestURI(), Client: client, User: user, Pass: pass,
		Agent: r.UserAgent(),
	}
	if a := auth.ClientAddr(r); a.IsValid() {
		f.IP = a.String()
	}
	f.Server = r.Host
	if host, _, err := net.SplitHostPort(r.Host); err == nil {
		f.Server = host
	}
	if local, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok {
		if tcp, ok := local.(*net.TCPAddr); ok {
			f.Port = tcp.Port
		} else if _, port, err := net.SplitHostPort(local.String()); err == nil {
			if p, err := strconv.Atoi(port); err == nil {
				f.Port = p
			}
		}
	}
	return f
}

// leave tells the webhook that admitted a listener that it has left, on
// a goroutine that Wait waits for, after the listener has gone. Failures
// are only logged. It does nothing for a listener no webhook admitted.
func (h *Handler) leave(life context.Context, m *mount.Mount, g *grant) {
	if g.hook == "" {
		return
	}
	d := time.Since(g.since)
	h.active.Go(func() {
		// The listener is told even at shutdown, within the webhook's
		// own timeout.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(life), auth.HookTimeout)
		defer cancel()
		if err := h.hooks.Remove(ctx, g.hook, g.fields, d); err != nil {
			h.log.Warn("The mount's webhook could not be told that a listener left.", webhookFailedID.Attr(),
				"mount", m.Path(), "remote", g.fields.IP, "client", g.fields.Client, "error", err)
		}
	})
}

// reply answers with status and the plain text body, for this request
// alone: without the Cache-Control, a cache could keep a 404 (RFC 9111
// section 4.2.2), such as that of a segment that is not cut yet, and go
// on answering with it once there is something to send.
func reply(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	//nolint:gosec // Fixed plain-text replies, sent with nosniff; the client may already be gone.
	_, _ = w.Write([]byte(body))
}

// timeLimit returns how long a listener that g let in on m may stay, or 0
// for no limit, and the cause its stream then ends with. The time a
// webhook allowed one listener replaces the mount's.
func timeLimit(m *mount.Mount, g *grant) (time.Duration, error) {
	if g.limit > 0 {
		return g.limit, errTimeLimitEnded
	}
	return m.Config().MaxListenerDuration.Std(), errListenerDuration
}
