// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package server runs Skywave's network listeners and owns their
// lifecycle: it binds every configured address, serves connections until
// its context is canceled, then shuts down within a bounded time.
package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"sync"
	"time"

	"github.com/xogium/skywave/internal/admin/api"
	"github.com/xogium/skywave/internal/admin/icecastcompat"
	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/ingest/icecast"
	"github.com/xogium/skywave/internal/listener/httpstream"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/observe"
)

// Connection timeouts that have no configuration key.
const (
	// writeTimeout bounds the time to write a complete response.
	writeTimeout = 30 * time.Second
	// idleTimeout closes keep-alive connections with no new request.
	idleTimeout = 30 * time.Second
)

// ListenError reports that a configured address could not be bound.
type ListenError struct {
	// Address is the configured address, as written in server.listen.
	Address string
	// Err is the underlying error from the operating system.
	Err error
}

// Error names the address and the reason.
func (e *ListenError) Error() string {
	return fmt.Sprintf("could not listen on %s: %v", e.Address, e.Err)
}

// Unwrap returns the underlying error.
func (e *ListenError) Unwrap() error {
	return e.Err
}

// Server serves HTTP on every address in its configuration.
type Server struct {
	cfg    *config.Config
	log    *slog.Logger
	mounts *mount.Registry
	ingest *icecast.Handler
	stream *httpstream.Handler
	admin  *icecastcompat.Handler
	// endpoints holds Skywave's own endpoints by path; every other path
	// is a mount path. It is not modified after New.
	endpoints map[string]endpoint

	// handlers counts running request handlers. net/http stops tracking
	// a connection once a handler takes it over, so shutdown waits on
	// this as well.
	handlers sync.WaitGroup

	// onListen, when set, receives the bound addresses once every
	// listener is open. Tests use it to learn ports chosen by the OS.
	onListen func([]net.Addr)
}

// passwordChecks is how many password verifications, for sources and
// metadata updates together, may run at once; each holds the hash's
// memory cost, 64 MiB by default.
const passwordChecks = 2

// New returns a Server for a validated cfg that logs to log.
func New(cfg *config.Config, log *slog.Logger) (*Server, error) {
	mounts, err := mount.NewRegistry(cfg.MountDefaults, cfg.Mounts, cfg.Server.MaxMounts)
	if err != nil {
		return nil, err
	}
	verifier := auth.NewVerifier(passwordChecks)
	listeners := httpstream.NewHandler(httpstream.Options{
		WriteTimeout: cfg.Server.ListenerWriteTimeout.Std(),
		SendBuffer:   cfg.Server.ListenerSendBuffer,
		MaxListeners: cfg.Server.MaxListeners,
	}, log)
	svc, err := api.New(api.Options{
		Admin: cfg.Admin, Mounts: mounts, Verifier: verifier,
		Listeners: listeners.Listeners, MaxListeners: cfg.Server.MaxListeners, Log: log,
	})
	if err != nil {
		return nil, err
	}
	admin := icecastcompat.NewHandler(svc, mounts, log)
	return &Server{
		cfg:    cfg,
		log:    log,
		mounts: mounts,
		admin:  admin,
		endpoints: map[string]endpoint{
			icecastcompat.MetadataPath:    {method: http.MethodGet, handler: admin.ServeMetadata},
			icecastcompat.ListMountsPath:  {method: http.MethodGet, handler: admin.ServeListMounts},
			icecastcompat.ListClientsPath: {method: http.MethodGet, handler: admin.ServeListClients},
			icecastcompat.StatsPath:       {method: http.MethodGet, handler: admin.ServeStats},
			icecastcompat.StatsXMLPath:    {method: http.MethodGet, handler: admin.ServeStats},
			icecastcompat.KillClientPath:  {method: http.MethodGet, handler: admin.ServeKillClient},
			icecastcompat.KillSourcePath:  {method: http.MethodGet, handler: admin.ServeKillSource},
			icecastcompat.MoveClientsPath: {method: http.MethodGet, handler: admin.ServeMoveClients},
			icecastcompat.StatusJSONPath:  {method: http.MethodGet, handler: admin.ServeStatusJSON},
			api.HealthPath:                {method: http.MethodGet, handler: svc.ServeHealth},
			api.StatusPath:                {method: http.MethodGet, handler: svc.ServeStatus},
			api.MountsPath:                {method: http.MethodGet, handler: svc.ServeMounts},
			api.MountPath:                 {method: http.MethodGet, handler: svc.ServeMount},
			api.ListenersPath:             {method: http.MethodGet, handler: svc.ServeListeners},
			api.KickListenerPath:          {method: http.MethodPost, handler: svc.ServeKickListener},
			api.KillSourcePath:            {method: http.MethodPost, handler: svc.ServeKillSource},
			api.MetadataPath:              {method: http.MethodPost, handler: svc.ServeMetadata},
			api.MovePath:                  {method: http.MethodPost, handler: svc.ServeMove},
		},
		ingest: icecast.NewHandler(verifier, log),
		stream: listeners,
	}, nil
}

// Run listens on every configured address and serves connections until
// ctx is canceled, then shuts down gracefully. It returns an error if an
// address cannot be bound or a listener fails; after a cancellation it
// returns nil. A bind failure is returned as a *ListenError.
func (s *Server) Run(ctx context.Context) error {
	listeners, err := s.listen(ctx)
	if err != nil {
		return err
	}
	s.checkFileLimit(len(listeners))
	// The mounts' background work also ends when Run returns early.
	mountCtx, stopMounts := context.WithCancel(ctx)
	defer stopMounts()
	s.mounts.Start(mountCtx, s.log)

	srv := &http.Server{
		Handler:           s.track(s.recoverPanics(s.router(ctx))),
		ReadHeaderTimeout: s.cfg.Server.ReadHeaderTimeout.Std(),
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    s.cfg.Server.MaxHeaderBytes,
		ErrorLog:          slog.NewLogLogger(s.log.With(observe.ID("SW-HTTP-SERVER")).Handler(), slog.LevelWarn),
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}

	// One goroutine per listener runs its accept loop; net/http starts
	// a goroutine per accepted connection.
	serveErr := make(chan error, len(listeners))
	var wg sync.WaitGroup
	for _, ln := range listeners {
		s.log.Info("Listening for connections.", "address", ln.Addr().String())
		wg.Go(func() {
			if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				serveErr <- fmt.Errorf("the listener on %s stopped accepting connections: %w", ln.Addr(), err)
			}
		})
	}
	if s.onListen != nil {
		addrs := make([]net.Addr, len(listeners))
		for i, ln := range listeners {
			addrs[i] = ln.Addr()
		}
		s.onListen(addrs)
	}

	var runErr error
	select {
	case <-ctx.Done():
	case runErr = <-serveErr:
		// The caller logs runErr; shutting down is the response to it.
	}

	timeout := s.cfg.Server.ShutdownTimeout.Std()
	s.log.Info("Shutting down; waiting for open connections to finish.", "timeout", timeout)
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		s.log.Warn("Open connections did not finish within the shutdown timeout and were closed.",
			observe.ID("SW-SHUTDOWN-TIMEOUT"), "timeout", timeout)
		_ = srv.Close() // Close reports only listener close errors, already handled by Shutdown.
	} else if !s.waitHandlers(shutdownCtx) {
		// Taken-over connections and listener streams end on ctx's
		// cancellation; one still running is stuck and is abandoned.
		s.log.Warn("Some streaming connections did not finish within the shutdown timeout and were abandoned.",
			observe.ID("SW-SHUTDOWN-TIMEOUT"), "timeout", timeout)
	}
	wg.Wait()
	stopMounts()
	s.mounts.Wait()
	return runErr
}

// track counts next's running handlers in s.handlers.
func (s *Server) track(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.handlers.Add(1)
		defer s.handlers.Done()
		next.ServeHTTP(w, r)
	})
}

// waitHandlers waits until every request handler has returned and every
// listener stream has ended, or ctx ends, and reports whether they all
// finished. Once Shutdown has returned no new request can start, and
// streams start only inside handlers, so nothing is added during the
// wait.
func (s *Server) waitHandlers(ctx context.Context) bool {
	done := make(chan struct{})
	go func() {
		s.handlers.Wait()
		s.stream.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-ctx.Done():
		return false
	}
}

// reservedFiles is the number of file descriptors set aside for
// everything other than connections: standard streams, the
// configuration file, the runtime's own descriptors and some headroom.
const reservedFiles = 64

// fileLimit returns the open-file limit; tests replace it.
var fileLimit = openFileLimit

// checkFileLimit warns when the open-file limit cannot hold the
// configured number of listeners, one source per listed mount and per
// mount that may be created on the fly, the given number of listening
// sockets and reservedFiles.
func (s *Server) checkFileLimit(sockets int) {
	limit, ok, err := fileLimit()
	if err != nil {
		s.log.Warn("Skywave could not check the open-file limit against server.max_listeners.",
			observe.ID("SW-FILE-LIMIT-LOW"), "error", err)
		return
	}
	if !ok {
		return
	}
	need := uint64(s.cfg.Server.MaxListeners) + uint64(len(s.cfg.Mounts)) + uint64(s.cfg.Server.MaxMounts) + uint64(sockets) + reservedFiles //nolint:gosec // Validated as non-negative and bounded.
	if limit < need {
		s.log.Warn("The open-file limit is too low for server.max_listeners; connections beyond it will fail.",
			observe.ID("SW-FILE-LIMIT-LOW"), "limit", limit, "needed", need, "max_listeners", s.cfg.Server.MaxListeners)
	}
}

// listen binds every configured address. If one fails, the listeners
// already open are closed and the error names the address.
func (s *Server) listen(ctx context.Context) ([]net.Listener, error) {
	var lc net.ListenConfig
	listeners := make([]net.Listener, 0, len(s.cfg.Server.Listen))
	for _, addr := range s.cfg.Server.Listen {
		ln, err := lc.Listen(ctx, network(addr), addr)
		if err != nil {
			for _, open := range listeners {
				_ = open.Close() // Nothing was served on it; the bind error is what matters.
			}
			return nil, &ListenError{Address: addr, Err: err}
		}
		listeners = append(listeners, ln)
	}
	return listeners, nil
}

// network returns the network to bind addr on. An IPv4 or IPv6 literal
// binds only its own family, so that "0.0.0.0:p" and "[::]:p" can be used
// together; without this, Go opens "[::]:p" as a dual-stack socket that
// also claims the IPv4 port. A host name or an empty host uses "tcp",
// which for an empty host means one dual-stack socket.
func network(addr string) string {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return "tcp"
	}
	ip := net.ParseIP(host)
	switch {
	case ip == nil:
		return "tcp"
	case ip.To4() != nil:
		return "tcp4"
	default:
		return "tcp6"
	}
}

// router returns the handler that sends each request to the handler for
// its path and method. life is the server's lifetime context, which ends
// at shutdown.
func (s *Server) router(life context.Context) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if e, ok := s.endpoints[r.URL.Path]; ok {
			e.handler(w, r)
			return
		}
		var m *mount.Mount
		source := icecast.IsSourceMethod(r.Method)
		switch {
		case source:
			m = s.mounts.ForSource(r.URL.Path)
		case httpstream.IsListenerMethod(r.Method):
			m = s.mounts.Lookup(r.URL.Path)
		}
		switch {
		case m == nil:
			notFound(w, r)
		case source:
			s.ingest.Serve(life, w, r, m)
		default:
			s.stream.Serve(life, w, r, m)
		}
	})
}

// endpoint is one of Skywave's own endpoints. The handler checks the
// method itself; method names the one it serves, for the documentation
// check.
type endpoint struct {
	method  string
	handler http.HandlerFunc
}

// notFound answers requests for paths Skywave does not serve.
func notFound(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte("Not found.\n")) // The client may already be gone; nothing to do.
}

// recoverPanics logs a panic in next with the request's context and closes
// only that connection.
func (s *Server) recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			if v == http.ErrAbortHandler { //nolint:errorlint // Sentinel value passed to panic, compared as net/http does.
				panic(v)
			}
			s.log.Error("A request handler panicked; its connection was closed.",
				observe.ID("SW-HTTP-PANIC"),
				"remote", r.RemoteAddr, "method", r.Method, "path", r.URL.Path,
				"panic", fmt.Sprint(v), "stack", string(debug.Stack()))
			// ErrAbortHandler makes net/http close the connection
			// without logging the panic a second time.
			panic(http.ErrAbortHandler)
		}()
		next.ServeHTTP(w, r)
	})
}
