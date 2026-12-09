// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package server runs Skywave's network listeners and owns their
// lifecycle: it binds every configured address, serves connections until
// its context is canceled, then shuts down within a bounded time.
package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xogium/skywave/internal/admin/api"
	"github.com/xogium/skywave/internal/admin/icecastcompat"
	"github.com/xogium/skywave/internal/art"
	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/ingest/icecast"
	"github.com/xogium/skywave/internal/ingest/pump"
	"github.com/xogium/skywave/internal/ingest/relay"
	"github.com/xogium/skywave/internal/ingest/shoutcast"
	"github.com/xogium/skywave/internal/listener/httpstream"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/netx"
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
	// cfg is the configuration in effect. After New, only Run's
	// goroutine reads or replaces it.
	cfg *config.Config
	// counters are the server-wide counts /metrics exposes.
	counters *observe.Counters
	// events sends events to the event webhooks.
	events *observe.Notifier
	log    *slog.Logger
	certs  *netx.Certs
	// trusted holds the prefixes of server.trusted_proxies.
	trusted atomic.Pointer[[]netip.Prefix]
	// origins refuses requests that pages of other sites made browsers
	// send, except from server.trusted_origins.
	origins atomic.Pointer[http.CrossOriginProtection]
	// metricsFrom holds the prefixes of server.metrics_from.
	metricsFrom atomic.Pointer[[]netip.Prefix]
	mounts      *mount.Registry
	svc         *api.Service
	// art stores cover art; reloads change its limits and public URL.
	art *art.Store
	// verifier checks passwords and keeps the password backoff.
	verifier *auth.Verifier
	// limits are the connection caps of the running server, or nil
	// before Run has started.
	limits atomic.Pointer[connLimits]
	// path is the configuration file Reload reads, and logs the Switch
	// whose format and level a reload sets; either may be empty.
	path string
	logs *observe.Switch
	// reloads carries Reload's requests to Run's goroutine, which
	// closes stopping once it no longer takes them.
	reloads  chan reloadRequest
	stopping chan struct{}
	stopOnce sync.Once
	ingest   *icecast.Handler
	// relays runs the mounts' relays, from relayPlan once Run starts.
	relays    *relay.Manager
	relayPlan *relay.Plan
	// shoutcast serves the addresses that take Shoutcast sources.
	shoutcast *shoutcast.Handler
	// shoutcastAddrs holds the addresses with a shoutcast_mount, for
	// Shoutcast title updates.
	shoutcastAddrs atomic.Pointer[[]config.Endpoint]
	stream         *httpstream.Handler
	admin          *icecastcompat.Handler
	// routes decides which handler gets each request. It is not
	// modified after New.
	routes *routes

	// handlers counts running request handlers. net/http stops tracking
	// a connection once a handler takes it over, so shutdown waits on
	// this as well.
	handlers sync.WaitGroup

	// onListen, when set, receives the bound addresses once every
	// listener is open. Tests use it to learn ports chosen by the OS.
	onListen func([]net.Addr)
}

// certCheckInterval is how often the certificate files are checked for
// changes.
const certCheckInterval = time.Minute

// certFiles returns the certificate files cfg names.
func certFiles(cfg *config.Config) []netx.CertFiles {
	files := make([]netx.CertFiles, len(cfg.TLS.Certificates))
	for i, c := range cfg.TLS.Certificates {
		files[i] = netx.CertFiles{Certificate: c.CertificateFile, Key: c.KeyFile}
	}
	return files
}

// passwordChecks is how many password verifications, for sources and
// metadata updates together, may run at once; each holds the hash's
// memory cost, 64 MiB by default.
const passwordChecks = 2

// Options are the parts of a Server that do not come from its
// configuration.
type Options struct {
	// ConfigPath is the configuration file Reload reads, or empty when
	// the server cannot reload.
	ConfigPath string
	// Logs, when set, is the Switch the server's logger writes through;
	// a reload sets its format and level from the new configuration.
	Logs *observe.Switch
}

// New returns a Server for a validated cfg that logs to log.
func New(cfg *config.Config, log *slog.Logger, opt Options) (*Server, error) {
	mounts, err := mount.NewRegistry(cfg.MountDefaults, cfg.Mounts, cfg.Server.MaxMounts)
	if err != nil {
		return nil, err
	}
	certSet, err := netx.LoadCerts(certFiles(cfg))
	if err != nil {
		return nil, err
	}
	relayPlan, err := relay.Prepare(cfg.Mounts)
	if err != nil {
		return nil, err
	}
	certs := netx.NewCerts(log)
	certs.Set(certSet)
	verifier := auth.NewVerifier(passwordChecks)
	counters := &observe.Counters{}
	events := observe.NewNotifier(log)
	events.Set(webhookTargets(cfg))
	listeners := httpstream.NewHandler(listenerOptions(cfg), verifier, counters, log)
	// The API reloads through the Server, made below.
	var srv *Server
	artStore := art.NewStore(artSettings(cfg))
	svc, err := api.New(api.Options{
		Art:   artStore,
		Admin: cfg.Admin, Mounts: mounts, Verifier: verifier,
		Listeners: listeners.Listeners, MaxListeners: cfg.Server.MaxListeners, MaxListenersPerAddress: cfg.Server.MaxListenersPerAddress, BodyTimeout: cfg.Server.RequestBodyTimeout.Std(), Log: log,
		Reload: func(ctx context.Context) (api.Reloaded, []string, error) { return srv.reloadForAPI(ctx) },
	})
	if err != nil {
		return nil, err
	}
	admin := icecastcompat.NewHandler(svc, mounts, log)
	srv = &Server{
		cfg:      cfg,
		counters: counters,
		events:   events,
		log:      log,
		certs:    certs,
		mounts:   mounts,
		svc:      svc,
		art:      artStore,
		verifier: verifier,
		path:     opt.ConfigPath,
		logs:     opt.Logs,
		reloads:  make(chan reloadRequest),
		stopping: make(chan struct{}),
		admin:    admin,
		routes: &routes{fixed: map[string]endpoint{
			icecastcompat.MetadataPath:       {method: http.MethodGet, handler: admin.ServeMetadata, acts: true},
			icecastcompat.ShoutcastTitlePath: {method: http.MethodGet, handler: admin.ServeShoutcastTitle, acts: true},
			icecastcompat.ListMountsPath:     {method: http.MethodGet, handler: admin.ServeListMounts},
			icecastcompat.ListClientsPath:    {method: http.MethodGet, handler: admin.ServeListClients},
			icecastcompat.StatsPath:          {method: http.MethodGet, handler: admin.ServeStats},
			icecastcompat.StatsXMLPath:       {method: http.MethodGet, handler: admin.ServeStats},
			icecastcompat.KillClientPath:     {method: http.MethodGet, handler: admin.ServeKillClient, acts: true},
			icecastcompat.KillSourcePath:     {method: http.MethodGet, handler: admin.ServeKillSource, acts: true},
			icecastcompat.MoveClientsPath:    {method: http.MethodGet, handler: admin.ServeMoveClients, acts: true},
			icecastcompat.StatusJSONPath:     {method: http.MethodGet, handler: admin.ServeStatusJSON},
			api.HealthPath:                   {method: http.MethodGet, handler: svc.ServeHealth},
			MetricsPath:                      {method: http.MethodGet, handler: func(w http.ResponseWriter, r *http.Request) { srv.serveMetrics(w, r) }},
			api.StatusPath:                   {method: http.MethodGet, handler: svc.ServeStatus},
			api.MountsPath:                   {method: http.MethodGet, handler: svc.ServeMounts},
			api.MountPath:                    {method: http.MethodGet, handler: svc.ServeMount},
			api.ListenersPath:                {method: http.MethodGet, handler: svc.ServeListeners},
			api.KickListenerPath:             {method: http.MethodPost, handler: svc.ServeKickListener},
			api.KillSourcePath:               {method: http.MethodPost, handler: svc.ServeKillSource},
			api.MetadataPath:                 {method: http.MethodPost, handler: svc.ServeMetadata},
			api.MovePath:                     {method: http.MethodPost, handler: svc.ServeMove},
			api.ReloadPath:                   {method: http.MethodPost, handler: svc.ServeReload},
		}, prefix: map[string]mountEndpoint{
			"art": {methods: []string{http.MethodGet, http.MethodHead}, pattern: "/art/{mount}/{hash}.{ext}", handler: svc.ServeArt},
			"hls": {methods: []string{http.MethodGet, http.MethodHead}, pattern: "/hls/{mount}/{seq}.{ext}", serve: func(_ context.Context, w http.ResponseWriter, r *http.Request, mountPath, name string) {
				srv.serveHLSSegment(w, r, mountPath, name)
			}},
		}, sub: map[string]mountEndpoint{
			"hls.m3u8": {methods: []string{http.MethodGet, http.MethodHead}, pattern: "/{mount}/hls.m3u8", serve: func(life context.Context, w http.ResponseWriter, r *http.Request, mountPath, _ string) {
				srv.serveHLSPlaylist(life, w, r, mountPath)
			}},
			"metadata":         {methods: []string{http.MethodGet, http.MethodPost}, pattern: "/{mount}/metadata", handler: svc.ServeMountMetadata},
			"metadata-history": {methods: []string{http.MethodGet}, pattern: "/{mount}/metadata-history", handler: svc.ServeMetadataHistory},
		}},
		ingest:    icecast.NewHandler(verifier, counters, events, log),
		shoutcast: shoutcast.NewHandler(verifier, mounts, counters, events, log),
		relays:    relay.NewManager(relay.Options{Mounts: mounts, Pump: pump.New(counters, events), Events: events, Log: log, Art: artStore}),
		relayPlan: relayPlan,
		stream:    listeners,
	}
	origins, err := cfg.Server.CrossOrigin()
	if err != nil {
		return nil, err
	}
	srv.setTrusted(cfg, origins)
	srv.setMetricsFrom(cfg)
	srv.setShoutcastAddrs(cfg)
	admin.SetShoutcastMounts(srv.shoutcastMountFor)
	return srv, nil
}

// Run listens on every configured address and serves connections until
// ctx is canceled, then shuts down gracefully. It returns a *ListenError
// if an address cannot be bound, and nil after a cancellation; an error
// accepting connections is logged and retried, never returned.
func (s *Server) Run(ctx context.Context) error {
	defer s.stop()
	sockets, err := s.listen(ctx, s.cfg.Server.Endpoints())
	if err != nil {
		return err
	}
	s.checkFileLimit(len(sockets))
	// The mounts' background work also ends when Run returns early.
	mountCtx, stopMounts := context.WithCancel(ctx)
	defer stopMounts()
	s.mounts.Start(mountCtx, s.log, s.events)
	// Events go on being sent while connections close, and are given
	// a last chance to be sent once they have.
	eventsCtx, stopEvents := context.WithCancel(context.WithoutCancel(ctx))
	defer func() {
		stopEvents()
		s.events.Wait()
	}()
	s.events.Start(eventsCtx)
	// Relays end with ctx, like connected sources.
	s.relays.Start(ctx, s.relayPlan)
	s.relayPlan = nil

	r := &running{ctx: ctx}
	r.acceptor = acceptor{current: r.current.Load, log: s.log, ctx: ctx, counters: s.counters,
		limits: newConnLimits(s.cfg.Server.MaxConnectionsPerAddress, s.log, s.counters),
		tls: &tls.Config{
			GetCertificate: s.certs.GetCertificate,
			// Without HTTP/2, a listener's stream is written by its own
			// writer on the connection taken over from net/http, which
			// keeps listeners within their memory budget.
			NextProtos:   []string{"http/1.1"},
			MinVersion:   tls.VersionTLS12,
			CipherSuites: tls12Suites,
		},
		tlsHTTP2: &tls.Config{
			GetCertificate: s.certs.GetCertificate,
			// A stream on an HTTP/2 connection is written through the
			// response, at the cost of net/http's per-connection
			// HTTP/2 state.
			NextProtos:   []string{"h2", "http/1.1"},
			MinVersion:   tls.VersionTLS12,
			CipherSuites: tls12Suites,
		},
	}
	r.acceptor.shoutcast = func(c net.Conn, mountPath, address string) { s.serveShoutcast(ctx, &r.acceptor, c, mountPath, address) }
	s.limits.Store(r.acceptor.limits)
	r.setAcceptOptions(s.cfg)
	r.acceptor.limits.maxOpen.Store(connectionCap(len(sockets)))
	r.serving.Go(func() { s.certs.Watch(ctx, certCheckInterval) })
	r.startGeneration(s, sockets[0].ln.Addr())
	for _, sk := range sockets {
		r.serve(s, sk)
	}
	if s.onListen != nil {
		addrs := make([]net.Addr, len(sockets))
		for i, sk := range sockets {
			addrs[i] = sk.ln.Addr()
		}
		s.onListen(addrs)
	}

loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case req := <-s.reloads:
			done, err := r.apply(s, req.cfg)
			req.reply <- reloadReply{done: done, err: err}
		}
	}
	s.stop()

	timeout := s.cfg.Server.ShutdownTimeout.Std()
	s.log.Info("Shutting down; waiting for open connections to finish.", "timeout", timeout)
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	for _, sk := range r.sockets {
		_ = sk.ln.Close() // Stops accepting; a close error leaves nothing to do.
		<-sk.done
	}
	if !r.shutdown(shutdownCtx) {
		s.log.Warn("Open connections did not finish within the shutdown timeout and were closed.",
			observe.ID("SW-SHUTDOWN-TIMEOUT"), "timeout", timeout)
	} else if !s.waitHandlers(shutdownCtx) {
		// Taken-over connections and listener streams end on ctx's
		// cancellation; one still running is stuck and is abandoned.
		s.log.Warn("Some streaming connections did not finish within the shutdown timeout and were abandoned.",
			observe.ID("SW-SHUTDOWN-TIMEOUT"), "timeout", timeout)
	}
	r.serving.Wait()
	s.relays.Wait()
	stopMounts()
	s.mounts.Wait()
	flushCtx, cancelFlush := context.WithTimeout(context.WithoutCancel(ctx), observe.EventTimeout)
	defer cancelFlush()
	s.events.Flush(flushCtx)
	return nil
}

// running is the state of Run: the bound sockets and the HTTP servers.
// Only Run's goroutine changes it, except that a retired generation
// removes itself from generations under genMu.
type running struct {
	ctx context.Context
	// sockets are the bound addresses, in the order of server.listen.
	sockets []*socket
	// generations holds the HTTP servers that may still have
	// connections, the newest last; the newest takes new connections,
	// and the others finish those they have and are then dropped.
	// genMu guards it, since a retired generation drops itself.
	genMu       sync.Mutex
	generations []*generation
	// current is the newest generation's queue, for the accept loops.
	current atomic.Pointer[connQueue]
	// serving tracks the accept loops and the HTTP servers' Serve calls.
	serving sync.WaitGroup
	// acceptor is what the accept loops share.
	acceptor acceptor
}

// setAcceptOptions gives the accept loops cfg's PROXY settings.
func (r *running) setAcceptOptions(cfg *config.Config) {
	from := cfg.Server.ProxyPrefixes()
	r.acceptor.proxyFrom.Store(&from)
	r.acceptor.headerTimeout.Store(int64(cfg.Server.ReadHeaderTimeout.Std()))
	r.acceptor.maxHeaderBytes.Store(int64(cfg.Server.MaxHeaderBytes))
	exempt := append(cfg.Server.TrustedPrefixes(), from...)
	r.acceptor.limits.exempt.Store(&exempt)
	r.acceptor.limits.perAddress.SetLimit(cfg.Server.MaxConnectionsPerAddress)
}

// startGeneration starts an HTTP server with the server's current
// configuration, which takes every connection accepted from then on.
func (r *running) startGeneration(s *Server, addr net.Addr) {
	g := &generation{queue: newConnQueue(addr), srv: &http.Server{
		Handler:           s.track(s.forwarded(s.recoverPanics(s.closeUnreadBodies(nameServer(s.router(r.ctx)))))),
		ReadHeaderTimeout: s.cfg.Server.ReadHeaderTimeout.Std(),
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    s.cfg.Server.MaxHeaderBytes,
		ErrorLog:          slog.NewLogLogger(s.log.With(observe.ID("SW-HTTP-SERVER")).Handler(), slog.LevelWarn),
		BaseContext:       func(net.Listener) context.Context { return r.ctx },
	}}
	g.srv.ConnState = func(_ net.Conn, state http.ConnState) { r.connState(g, state) }
	r.serving.Go(func() {
		// Serve ends with ErrServerClosed at shutdown, or net.ErrClosed
		// when a newer generation replaced this one; neither is a
		// failure, and the queue can fail no other way. Serve counts
		// each connection it accepts before it returns, so once it has
		// the generation gets no new ones.
		_ = g.srv.Serve(g.queue)
		g.stopped.Store(true)
		r.dropIfDone(g)
	})
	old := r.current.Swap(g.queue)
	r.genMu.Lock()
	r.generations = append(r.generations, g)
	r.genMu.Unlock()
	if old != nil {
		_ = old.Close() // Closing a queue cannot fail.
	}
}

// connState counts g's connections: it is the ConnState hook of g's
// server. A connection taken over by a handler is not the server's any
// more. Once a retired generation has none left, it is dropped.
func (r *running) connState(g *generation, state http.ConnState) {
	switch state {
	case http.StateNew:
		g.conns.Add(1)
	case http.StateHijacked, http.StateClosed:
		g.conns.Add(-1)
		r.dropIfDone(g)
	}
}

// dropIfDone drops g from the generations when it takes no new
// connections, because a newer one replaced it, and has none left, so that reloads do not keep old
// servers without end. Its connections otherwise keep being served
// with the settings they were accepted with, until they close.
func (r *running) dropIfDone(g *generation) {
	if !g.stopped.Load() || g.conns.Load() > 0 {
		return
	}
	r.genMu.Lock()
	defer r.genMu.Unlock()
	r.generations = slices.DeleteFunc(r.generations, func(o *generation) bool { return o == g })
}

// serve starts the accept loop of sk.
func (r *running) serve(s *Server, sk *socket) {
	s.log.Info("Listening for connections.", "address", sk.ln.Addr().String())
	r.sockets = append(r.sockets, sk)
	r.serving.Go(func() { sk.accept(&r.acceptor) })
}

// shutdown shuts every generation down, as http.Server.Shutdown does,
// and reports whether their connections finished before ctx ended; the
// rest are closed.
func (r *running) shutdown(ctx context.Context) bool {
	clean := true
	var mu sync.Mutex
	var wg sync.WaitGroup
	r.genMu.Lock()
	generations := slices.Clone(r.generations)
	r.genMu.Unlock()
	for _, g := range generations {
		wg.Go(func() {
			if err := g.srv.Shutdown(ctx); err != nil {
				_ = g.srv.Close() // Close reports only listener close errors, already handled by Shutdown.
				mu.Lock()
				clean = false
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return clean
}

// stop records that Run no longer takes reload requests.
func (s *Server) stop() { s.stopOnce.Do(func() { close(s.stopping) }) }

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

// listen binds every endpoint's address. If one fails, the sockets
// already bound are closed and the error names the address.
func (s *Server) listen(ctx context.Context, endpoints []config.Endpoint) ([]*socket, error) {
	var lc net.ListenConfig
	sockets := make([]*socket, 0, len(endpoints))
	for _, ep := range endpoints {
		addr := ep.Address
		ln, err := lc.Listen(ctx, network(addr), addr)
		if err != nil {
			for _, open := range sockets {
				_ = open.ln.Close() // Nothing was served on it; the bind error is what matters.
			}
			return nil, &ListenError{Address: addr, Err: err}
		}
		sk := &socket{address: addr, ln: ln, done: make(chan struct{})}
		sk.setMode(ep)
		sockets = append(sockets, sk)
	}
	return sockets, nil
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

// router returns the handler that sends each request to the handler
// that routes.match picks for its path. life is the server's lifetime
// context, which ends at shutdown.
func (s *Server) router(life context.Context) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt := s.routes.match(r.URL.Path)
		if s.crossSite(w, r, rt.kind == routeFixed && rt.fixed.acts) {
			return
		}
		switch rt.kind {
		case routeFixed:
			rt.fixed.handler(w, r)
		case routePrefix, routeSubresource:
			if rt.endpoint.serve != nil {
				rt.endpoint.serve(life, w, r, rt.mountPath, rt.name)
				return
			}
			rt.endpoint.handler(w, r, rt.mountPath, rt.name)
		default:
			s.serveMount(life, w, r)
		}
	})
}

// serveMount sends a request for a mount path to the source handler or
// the listener handler, by its method, or answers 404 when there is no
// such mount for it.
func (s *Server) serveMount(life context.Context, w http.ResponseWriter, r *http.Request) {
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
}

// serveHLSPlaylist sends a request for a mount's HLS playlist to the
// listener handler, or answers 404 when there is no such mount.
func (s *Server) serveHLSPlaylist(life context.Context, w http.ResponseWriter, r *http.Request, mountPath string) {
	m := s.mounts.Lookup(mountPath)
	if m == nil {
		notFound(w, r)
		return
	}
	s.stream.ServeHLSPlaylist(life, w, r, m)
}

// serveHLSSegment sends a request for one of a mount's HLS segments to
// the listener handler, or answers 404 when there is no such mount.
func (s *Server) serveHLSSegment(w http.ResponseWriter, r *http.Request, mountPath, name string) {
	m := s.mounts.Lookup(mountPath)
	if m == nil {
		notFound(w, r)
		return
	}
	s.stream.ServeHLSSegment(w, r, m, name)
}

// notFound answers requests for paths Skywave does not serve.
func notFound(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte("Not found.\n")) // The client may already be gone; nothing to do.
}

// setTrusted stores cfg's server.trusted_proxies for forwarded, and
// origins, made from its server.trusted_origins, for crossSite.
func (s *Server) setTrusted(cfg *config.Config, origins *http.CrossOriginProtection) {
	trusted := cfg.Server.TrustedPrefixes()
	s.trusted.Store(&trusted)
	s.origins.Store(origins)
}

// crossSite answers 403 and reports true when a browser sent r for a
// page of another site than Skywave's own, or than one in
// server.trusted_origins, and r could change something: its method is
// not GET, HEAD or OPTIONS, or acts is set. A browser sends cached Basic
// credentials with such a request, so without this a page anywhere could
// make an administrator's browser act for it. Encoders, scripts and
// skywave ctl send neither Sec-Fetch-Site nor Origin and are let through.
func (s *Server) crossSite(w http.ResponseWriter, r *http.Request, acts bool) bool {
	check := r
	if acts {
		post := *r
		post.Method = http.MethodPost
		check = &post
	}
	err := s.origins.Load().Check(check)
	if err == nil {
		return false
	}
	s.log.Warn("A request was refused because a page of another site made a browser send it.", observe.ID("SW-CROSS-SITE-REFUSED"),
		"remote", r.RemoteAddr, "method", r.Method, "path", r.URL.Path, "origin", r.Header.Get("Origin"), "sec_fetch_site", r.Header.Get("Sec-Fetch-Site"))
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusForbidden)
	_, _ = w.Write([]byte("Skywave refuses requests that a page of another site makes a browser send; list that site's origin in server.trusted_origins to allow it.\n")) // The client may already be gone; nothing to do.
	return true
}

// forwarded replaces a request's RemoteAddr with the client's address
// from X-Forwarded-For when the request came from a trusted proxy, so
// that everything after it sees the client. The proxy does not pass on
// the client's port, so the port is 0.
func (s *Server) forwarded(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if trusted := *s.trusted.Load(); len(trusted) > 0 {
			if peer, err := netip.ParseAddrPort(r.RemoteAddr); err == nil {
				if client := netx.ForwardedClient(peer.Addr(), r.Header.Values("X-Forwarded-For"), trusted); client != peer.Addr().Unmap() {
					forwarded := *r
					forwarded.RemoteAddr = netip.AddrPortFrom(client, 0).String()
					r = &forwarded
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

// nameServer adds the header Server: Skywave to every response of next,
// without a version, which would tell anyone which known bugs the build
// has.
func nameServer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Server", "Skywave")
		next.ServeHTTP(w, r)
	})
}

// closeUnreadBodies marks the answer to every HTTP/1 request with a body
// as closing its connection, until the handler takes the mark off, as
// it does once it has read the body to its end. When the handler
// returns with the mark still on, the connection's read deadline is set
// to now, so that net/http stops reading what is left of the body. Else
// it would read up to 256 KiB more of an unread body, such as that of a
// request refused for its credentials, before sending the answer or
// closing, for as long as the client takes to send it. HTTP/2 does not
// wait for unread bodies, and treats Connection: close as a reason to
// end every stream of the connection.
func (s *Server) closeUnreadBodies(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 1 || r.ContentLength == 0 {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Connection", "close")
		next.ServeHTTP(w, r)
		if w.Header().Get("Connection") != "close" {
			return
		}
		err := http.NewResponseController(w).SetReadDeadline(time.Now())
		if err != nil && !errors.Is(err, http.ErrHijacked) && !errors.Is(err, http.ErrNotSupported) {
			s.log.Debug("The rest of a request body that was not read could not be cut short, so the connection may stay open until it arrives.",
				"remote", r.RemoteAddr, "path", r.URL.Path, "error", err)
		}
	})
}

// setShoutcastAddrs stores the addresses of cfg that have a
// shoutcast_mount.
func (s *Server) setShoutcastAddrs(cfg *config.Config) {
	var eps []config.Endpoint
	for _, ep := range cfg.Server.Endpoints() {
		if ep.ShoutcastMount != "" {
			eps = append(eps, ep)
		}
	}
	s.shoutcastAddrs.Store(&eps)
}

// shoutcastMountFor returns the shoutcast_mount that a Shoutcast title
// update without a stream ID, arriving on the address local, is for.
// Encoders send their titles to the port one below the one they stream
// to, so the Shoutcast address on local's port plus one decides; without
// one, the update is for the only shoutcast_mount there is, if all
// Shoutcast addresses share one.
func (s *Server) shoutcastMountFor(local net.Addr) (string, bool) {
	eps := *s.shoutcastAddrs.Load()
	only := func(eps []config.Endpoint) (string, bool) {
		if len(eps) == 0 {
			return "", false
		}
		for _, ep := range eps[1:] {
			if ep.ShoutcastMount != eps[0].ShoutcastMount {
				return "", false
			}
		}
		return eps[0].ShoutcastMount, true
	}
	if local == nil {
		return only(eps)
	}
	if _, lport, err := net.SplitHostPort(local.String()); err == nil {
		want := ""
		if n, err := strconv.Atoi(lport); err == nil {
			want = strconv.Itoa(n + 1)
		}
		var next []config.Endpoint
		for _, ep := range eps {
			if _, port, err := net.SplitHostPort(ep.Address); err == nil && port == want {
				next = append(next, ep)
			}
		}
		if path, ok := only(next); ok {
			return path, true
		}
	}
	return only(eps)
}

// serveShoutcast serves c, a connection to an address whose
// shoutcast_mount is mountPath, on a goroutine that shutdown waits for
// like a request handler. A panic there is logged and closes only c.
func (s *Server) serveShoutcast(life context.Context, a *acceptor, c net.Conn, mountPath, address string) {
	opt := shoutcast.Options{
		Mount: mountPath, Address: address,
		HeaderTimeout: time.Duration(a.headerTimeout.Load()), MaxHeaderBytes: int(a.maxHeaderBytes.Load()),
	}
	s.handlers.Go(func() {
		defer func() {
			if v := recover(); v != nil {
				_ = c.Close() // The connection is abandoned.
				s.log.Error("The handler of a Shoutcast source panicked; its connection was closed.",
					observe.ID("SW-HTTP-PANIC"), "remote", c.RemoteAddr().String(), "address", address,
					"panic", fmt.Sprint(v), "stack", string(debug.Stack()))
			}
		}()
		s.shoutcast.Serve(life, c, opt)
	})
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

// artSettings returns the cover art store's settings from cfg's
// [server] table.
func artSettings(cfg *config.Config) art.Settings {
	return art.Settings{
		MaxBytes:  cfg.Server.ArtMaxBytes,
		MaxTotal:  cfg.Server.ArtTotalBytes,
		PublicURL: strings.TrimRight(cfg.Server.PublicURL, "/"),
	}
}

// tls12Suites are the cipher suites offered over TLS 1.2: ECDHE key
// exchange with AES-GCM or ChaCha20-Poly1305 only. Go's defaults also
// include two CBC suites, whose MAC-then-encrypt construction is what
// attacks such as Lucky Thirteen target; every client that supports
// TLS 1.2 well also supports these. TLS 1.3 suites are not configurable
// and are all AEAD.
var tls12Suites = []uint16{
	tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
	tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
	tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256,
	tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
	tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
	tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256,
}
