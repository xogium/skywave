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
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xogium/skywave/internal/admin/api"
	"github.com/xogium/skywave/internal/admin/icecastcompat"
	"github.com/xogium/skywave/internal/admin/web"
	"github.com/xogium/skywave/internal/art"
	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/configfile"
	"github.com/xogium/skywave/internal/ingest/icecast"
	"github.com/xogium/skywave/internal/ingest/pump"
	"github.com/xogium/skywave/internal/ingest/relay"
	"github.com/xogium/skywave/internal/ingest/shoutcast"
	"github.com/xogium/skywave/internal/ingest/srt"
	"github.com/xogium/skywave/internal/keys"
	"github.com/xogium/skywave/internal/listener/httpstream"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/netx"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/sdnotify"
	"github.com/xogium/skywave/internal/state"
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
	// destinations decides where relays and event webhooks may
	// connect.
	destinations *netx.Destinations
	// trusted holds the prefixes of server.trusted_proxies.
	trusted atomic.Pointer[[]netip.Prefix]
	// altSvc holds the UDP addresses that accept HTTP/3 now, which
	// announceHTTP3 tells clients of.
	altSvc atomic.Pointer[[]altSvcAddr]
	// origins refuses requests that pages of other sites made browsers
	// send, except from server.trusted_origins.
	origins atomic.Pointer[http.CrossOriginProtection]
	// originNames holds server.trusted_origins as written, for
	// browserNavigated.
	originNames atomic.Pointer[[]string]
	// metricsFrom holds the prefixes of server.metrics_from.
	metricsFrom atomic.Pointer[[]netip.Prefix]
	mounts      *mount.Registry
	svc         *api.Service
	// pages is the web admin, which keeps TOTP setups in the state
	// directory.
	pages *web.Handler
	// state is the store pages uses, or nil without one. Once Run has
	// started, only its goroutine reads or changes it.
	state *state.Store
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
	// srt serves the addresses that take SRT sources.
	srt *srt.Handler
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
	// bind, when set, opens the TCP addresses to listen on in place of
	// the operating system, so that a test can serve connections that
	// need no network.
	bind func(address string) (net.Listener, error)
	// notifier tells the service manager how the server is doing; nil
	// sends nothing.
	notifier *sdnotify.Notifier
	// watchdogInterval is Options.Watchdog.
	watchdogInterval time.Duration
	// allowed is Options.Allowed.
	allowed func(*config.Config) []string
	// afterLoad, when set, runs on Run's goroutine once a reload has
	// read the file and before it applies it, so that tests can hold a
	// reload there.
	afterLoad func()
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

// openCache opens the cache of HLS segments when a mount of cfg keeps
// its rewind on disk. An open one stays where it is: openCache reports
// whether cfg names another directory, which waits for the next start.
func (s *Server) openCache(cfg *config.Config) (pending bool, err error) {
	if !cfg.NeedsCache() {
		return false, nil
	}
	cache := s.mounts.HLSCache()
	if err := cache.Open(cfg.Server.CacheDir, s.log); err != nil {
		return false, err
	}
	if dir := cache.Dir(); dir != cfg.Server.CacheDir {
		s.log.Info("The new server.cache_dir applies when Skywave next starts; HLS segments stay in the directory used now.", "used", dir, "configured", cfg.Server.CacheDir)
		return true, nil
	}
	return false, nil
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
	// Notifier, when set, is told when the server is ready, reloading
	// and stopping, as systemd's Type=notify expects.
	Notifier *sdnotify.Notifier
	// Watchdog, when positive and Notifier is set, is the interval
	// within which the service manager expects to be told that the
	// server is healthy, from sdnotify.Watchdog.
	Watchdog time.Duration
	// Allowed, when set, returns a problem for each thing that a
	// reloaded configuration needs and that the process may no longer
	// reach, such as a file outside what Landlock allows; a reload with
	// problems is rejected.
	Allowed func(*config.Config) []string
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
	// Relays and event webhooks connect only where
	// server.allow_private_destinations allows; reloads change it.
	destinations := new(netx.Destinations)
	destinations.SetAllowPrivate(cfg.Server.AllowPrivateDestinations)
	events := observe.NewNotifier(log, destinations.DialContext)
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
	var editor *configfile.Editor
	if opt.ConfigPath != "" {
		editor = configfile.NewEditor(opt.ConfigPath, CheckFiles)
	}
	pages := web.New(web.Options{Service: svc, Log: log, Config: editor})
	pages.SetEditing(cfg.Admin.EditConfig)
	pages.SetPublicURL(cfg.Server.PublicURL)
	store, err := openState(cfg, log)
	if err != nil {
		return nil, err
	}
	rp, err := openKeys(cfg)
	if err != nil {
		return nil, err
	}
	pages.SetState(store, cfg.Admin.RequireTwoStep, rp)
	srv = &Server{
		state:            store,
		cfg:              cfg,
		counters:         counters,
		events:           events,
		log:              log,
		certs:            certs,
		mounts:           mounts,
		svc:              svc,
		pages:            pages,
		art:              artStore,
		verifier:         verifier,
		path:             opt.ConfigPath,
		allowed:          opt.Allowed,
		notifier:         opt.Notifier,
		watchdogInterval: opt.Watchdog,
		logs:             opt.Logs,
		reloads:          make(chan reloadRequest),
		stopping:         make(chan struct{}),
		admin:            admin,
		ingest:           icecast.NewHandler(verifier, counters, events, log),
		shoutcast:        shoutcast.NewHandler(verifier, mounts, counters, events, log),
		srt:              srt.NewHandler(verifier, mounts, counters, events, log),
		relays:           relay.NewManager(relay.Options{Mounts: mounts, Pump: pump.New(counters, events), Events: events, Log: log, Art: artStore, Dial: destinations.DialContext}),
		destinations:     destinations,
		relayPlan:        relayPlan,
		stream:           listeners,
	}
	srv.routes = srv.routeTable()
	origins, err := cfg.Server.CrossOrigin()
	if err != nil {
		return nil, err
	}
	srv.setTrusted(cfg, origins)
	applyMemoryLimit(cfg)
	srv.setMetricsFrom(cfg)
	srv.setShoutcastAddrs(cfg)
	admin.SetShoutcastMounts(srv.shoutcastMountFor)
	listeners.LimitFiles(func(addr netip.Addr) func() {
		if l := srv.limits.Load(); l != nil {
			return l.openFile(addr)
		}
		return func() {}
	})
	return srv, nil
}

// Run listens on every configured address and serves connections until
// ctx is canceled, then shuts down gracefully. It returns a *ListenError
// if an address cannot be bound, and nil after a cancellation; an error
// accepting connections is logged and retried, never returned.
func (s *Server) Run(ctx context.Context) error {
	defer s.stop()
	if _, err := s.openCache(s.cfg); err != nil {
		return err
	}
	defer func() {
		if err := s.mounts.HLSCache().Close(); err != nil {
			s.log.Warn("The HLS segments kept on disk could not all be removed; the next start removes them.",
				observe.ID("SW-HLS-CACHE-NOT-REMOVED"), "error", err)
		}
	}()
	sockets, err := s.listen(ctx, s.cfg.Server.Endpoints())
	if err != nil {
		return err
	}
	quicSockets, err := s.listenQUIC(ctx, s.cfg.Server.Endpoints(), nil, s.cfg)
	if err != nil {
		for _, sk := range sockets {
			_ = sk.ln.Close() // Nothing was served on it; the bind error is what matters.
		}
		return err
	}
	srtListeners, err := s.listenSRT(s.cfg.Server.SRT)
	if err != nil {
		for _, sk := range sockets {
			_ = sk.ln.Close() // Nothing was served on it; the bind error is what matters.
		}
		for _, q := range quicSockets {
			_ = q.endpoint.Close() // Nothing was served on it; the bind error is what matters.
		}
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
		// Without HTTP/2, a listener's stream is written by its own
		// writer on the connection taken over from net/http, which
		// keeps listeners within their memory budget.
		tls: s.tlsConfig("http/1.1"),
		// A stream on an HTTP/2 connection is written through the
		// response, at the cost of net/http's per-connection HTTP/2
		// state.
		tlsHTTP2: s.tlsConfig("h2", "http/1.1"),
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
	for _, q := range quicSockets {
		r.serveQUIC(s, q)
	}
	r.publishQUIC(s)
	for _, l := range srtListeners {
		r.serveSRT(s, l)
	}
	r.srtTables = slices.Clone(s.cfg.Server.SRT)
	if s.onListen != nil {
		addrs := make([]net.Addr, 0, len(sockets)+len(quicSockets)+len(srtListeners))
		for _, sk := range sockets {
			addrs = append(addrs, sk.ln.Addr())
		}
		for _, q := range quicSockets {
			addrs = append(addrs, q.endpoint.Addr())
		}
		for _, l := range srtListeners {
			addrs = append(addrs, l.Addr())
		}
		s.onListen(addrs)
	}
	s.notify(sdnotify.Ready, sdnotify.Status("Serving."))
	if s.notifier != nil && s.watchdogInterval > 0 {
		s.log.Info("The service watchdog is on: Skywave checks that it can serve, and tells the service manager so, every quarter of the interval.",
			"interval", s.watchdogInterval)
		w := &watchdog{interval: s.watchdogInterval, checks: s.watchdogChecks(r), log: s.log,
			ping: func() error { return s.notifier.Notify(sdnotify.WatchdogPing) }}
		go w.run(s.stopping)
	}

loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case req := <-s.reloads:
			s.notify(sdnotify.Reloading()...)
			done, err := r.loadAndApply(s)
			s.logOutcome(done, err)
			s.notify(sdnotify.Ready, sdnotify.Status(reloadStatus(err, time.Now())))
			req.reply <- reloadReply{done: done, err: err}
		}
	}
	s.stop()

	timeout := s.cfg.Server.ShutdownTimeout.Std()
	// Connections get timeout to finish, and events EventTimeout to be
	// sent after them; the rest of the shutdown takes moments.
	s.notify(sdnotify.Stopping, sdnotify.Status("Shutting down; waiting for open connections to finish."),
		sdnotify.ExtendTimeout(timeout+observe.EventTimeout+stopMargin))
	s.log.Info("Shutting down; waiting for open connections to finish.", "timeout", timeout)
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	for _, sk := range r.sockets {
		_ = sk.ln.Close() // Stops accepting; a close error leaves nothing to do.
		<-sk.done
	}
	for _, q := range r.quic {
		stopQUIC(s, q)
	}
	// SRT sources share their address's socket; ctx has already ended
	// their streams, and closing the sockets ends their connections.
	r.closeSRT()
	// HTTP/3 clients are told to send no new requests; the connections
	// still open once every handler has returned are closed below.
	waitGoAway := r.goAwayQUIC(shutdownCtx)
	if !r.shutdown(shutdownCtx) {
		s.log.Warn("Open connections did not finish within the shutdown timeout and were closed.",
			observe.ID("SW-SHUTDOWN-TIMEOUT"), "timeout", timeout)
	} else if !s.waitHandlers(shutdownCtx) {
		// Taken-over connections and listener streams end on ctx's
		// cancellation; one still running is stuck and is abandoned.
		s.log.Warn("Some streaming connections did not finish within the shutdown timeout and were abandoned.",
			observe.ID("SW-SHUTDOWN-TIMEOUT"), "timeout", timeout)
	}
	r.closeQUIC(s)
	waitGoAway()
	r.serving.Wait()
	s.relays.Wait()
	stopMounts()
	s.mounts.Wait()
	flushCtx, cancelFlush := context.WithTimeout(context.WithoutCancel(ctx), observe.EventTimeout)
	defer cancelFlush()
	s.events.Flush(flushCtx)
	return nil
}

// stop records that Run no longer takes reload requests.
func (s *Server) stop() { s.stopOnce.Do(func() { close(s.stopping) }) }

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

// listen binds every endpoint's address. If one fails, the sockets
// already bound are closed and the error names the address.
func (s *Server) listen(ctx context.Context, endpoints []config.Endpoint) ([]*socket, error) {
	bind := s.bind
	if bind == nil {
		bind = func(address string) (net.Listener, error) {
			var lc net.ListenConfig
			return lc.Listen(ctx, network(address), address)
		}
	}
	sockets := make([]*socket, 0, len(endpoints))
	for _, ep := range endpoints {
		addr := ep.Address
		ln, err := bind(addr)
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

// artSettings returns the cover art store's settings from cfg's
// [server] table.
func artSettings(cfg *config.Config) art.Settings {
	return art.Settings{
		MaxBytes:  cfg.Server.ArtMaxBytes,
		MaxTotal:  cfg.Server.ArtTotalBytes,
		PublicURL: strings.TrimRight(cfg.Server.PublicURL, "/"),
	}
}

// watchdogChecks returns what the watchdog checks before it tells the
// service manager that the server is healthy: that every lock taken
// while accepting connections, serving listeners and sources, checking
// passwords and serving the web admin can be taken, and that no accept
// loop is stuck handing a connection on. None of these waits for I/O,
// so each passes within moments unless something is stuck for good.
//
// What only a reload or a shutdown needs is left out: a reload stuck
// reading a file on an unreachable file system leaves Skywave serving,
// and a restart could not read the file either. So are the state file,
// whose lock may wait for skywave reset-two-step, the log, whose writes
// wait for the journal, and SRT listeners and relays, whose locks wait
// for their sockets to close.
func (s *Server) watchdogChecks(r *running) []watchdogCheck {
	lock := func(probe func()) func() error {
		return func() error {
			probe()
			return nil
		}
	}
	return []watchdogCheck{
		{name: "accept loops", run: func() error { return r.acceptStuck(time.Now(), s.watchdogInterval/2) }},
		{name: "connection limits", run: lock(func() { s.limits.Load().probe() })},
		{name: "mounts", run: lock(s.mounts.Probe)},
		{name: "password checks", run: lock(s.verifier.Probe)},
		{name: "listeners", run: lock(s.stream.Probe)},
		{name: "web admin", run: lock(s.pages.Probe)},
	}
}

// stopMargin is the time a shutdown is given, beyond the shutdown
// timeout and the time to send the last events, for closing listeners
// and waiting for background work.
const stopMargin = 10 * time.Second

// notify sends fields to the service manager, logging a failure: the
// server goes on, but the service manager may misjudge its state.
func (s *Server) notify(fields ...string) {
	if err := s.notifier.Notify(fields...); err != nil {
		s.log.Warn("Skywave could not tell the service manager how it is doing, so the manager may misjudge its state.",
			observe.ID("SW-SYSTEMD-NOTIFY-FAILED"), "notification", fields[0], "error", err)
	}
}

// reloadStatus returns the service status after a reload at now that
// ended with err.
func reloadStatus(err error, now time.Time) string {
	at := now.UTC().Format("2006-01-02 15:04:05 UTC")
	var rej *RejectedError
	switch {
	case err == nil:
		return "Serving; the configuration was reloaded at " + at + "."
	case errors.As(err, &rej) && len(rej.Problems) > 0:
		more := ""
		if n := len(rej.Problems) - 1; n > 0 {
			more = fmt.Sprintf(" It has %d more problems; the log lists them all.", n)
		}
		return fmt.Sprintf("Serving with the previous configuration; the reload at %s was rejected: %s.%s", at, strings.TrimSuffix(rej.Problems[0], "."), more)
	default:
		return "Serving with the previous configuration; the reload at " + at + " failed: " + err.Error() + "."
	}
}

// tlsConfig returns the TLS settings of a listening address that offers
// protos through ALPN, in order of preference: the server's current
// certificates, TLS 1.2 or later, and tls12Suites over TLS 1.2.
func (s *Server) tlsConfig(protos ...string) *tls.Config {
	return &tls.Config{
		GetCertificate: s.certs.GetCertificate,
		NextProtos:     protos,
		MinVersion:     tls.VersionTLS12,
		CipherSuites:   tls12Suites,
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
