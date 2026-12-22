// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/xogium/skywave/internal/admin/api"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/ingest/relay"
	"github.com/xogium/skywave/internal/listener/httpstream"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/netx"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/state"
)

// ErrNotRunning is returned by Reload when the server is not serving:
// it has not started, or it is shutting down.
var ErrNotRunning = errors.New("the server is not running, so it cannot reload its configuration")

// Reloaded says what a reload changed.
type Reloaded struct {
	// Mounts says what happened to the mounts.
	Mounts mount.Reloaded
	// Relays says which relays started, stopped and restarted.
	Relays relay.Changed
	// ListenAdded and ListenRemoved list the addresses of server.listen
	// that were bound and closed.
	ListenAdded, ListenRemoved []string
	// RestartPending names the settings whose new values wait for the
	// next start.
	RestartPending []string
}

// RejectedError reports why a reload was rejected: the configuration
// could not be read or has problems, or an address could not be bound.
// The running configuration stays in effect.
type RejectedError struct {
	// Problems lists each problem as a full sentence.
	Problems []string
	// Err is the underlying error.
	Err error
}

// Error lists the problems.
func (e *RejectedError) Error() string {
	return fmt.Sprintf("the configuration was not reloaded: %v", e.Err)
}

// Unwrap returns the underlying error.
func (e *RejectedError) Unwrap() error { return e.Err }

// reloadRequest asks Run's goroutine to read the configuration file
// and apply it. The goroutine handles one request at a time, so the
// reload applied last is always the one that read the file last.
type reloadRequest struct {
	reply chan reloadReply
}

// reloadReply is the outcome of a reloadRequest.
type reloadReply struct {
	done Reloaded
	err  error
}

// Reload reads the configuration file again and, if it is valid and its
// new listen addresses can be bound, applies all of it without closing
// any open connection, as docs/configuration.md describes. Otherwise it
// returns a *RejectedError and changes nothing. The outcome is logged,
// also when ctx ends before it is known.
func (s *Server) Reload(ctx context.Context) (Reloaded, error) {
	if s.path == "" {
		return Reloaded{}, errors.New("the server was started without a configuration file to reload")
	}
	req := reloadRequest{reply: make(chan reloadReply, 1)}
	select {
	case s.reloads <- req:
	case <-s.stopping:
		return Reloaded{}, ErrNotRunning
	case <-ctx.Done():
		return Reloaded{}, ctx.Err()
	}
	select {
	case rep := <-req.reply:
		return rep.done, rep.err
	case <-ctx.Done():
		// Run is still applying the reload, and may never finish, as
		// when the configuration names a named pipe nobody writes to.
		return Reloaded{}, ctx.Err()
	}
}

// logOutcome logs, counts and sends the events of a reload's outcome. It
// runs on Run's goroutine, since whoever asked for the reload may have
// left meanwhile.
func (s *Server) logOutcome(done Reloaded, err error) {
	var rej *RejectedError
	switch {
	case errors.As(err, &rej):
		s.logRejected(rej)
	case err == nil:
		s.logReloaded(done)
	}
}

// loadAndApply reads the configuration file and applies it, for a
// reload request. It runs on Run's goroutine. A file that cannot be read
// or has problems is reported as a *RejectedError, and nothing changes.
func (r *running) loadAndApply(s *Server) (Reloaded, error) {
	cfg, err := config.Load(s.path)
	if err != nil {
		rej := &RejectedError{Err: err}
		var cerr *config.Error
		if errors.As(err, &cerr) {
			for _, p := range cerr.Problems {
				rej.Problems = append(rej.Problems, p.String())
			}
		} else {
			rej.Problems = []string{fmt.Sprintf("The configuration file could not be read: %v.", err)}
		}
		return Reloaded{}, rej
	}
	if s.allowed != nil {
		if problems := s.allowed(cfg); len(problems) > 0 {
			return Reloaded{}, &RejectedError{Problems: problems, Err: errors.New(strings.Join(problems, " "))}
		}
	}
	if s.afterLoad != nil {
		s.afterLoad()
	}
	return r.apply(s, cfg)
}

// reloadForAPI runs Reload for POST /api/v1/reload.
func (s *Server) reloadForAPI(ctx context.Context) (api.Reloaded, []string, error) {
	done, err := s.Reload(ctx)
	var rej *RejectedError
	if errors.As(err, &rej) {
		return api.Reloaded{}, rej.Problems, nil
	}
	if err != nil {
		return api.Reloaded{}, nil, err
	}
	m := done.Mounts
	return api.Reloaded{
		MountsAdded: m.Added, MountsListed: m.Listed, MountsRemoved: m.Removed, MountsKept: m.Kept,
		BufferPending: m.PendingBuffer, FallbackSwitched: m.Fallback,
		ListenAdded: done.ListenAdded, ListenRemoved: done.ListenRemoved, RestartPending: done.RestartPending,
	}, nil, nil
}

// logRejected logs each problem of a rejected reload.
func (s *Server) logRejected(rej *RejectedError) {
	s.counters.ReloadsRejected.Add(1)
	s.events.Emit(observe.Event{
		Name: observe.EventReloadRejected, Message: "The configuration was not reloaded; the running configuration stays in effect.",
		Fields: []observe.Field{{Name: "problems", Value: strings.Join(rej.Problems, "\n")}},
	})
	for _, p := range rej.Problems {
		s.log.Error("The configuration was not reloaded because of a problem; the running configuration stays in effect.",
			observe.ID("SW-RELOAD-REJECTED"), "config", s.path, "problem", p)
	}
}

// logReloaded logs what a reload changed.
func (s *Server) logReloaded(done Reloaded) {
	s.counters.ReloadsApplied.Add(1)
	m := done.Mounts
	for _, path := range m.Kept {
		s.log.Info("The mount is no longer listed, but its source is streaming, so it stays with its own settings until the source leaves and takes no new source.", "mount", path)
	}
	for _, path := range m.PendingBuffer {
		s.log.Info("The mount's new buffer_size applies when its stream next starts; the running stream keeps its buffer.", "mount", path)
	}
	for _, path := range m.Fallback {
		s.log.Info("The mount has no source and its fallback changed, so its listeners switched to the new fallback.", "mount", path)
	}
	attrs := []any{"config", s.path}
	for _, l := range []struct {
		key   string
		paths []string
	}{
		{"mounts_added", m.Added}, {"mounts_listed", m.Listed}, {"mounts_removed", m.Removed}, {"mounts_kept", m.Kept},
		{"listen_added", done.ListenAdded}, {"listen_removed", done.ListenRemoved},
		{"relays_started", done.Relays.Started}, {"relays_stopped", done.Relays.Stopped}, {"relays_restarted", done.Relays.Restarted},
	} {
		if len(l.paths) > 0 {
			attrs = append(attrs, l.key, l.paths)
		}
	}
	s.log.Info("The configuration was reloaded.", attrs...)
	s.events.Emit(observe.Event{Name: observe.EventReloadApplied, Message: "The configuration was reloaded."})
}

// keysOutlive notes the passwords of the accounts that have keys in
// store, before a reload applies, and returns the function to call after
// it, which warns of each account whose password changed that its keys
// still work: whoever knew the old password may have added one. Nothing
// removes them, since they are as likely the user's own.
func (s *Server) keysOutlive(store *state.Store) func() {
	if store == nil {
		return func() {}
	}
	counts, err := store.KeyCounts()
	if err != nil {
		// Whoever uses the state next reports it, as Store.Check says.
		return func() {}
	}
	identity := func(role string) (api.Identity, bool) {
		if role == state.AdminRole {
			role = "" // As IdentityOf names the administrator.
		}
		return s.svc.IdentityOf(role)
	}
	before := make(map[string]api.Identity)
	for role := range counts {
		if id, ok := identity(role); ok {
			before[role] = id
		}
	}
	return func() {
		for _, role := range slices.Sorted(maps.Keys(before)) {
			now, ok := identity(role)
			if !ok || now.SamePassword(before[role]) {
				continue
			}
			log := s.log
			who, how := "the administrator", "remove those you do not know on the Security keys page of the web admin, or all of them with skywave reset-two-step -admin"
			if role != state.AdminRole {
				log = log.With("mount", role)
				who, how = "the mount's source user", "if you do not know them all, turn that user's second step off on the mount's page in the web admin, or with skywave reset-two-step -mount, which removes them"
			}
			n := counts[role]
			log.Warn(fmt.Sprintf("The password of %s changed, but the keys added to the web admin before still work, and a passkey signs in without the password; %s.", who, how),
				observe.ID("SW-WEB-KEYS-KEPT"), "user", now.User, "passkeys", n.Passkeys, "security_keys", n.SecurityKeys)
		}
	}
}

// apply applies cfg on Run's goroutine. Everything that can fail is
// checked or bound first, so that either all of cfg applies or none.
func (r *running) apply(s *Server, cfg *config.Config) (Reloaded, error) {
	var done Reloaded
	mounts, err := s.mounts.Prepare(cfg.MountDefaults, cfg.Mounts, cfg.Server.MaxMounts)
	if err != nil {
		return done, &RejectedError{Problems: []string{sentence(err)}, Err: err}
	}
	relays, err := relay.Prepare(cfg.Mounts)
	if err != nil {
		return done, &RejectedError{Problems: []string{sentence(err)}, Err: err}
	}
	origins, err := cfg.Server.CrossOrigin()
	if err != nil {
		return done, &RejectedError{Problems: []string{sentence(err)}, Err: err}
	}
	admin, err := s.svc.Prepare(cfg.Admin, cfg.Server.MaxListeners, cfg.Server.RequestBodyTimeout.Std())
	if err != nil {
		return done, &RejectedError{Problems: []string{sentence(err)}, Err: err}
	}
	certs, err := netx.LoadCerts(certFiles(cfg))
	if err != nil {
		return done, &RejectedError{Problems: []string{sentence(err)}, Err: err}
	}
	store, err := openState(cfg, s.log)
	if err != nil {
		return done, &RejectedError{Problems: []string{sentence(err)}, Err: err}
	}
	rp, err := openKeys(cfg)
	if err != nil {
		return done, &RejectedError{Problems: []string{sentence(err)}, Err: err}
	}
	// A cache opened for a reload that is rejected below stays open and
	// unused, which harms nothing.
	cachePending, err := s.openCache(cfg)
	if err != nil {
		return done, &RejectedError{Problems: []string{sentence(err)}, Err: err}
	}
	endpoints := cfg.Server.Endpoints()
	var add []config.Endpoint
	for _, ep := range endpoints {
		if !slices.ContainsFunc(r.sockets, func(sk *socket) bool { return sk.address == ep.Address }) {
			add = append(add, ep)
		}
	}
	added, err := s.listen(r.ctx, add)
	if err != nil {
		var lerr *ListenError
		problem := sentence(err)
		if errors.As(err, &lerr) {
			problem = fmt.Sprintf("Skywave could not listen on %s, added to the configuration: %v.", lerr.Address, lerr.Err)
		}
		return done, &RejectedError{Problems: []string{problem}, Err: err}
	}
	// A retired HTTP/3 socket listed again is kept from closing first,
	// so that it can accept again instead of being bound anew.
	quicAddrs := http3Addresses(endpoints)
	revived := r.reviveQUIC(quicAddrs)
	quicAdded, err := s.listenQUIC(r.ctx, endpoints, r.quic, cfg)
	if err != nil {
		for _, sk := range added {
			_ = sk.ln.Close() // Nothing was served on it; the bind error is what matters.
		}
		for _, q := range revived {
			q.retire(s.logCloseFor(q.address))
		}
		var lerr *ListenError
		problem := sentence(err)
		if errors.As(err, &lerr) {
			problem = fmt.Sprintf("Skywave could not take HTTP/3 on %s, which the configuration gives http3: %v.", lerr.Address, lerr.Err)
		}
		return done, &RejectedError{Problems: []string{problem}, Err: err}
	}
	srtAdded, err := r.prepareSRT(s, cfg.Server.SRT)
	if err != nil {
		for _, sk := range added {
			_ = sk.ln.Close() // Nothing was served on it; the bind error is what matters.
		}
		for _, q := range quicAdded {
			_ = q.endpoint.Close() // Nothing was served on it; the bind error is what matters.
		}
		for _, q := range revived {
			q.retire(s.logCloseFor(q.address))
		}
		var lerr *ListenError
		problem := sentence(err)
		if errors.As(err, &lerr) {
			problem = fmt.Sprintf("Skywave could not take SRT sources on %s, added to the configuration: %v.", lerr.Address, lerr.Err)
		}
		return done, &RejectedError{Problems: []string{problem}, Err: err}
	}

	// From here on nothing fails.
	if s.logs != nil {
		s.logs.Set(observe.Options{Level: cfg.Log.SlogLevel(), JSON: cfg.Log.JSON()})
	}
	s.destinations.SetAllowPrivate(cfg.Server.AllowPrivateDestinations)
	warnKeys := s.keysOutlive(store)
	done.Mounts = s.mounts.Apply(mounts)
	done.Relays = s.relays.Apply(relays)
	s.svc.Apply(admin)
	warnKeys()
	if s.state != nil && store != nil && s.state.Path() == store.Path() {
		// The new store knows of no second step that was lost before it
		// was opened; the one it replaces does.
		s.state.Check()
	}
	s.state = store
	s.pages.SetState(store, cfg.Admin.RequireTwoStep, rp)
	s.pages.SetEditing(cfg.Admin.EditConfig)
	s.pages.SetPublicURL(cfg.Server.PublicURL)
	s.art.Set(artSettings(cfg))
	s.stream.SetOptions(listenerOptions(cfg))
	s.svc.SetMaxEventsPerAddress(cfg.Server.MaxListenersPerAddress)
	s.certs.Set(certs)
	s.setTrusted(cfg, origins)
	applyMemoryLimit(cfg)
	s.setMetricsFrom(cfg)
	s.setShoutcastAddrs(cfg)
	s.events.Set(webhookTargets(cfg))
	r.setAcceptOptions(cfg)
	old := s.cfg
	s.cfg = cfg
	if old.Server.ReadHeaderTimeout != cfg.Server.ReadHeaderTimeout || old.Server.MaxHeaderBytes != cfg.Server.MaxHeaderBytes ||
		old.Server.ListenerWriteTimeout != cfg.Server.ListenerWriteTimeout {
		r.startGeneration(s, r.current.Load().Addr())
	}
	for _, sk := range added {
		r.serve(s, sk)
		done.ListenAdded = append(done.ListenAdded, sk.address)
	}
	if cachePending {
		done.RestartPending = append(done.RestartPending, "server.cache_dir")
	}
	for _, address := range r.applySRT(s, cfg.Server.SRT, srtAdded) {
		done.RestartPending = append(done.RestartPending, "the latency of the SRT address "+address)
	}
	r.applyQUIC(s, quicAddrs, quicAdded, cfg.Server.ReadHeaderTimeout.Std())
	index := func(address string) int {
		return slices.IndexFunc(endpoints, func(ep config.Endpoint) bool { return ep.Address == address })
	}
	keep := r.sockets[:0]
	for _, sk := range r.sockets {
		if i := index(sk.address); i >= 0 {
			old := sk.setMode(endpoints[i])
			if proxy := endpoints[i].ProxyProtocol; old.proxy != proxy {
				if proxy {
					s.log.Info("The listener now expects a PROXY header on every new connection.", "address", sk.address)
				} else {
					s.log.Info("The listener no longer expects PROXY headers on new connections.", "address", sk.address)
				}
			}
			if secure := endpoints[i].TLS; old.tls != secure {
				if secure {
					s.log.Info("The listener now accepts only TLS on new connections.", "address", sk.address)
				} else {
					s.log.Info("The listener now accepts plain connections instead of TLS on new connections.", "address", sk.address)
				}
			}
			if h2 := endpoints[i].HTTP2; old.http2 != h2 {
				if h2 {
					s.log.Info("The listener now offers HTTP/2 to new TLS connections.", "address", sk.address)
				} else {
					s.log.Info("The listener no longer offers HTTP/2 to new TLS connections.", "address", sk.address)
				}
			}
			if sc := endpoints[i].ShoutcastMount; old.shoutcast != sc {
				switch {
				case sc == "":
					s.log.Info("The listener now serves HTTP instead of Shoutcast sources on new connections.", "address", sk.address)
				case old.shoutcast == "":
					s.log.Info("The listener now accepts only Shoutcast sources on new connections.", "address", sk.address, "shoutcast_mount", sc)
				default:
					s.log.Info("The listener's Shoutcast sources now stream to another mount on new connections.", "address", sk.address, "shoutcast_mount", sc)
				}
			}
			keep = append(keep, sk)
			continue
		}
		_ = sk.ln.Close() // Stops accepting; open connections stay.
		<-sk.done
		s.log.Info("Stopped listening on an address removed from the configuration; its open connections stay.", "address", sk.ln.Addr().String())
		done.ListenRemoved = append(done.ListenRemoved, sk.address)
	}
	clear(r.sockets[len(keep):])
	r.sockets = keep
	// Keep the sockets in the order of the configuration.
	slices.SortStableFunc(r.sockets, func(a, b *socket) int { return index(a.address) - index(b.address) })
	r.publishSockets()
	s.checkFileLimit(len(r.sockets))
	r.acceptor.limits.maxOpen.Store(connectionCap(len(r.sockets)))
	return done, nil
}

// sentence returns err's message as a sentence, capitalized and ending
// with a period.
func sentence(err error) string {
	msg := err.Error()
	if msg == "" {
		return msg
	}
	b := []byte(msg)
	if b[0] >= 'a' && b[0] <= 'z' {
		b[0] -= 'a' - 'A'
	}
	if b[len(b)-1] != '.' {
		b = append(b, '.')
	}
	return string(b)
}

// listenerOptions returns the listener options cfg sets.
func listenerOptions(cfg *config.Config) httpstream.Options {
	return httpstream.Options{
		WriteTimeout:           cfg.Server.ListenerWriteTimeout.Std(),
		SendBuffer:             cfg.Server.ListenerSendBuffer,
		MaxListeners:           cfg.Server.MaxListeners,
		MaxListenersPerAddress: cfg.Server.MaxListenersPerAddress,
	}
}

// webhookTargets returns the event webhooks of cfg.
func webhookTargets(cfg *config.Config) []observe.WebhookTarget {
	targets := make([]observe.WebhookTarget, 0, len(cfg.EventWebhooks))
	for _, h := range cfg.EventWebhooks {
		targets = append(targets, observe.WebhookTarget{URL: h.URL, Events: h.Events, Headers: h.Headers})
	}
	return targets
}
