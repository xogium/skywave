// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xogium/skywave/internal/netx"
	"github.com/xogium/skywave/internal/observe"
)

// connLimits caps the connections Skywave holds open: in all, so that
// it keeps file descriptors for its own files and sockets, and per
// address group, so that one client cannot take them all. Every
// connection is counted from when it is accepted until it is closed,
// whatever it turns out to be.
type connLimits struct {
	// open counts the open connections; maxOpen is the most allowed,
	// or 0 for no cap.
	open, maxOpen atomic.Int64
	// perAddress counts open connections by address group, for
	// server.max_connections_per_address.
	perAddress *netx.PerGroup
	// files counts the HLS segment files open, which take file
	// descriptors beside the connections, and filesPerAddress those of
	// each address group, up to server.max_connections_per_address. A
	// group whose connections ask for one file each is never refused.
	files           atomic.Int64
	filesPerAddress *netx.PerGroup
	// counters counts the refusals for /metrics.
	counters *observe.Counters
	// exempt holds the prefixes of server.trusted_proxies and
	// server.proxy_protocol_from, whose connections carry many
	// clients and are not counted per address.
	exempt atomic.Pointer[[]netip.Prefix]
	// logged limits the refusals logged; see refused.
	logged refusals
	// filesLogged limits the refused files logged.
	filesLogged refusals
	// handshakesLogged limits the refused HTTP/3 handshakes logged.
	handshakesLogged refusals
	log              *slog.Logger
}

// newConnLimits returns limits with no cap in all and perAddress per
// address group.
func newConnLimits(perAddress int, log *slog.Logger, counters *observe.Counters) *connLimits {
	l := &connLimits{perAddress: netx.NewPerGroup(perAddress), filesPerAddress: netx.NewPerGroup(perAddress), log: log, counters: counters}
	l.exempt.Store(&[]netip.Prefix{})
	return l
}

// admit counts c, just accepted on the socket for address, against the
// cap in all, and returns it as a connection that uncounts itself when
// closed. It closes c, logs the refusal and returns nil when Skywave
// already holds the most connections allowed.
func (l *connLimits) admit(c net.Conn, address string) *netx.CountedConn {
	limit := l.maxOpen.Load()
	if n := l.open.Add(1) + l.files.Load(); limit > 0 && n > limit {
		l.open.Add(-1)
		l.counters.ConnectionsRefusedFileLimit.Add(1)
		_ = c.Close() // Refused before anything was read.
		if l.logged.allow(netip.Prefix{}, time.Now()) {
			l.log.Warn("A connection was closed because Skywave already holds as many connections as its open-file limit leaves room for.",
				observe.ID("SW-CONNECTION-LIMIT"), "address", address, "remote", c.RemoteAddr().String(), "limit", "open-file limit", "connections", limit)
		}
		return nil
	}
	return netx.NewCountedConn(c, func() { l.open.Add(-1) })
}

// countAddress counts cc against the cap of its client's address group,
// unless that address is a proxy's. It logs the refusal and reports
// false when the group already holds the most connections allowed; the
// caller closes cc. remote is the client's address: on a socket with
// proxy_protocol, the one its PROXY header gives.
func (l *connLimits) countAddress(cc *netx.CountedConn, remote net.Addr, address string) bool {
	addr := addrOf(remote)
	if l.exempted(addr) {
		return true
	}
	if cc.Count(func() bool { return l.perAddress.Acquire(addr) }, func() { l.perAddress.Release(addr) }) {
		return true
	}
	l.refuseAddress(remote, address)
	return false
}

// admitQUIC counts a QUIC connection from remote, arrived on the HTTP/3
// socket of address, against the cap of its client's address group. A
// QUIC connection shares its address's UDP socket and takes no file
// descriptor, so it does not count against the cap in all. It returns
// what uncounts the connection, or logs the refusal and reports false.
func (l *connLimits) admitQUIC(remote net.Addr, address string) (release func(), ok bool) {
	addr := addrOf(remote)
	if l.exempted(addr) {
		return func() {}, true
	}
	if !l.perAddress.Acquire(addr) {
		l.refuseAddress(remote, address)
		return nil, false
	}
	var once sync.Once
	return func() { once.Do(func() { l.perAddress.Release(addr) }) }, true
}

// refuseHandshake counts and logs a QUIC connection from remote refused
// on the HTTP/3 socket of address because too many handshakes are under
// way there.
func (l *connLimits) refuseHandshake(remote net.Addr, address string) {
	l.counters.ConnectionsRefusedHandshakes.Add(1)
	if l.handshakesLogged.allow(netip.Prefix{}, time.Now()) {
		l.log.Warn("An HTTP/3 connection was refused because too many clients have started a handshake on its address without finishing it, as in a flood of forged packets.",
			observe.ID("SW-HTTP3-HANDSHAKE-LIMIT"), "address", address, "remote", remote.String())
	}
}

// refuseAddress counts and logs a connection from remote to address
// refused because its address group holds the most connections allowed.
func (l *connLimits) refuseAddress(remote net.Addr, address string) {
	addr := addrOf(remote)
	l.counters.ConnectionsRefusedPerAddress.Add(1)
	if group, ok := netx.Group(addr); ok && l.logged.allow(group, time.Now()) {
		l.log.Warn("A connection was closed because its address already has as many open connections as server.max_connections_per_address allows.",
			observe.ID("SW-CONNECTION-LIMIT"), "address", address, "remote", remote.String(), "limit", "server.max_connections_per_address", "connections", l.perAddress.Limit())
	}
}

// exempted reports whether addr is that of a proxy, which carries many
// clients.
func (l *connLimits) exempted(addr netip.Addr) bool {
	return netx.Contains(*l.exempt.Load(), addr)
}

// openFile counts an HLS segment file about to be opened for the client
// at addr, against the cap in all that connections count against and
// against the cap of the client's address group. It returns what
// uncounts the file once it is closed, or logs the refusal and returns
// nil when a cap is reached.
func (l *connLimits) openFile(addr netip.Addr) (release func()) {
	exempt := l.exempted(addr)
	if !exempt && !l.filesPerAddress.Acquire(addr) {
		if group, ok := netx.Group(addr); ok {
			l.refuseFile(group, addr, "server.max_connections_per_address", int64(l.filesPerAddress.Limit()))
		}
		return nil
	}
	release = func() {
		l.files.Add(-1)
		if !exempt {
			l.filesPerAddress.Release(addr)
		}
	}
	limit := l.maxOpen.Load()
	if n := l.files.Add(1) + l.open.Load(); limit > 0 && n > limit {
		release()
		l.refuseFile(netip.Prefix{}, addr, "open-file limit", limit)
		return nil
	}
	return release
}

// refuseFile logs that a segment file was refused to the client at addr
// because of the limit called name, unless such a refusal for group was
// logged lately.
func (l *connLimits) refuseFile(group netip.Prefix, addr netip.Addr, name string, limit int64) {
	if l.filesLogged.allow(group, time.Now()) {
		l.log.Warn("An HLS segment kept on disk was refused because too many files or connections are open already.",
			observe.ID("SW-HLS-FILE-LIMIT"), "remote", addr.String(), "limit", name, "files", limit)
	}
}

// Refusals of one kind are logged at most once per refusalLogInterval,
// for at most maxRefusalKeys address groups at once, so that a flood of
// refused connections cannot flood the log.
const (
	refusalLogInterval = time.Minute
	maxRefusalKeys     = 4096
)

// refusals remembers when the refusal of each address group, or the
// zero Prefix for the cap in all, was last logged.
type refusals struct {
	mu   sync.Mutex
	last map[netip.Prefix]time.Time
}

// allow reports whether a refusal for key may be logged at now, and if
// so remembers it.
func (r *refusals) allow(key netip.Prefix, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.last == nil {
		r.last = make(map[netip.Prefix]time.Time)
	}
	if at, ok := r.last[key]; ok && now.Sub(at) < refusalLogInterval {
		return false
	}
	if len(r.last) >= maxRefusalKeys {
		for k, at := range r.last {
			if now.Sub(at) >= refusalLogInterval {
				delete(r.last, k)
			}
		}
		if len(r.last) >= maxRefusalKeys {
			return false
		}
	}
	r.last[key] = now
	return true
}

// probe returns once it has taken r's lock and released it.
func (r *refusals) probe() {
	r.mu.Lock()
	defer r.mu.Unlock()
}

// connectionCap returns the most connections Skywave may hold with
// sockets listening addresses: the open-file limit less those sockets
// and reservedFiles, or 0, no cap, when the limit is unknown or too
// large to matter.
func connectionCap(sockets int) int64 {
	limit, ok, err := fileLimit()
	if err != nil || !ok || limit > 1<<40 {
		return 0
	}
	reserved := uint64(reservedFiles) + uint64(sockets) //nolint:gosec // sockets is a count of open sockets.
	if limit <= 2*reserved {
		// Too few descriptors to set any aside; let connections fail
		// as they would without a cap.
		return 0
	}
	return int64(limit - reserved)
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

// probe returns once it has taken the locks that admitting a connection
// takes, and released them, which shows that nothing holds them.
func (l *connLimits) probe() {
	l.perAddress.Probe()
	l.filesPerAddress.Probe()
	l.logged.probe()
	l.filesLogged.probe()
	l.handshakesLogged.probe()
}
