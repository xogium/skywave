// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/sandbox"
	"github.com/xogium/skywave/internal/sdnotify"
	"github.com/xogium/skywave/internal/server"
)

// runServe implements "skywave serve": load the configuration and run the
// server until SIGINT or SIGTERM.
func runServe(args []string, _, stderr io.Writer) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("config", defaultConfigPath, "path to the configuration `file`")
	noLandlock := fs.Bool("no-landlock", false, "run without Landlock on Linux, for a setup that needs a file outside what it allows")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "Usage: skywave serve [-config file] [-no-landlock]\n\nRuns the server until it receives SIGINT or SIGTERM.\n\nFlags:")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "skywave serve takes no arguments besides flags, but was given %q.\n", fs.Args())
		return exitUsage
	}

	// Signals arrive on channels and are handled below as ordinary
	// events; no code runs in a signal handler.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)

	return serve(ctx, stop, hup, *path, !*noLandlock, stderr)
}

// serve loads the configuration at path and runs the server until ctx is
// canceled. stop releases the shutdown signals, so that a second signal
// during shutdown ends the process at once. A signal on hup reloads the
// configuration. With landlock, it restricts itself with Landlock where
// the kernel offers it. Log lines are written to logOut.
func serve(ctx context.Context, stop context.CancelFunc, hup <-chan os.Signal, path string, landlock bool, logOut io.Writer) int {
	// Until the configuration is loaded, log in the default format.
	logs := observe.NewSwitch(logOut, observe.Options{Level: slog.LevelInfo})
	// Lines that anyone can cause once per request are throttled per
	// address, so that a flood cannot flood the log.
	log := slog.New(observe.NewThrottleHandler(logs.Logger().Handler()))
	log.Info("Skywave is starting.", "config", path)
	if err := rootProblem(path, sandbox.ConfigHome(path, sandboxEnv()), effectiveUID(), lstatEntry); err != nil {
		log.Error("Skywave will not start as root with a configuration that another user can change.", observe.ID("SW-CONFIG-UNSAFE-OWNER"), "error", err)
		return exitFailure
	}
	cfg, err := config.Load(path)
	if err != nil {
		var cerr *config.Error
		if errors.As(err, &cerr) {
			for _, p := range cerr.Problems {
				log.Error("The configuration has a problem, so Skywave cannot start.", observe.ID("SW-CONFIG-INVALID"), "problem", p.String())
			}
		} else {
			log.Error("The configuration could not be read, so Skywave cannot start.", observe.ID("SW-CONFIG-UNREADABLE"), "error", err)
		}
		return exitFailure
	}

	// From here on, log as the configuration asks.
	logs.Set(observe.Options{Level: cfg.Log.SlogLevel(), JSON: cfg.Log.JSON()})

	notifier, err := sdnotify.FromEnv()
	if err != nil {
		log.Warn("Skywave cannot tell the service manager how it is doing, and runs without telling it.",
			observe.ID("SW-SYSTEMD-SOCKET-INVALID"), "error", err)
	}
	var watchdog time.Duration
	if notifier != nil {
		if watchdog, err = sdnotify.Watchdog(); err != nil {
			log.Warn("Skywave cannot tell how often the service manager expects to hear that it is healthy, and runs without its watchdog.",
				observe.ID("SW-SYSTEMD-WATCHDOG-INVALID"), "error", err)
		}
	}
	allowed, err := restrictServe(cfg, path, landlock, log)
	if err != nil {
		log.Error("Landlock could not restrict Skywave, so it cannot start; skywave serve -no-landlock runs it without Landlock.", observe.ID("SW-LANDLOCK-FAILED"), "error", err)
		return exitFailure
	}
	srv, err := server.New(cfg, log, server.Options{ConfigPath: path, Logs: logs, Notifier: notifier, Watchdog: watchdog, Allowed: allowed})
	if err != nil {
		log.Error("Skywave could not set up what its configuration describes, so it cannot start.", observe.ID("SW-CONFIG-INVALID"), "error", err)
		return exitFailure
	}
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx) }()

	shutdown := ctx.Done()
	for {
		select {
		case <-hup:
			log.Info("Received SIGHUP; reloading the configuration.", "config", path)
			// Reload logs its outcome; a rejected reload leaves the
			// server running as it was. It runs on its own goroutine,
			// which ends with it or with ctx, so that a reload that
			// never finishes, as one stuck opening a named pipe, does
			// not keep this loop from seeing a shutdown signal.
			go func() { _, _ = srv.Reload(ctx) }()
		case <-shutdown:
			log.Info("Received a shutdown signal; a second one stops Skywave immediately.")
			stop()
			shutdown = nil
		case err := <-done:
			var lerr *server.ListenError
			switch {
			case errors.As(err, &lerr):
				log.Error("Skywave could not listen on a configured address, so it cannot start.",
					observe.ID("SW-LISTEN-FAILED"), "address", lerr.Address, "error", lerr.Err)
				return exitFailure
			case err != nil:
				log.Error("Skywave stopped because of an error it could not recover from.", observe.ID("SW-SERVE-FAILED"), "error", err)
				return exitFailure
			}
			log.Info("Skywave has stopped.")
			return exitOK
		}
	}
}
