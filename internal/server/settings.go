// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/xogium/skywave/internal/art"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/ingest/relay"
	"github.com/xogium/skywave/internal/keys"
	"github.com/xogium/skywave/internal/listener/httpstream"
	"github.com/xogium/skywave/internal/netx"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/state"
)

// prepared is what the settings of a configuration need that can fail,
// made before any of them takes effect.
type prepared struct {
	relays  *relay.Plan
	origins *http.CrossOriginProtection
	certs   *netx.CertSet
	// state is the store of the state directory, or nil without one.
	state *state.Store
	// keys checks the web admin's security keys and passkeys, or is nil
	// when they cannot be used.
	keys *keys.RP
}

// prepare makes what cfg's settings need. It changes nothing in effect.
func prepare(cfg *config.Config, log *slog.Logger) (*prepared, error) {
	var p prepared
	var err error
	if p.relays, err = relay.Prepare(cfg.Mounts); err != nil {
		return nil, err
	}
	if p.origins, err = cfg.Server.CrossOrigin(); err != nil {
		return nil, err
	}
	if p.certs, err = netx.LoadCerts(certFiles(cfg)); err != nil {
		return nil, err
	}
	if p.state, err = openState(cfg, log); err != nil {
		return nil, err
	}
	if p.keys, err = openKeys(cfg); err != nil {
		return nil, err
	}
	return &p, nil
}

// applySettings puts cfg's settings into effect, with p, which prepare
// made from it. New calls it for the start and apply for a reload, so a
// setting that can change while Skywave runs is given effect here, for
// both at once. It cannot fail.
//
// Some settings are given effect elsewhere, also by code that a start
// and a reload share: setDestinations, setAcceptOptions for how
// connections are accepted, and startGeneration for the HTTP servers.
// The mounts, the relays, the administrator's login and the listening
// addresses go through steps of their own, which can reject a reload or
// say what it changed.
func (s *Server) applySettings(cfg *config.Config, p *prepared) {
	s.state = p.state
	s.pages.SetState(p.state, cfg.Admin.RequireTwoStep, p.keys)
	s.pages.SetEditing(cfg.Admin.EditConfig)
	s.pages.SetPublicURL(cfg.Server.PublicURL)
	s.art.Set(artSettings(cfg))
	s.stream.SetOptions(listenerOptions(cfg))
	s.svc.SetMaxEventsPerAddress(cfg.Server.MaxListenersPerAddress)
	s.certs.Set(p.certs)
	s.setTrusted(cfg, p.origins)
	applyMemoryLimit(cfg)
	s.setMetricsFrom(cfg)
	s.setShoutcastAddrs(cfg)
	s.events.Set(webhookTargets(cfg))
}

// setDestinations sets where relays and event webhooks may connect. It
// comes before the relays of a new configuration start.
func (s *Server) setDestinations(cfg *config.Config) {
	s.destinations.SetAllowPrivate(cfg.Server.AllowPrivateDestinations)
}

// openState opens the state directory cfg names, or returns nil when it
// names none. The store logs to log when its file disappears.
func openState(cfg *config.Config, log *slog.Logger) (*state.Store, error) {
	if cfg.Server.StateDir == "" {
		return nil, nil
	}
	store, err := state.Open(cfg.Server.StateDir)
	if err != nil {
		return nil, err
	}
	store.OnMissing(func(path string) {
		log.Warn(fmt.Sprintf("The state file %s, which held TOTP setups or keys, has disappeared: until it is restored, the users whose second step it held sign in with their password alone.", path),
			observe.ID("SW-STATE-MISSING"), "path", path)
	})
	return store, nil
}

// openKeys returns the relying party that checks the web admin's
// security keys and passkeys, or nil when cfg keeps no state or its
// server.public_url does not allow keys.
func openKeys(cfg *config.Config) (*keys.RP, error) {
	if cfg.Server.StateDir == "" {
		return nil, nil
	}
	rp, err := keys.New(cfg.Server.PublicURL, cfg.Server.TrustedOrigins)
	if errors.Is(err, keys.ErrUnavailable) {
		return nil, nil
	}
	return rp, err
}

// artSettings returns the cover art store's settings from cfg's
// [server] table.
func artSettings(cfg *config.Config) art.Settings {
	return art.Settings{
		MaxBytes:  cfg.Server.ArtMaxBytes,
		MaxTotal:  cfg.Server.ArtTotalBytes,
		PublicURL: strings.TrimRight(cfg.Server.PublicURL, "/"),
	}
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
