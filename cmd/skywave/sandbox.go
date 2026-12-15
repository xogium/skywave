// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"

	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/sandbox"
)

var (
	// hasLandlock reports whether this system can have Landlock at all.
	hasLandlock = runtime.GOOS == "linux"
	// restrict restricts the process; tests replace it, since a
	// restriction can never be undone.
	restrict = sandbox.Restrict
)

// sandboxEnv is the environment and the links that the rules see.
func sandboxEnv() sandbox.Env {
	return sandbox.Env{Getenv: os.Getenv, EvalSymlinks: filepath.EvalSymlinks}
}

// restrictCommand restricts skywave name to rules with Landlock, where
// this system has it. It returns a full sentence for standard error when
// the kernel has Landlock and refused the rules.
func restrictCommand(name string, rules sandbox.Rules) error {
	if !hasLandlock {
		return nil
	}
	// A command that a system call filter keeps from Landlock runs as it
	// would on a kernel without it; serve says so in its log.
	if _, err := restrict(rules); err != nil && !errors.Is(err, sandbox.ErrBlocked) {
		return fmt.Errorf("skywave %s did nothing, because Landlock could not restrict it: %w. This should not happen; please report it as a bug, with the error and the kernel version", name, err)
	}
	return nil
}

// exists reports whether p names a file or directory.
func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// restrictServe restricts skywave serve, started with cfg loaded from
// path, with Landlock, as sandbox.Serve describes, unless landlock is
// false, and logs whether it did. It returns, when it did, a function that gives the problems of a
// reloaded configuration that needs a file or directory beyond what was
// allowed. An error means that the kernel has Landlock but refused the
// rules.
func restrictServe(cfg *config.Config, path string, landlock bool, log *slog.Logger) (func(*config.Config) []string, error) {
	if !hasLandlock {
		return nil, nil
	}
	if !landlock {
		log.Info("skywave serve was given -no-landlock, so Skywave runs without Landlock.")
		return nil, nil
	}
	// Landlock allows only what exists, so the state directory is made
	// now instead of when something is first stored, and the cache
	// directory when a mount keeps its rewind on disk. A directory that
	// cannot be made is reported when it is used.
	if cfg.Server.StateDir != "" {
		_ = os.MkdirAll(cfg.Server.StateDir, 0o700)
	}
	if cfg.NeedsCache() {
		_ = os.MkdirAll(cfg.Server.CacheDir, 0o700)
	}
	env := sandboxEnv()
	rules := sandbox.Serve(cfg, path, env)
	allowed := rules.Existing(exists)
	abi, err := restrict(rules)
	if errors.Is(err, sandbox.ErrBlocked) {
		log.Warn("A system call filter, such as a service manager's or a container's, refuses the Landlock system calls, so Skywave runs without Landlock; allow landlock_create_ruleset, landlock_add_rule and landlock_restrict_self in it.", observe.ID("SW-LANDLOCK-BLOCKED"))
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if abi == 0 {
		log.Info("The kernel offers no Landlock, so Skywave runs without it.")
		return nil, nil
	}
	log.Info("Landlock restricts Skywave to the files and directories its configuration names.", "landlock_abi", abi)
	if target, out := sandbox.ConfigLeavesHome(path, env); out && cfg.Admin.EditConfig {
		log.Warn("The configuration file is a link that leads out of its directory, and Landlock lets Skywave write only in that directory, so the web admin cannot save changes to it; give skywave serve the file's own path with -config.", observe.ID("SW-LANDLOCK-CONFIG-LINK"), "config", path, "target", target)
	}
	return func(c *config.Config) []string {
		var problems []string
		seen := map[sandbox.Gap]bool{}
		for _, g := range allowed.Gaps(sandbox.Serve(c, path, env), exists) {
			// A directory and the name a link to it gives are one
			// problem.
			if real, err := filepath.EvalSymlinks(g.Path); err == nil {
				g.Path = real
			}
			if seen[g] {
				continue
			}
			seen[g] = true
			switch {
			case g.Socket:
				problems = append(problems, fmt.Sprintf("Skywave cannot connect to the socket %s until it is restarted: Landlock lets it reach only what it could when it started.", g.Path))
			case g.Write:
				problems = append(problems, fmt.Sprintf("Skywave cannot write in %s, which the configuration now names, until it is restarted: Landlock lets it write only where its configuration allowed when it started.", g.Path))
			default:
				problems = append(problems, fmt.Sprintf("Skywave cannot read %s, which the configuration now names, until it is restarted: Landlock lets it read only in the directories its configuration named when it started.", g.Path))
			}
		}
		return problems
	}, nil
}
