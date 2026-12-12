// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/hls"
	"github.com/xogium/skywave/internal/ingest/relay"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/netx"
	"github.com/xogium/skywave/internal/state"
)

// CheckFiles reads every file a validated cfg names, as starting or
// reloading a server with it would, and returns what would stop it:
// the TLS certificates and keys, the listener users, URL key and SRT
// passphrase files, the relay password files, the state file, the
// cache directory, and the security key setup that server.public_url
// gives. Unlike a start, it creates nothing: a state or cache directory
// that does not exist is not made.
// It returns one error for each part that cannot be used.
func CheckFiles(cfg *config.Config) []error {
	var errs []error
	if _, err := mount.NewRegistry(cfg.MountDefaults, cfg.Mounts, cfg.Server.MaxMounts); err != nil {
		errs = append(errs, err)
	}
	if _, err := relay.Prepare(cfg.Mounts); err != nil {
		errs = append(errs, err)
	}
	if _, err := netx.LoadCerts(certFiles(cfg)); err != nil {
		errs = append(errs, err)
	}
	if cfg.Server.StateDir != "" {
		if err := state.Check(cfg.Server.StateDir); err != nil {
			errs = append(errs, err)
		}
	}
	if cfg.NeedsCache() {
		if err := hls.CheckCache(cfg.Server.CacheDir); err != nil {
			errs = append(errs, err)
		}
	}
	if _, err := openKeys(cfg); err != nil {
		errs = append(errs, err)
	}
	return errs
}
