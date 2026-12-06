// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package icecast accepts sources that stream to a mount with HTTP PUT or
// with the older SOURCE method, authenticated with HTTP Basic auth.
package icecast

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/observe"
)

const (
	// readSize is the most a source read takes at once.
	readSize = 16 << 10
	// authTimeout bounds the wait for a free password verification.
	authTimeout = 10 * time.Second
	// responseTimeout bounds writing the response that accepts a source.
	responseTimeout = 10 * time.Second
	// defaultContentType is used when a source declares none.
	defaultContentType = "application/octet-stream"
)

// Handler accepts sources for mounts.
type Handler struct {
	verifier *auth.Verifier
	log      *slog.Logger
}

// NewHandler returns a Handler that checks passwords with verifier.
func NewHandler(verifier *auth.Verifier, log *slog.Logger) *Handler {
	return &Handler{verifier: verifier, log: log}
}

// IsSourceMethod reports whether method is one sources use to stream.
func IsSourceMethod(method string) bool {
	return method == http.MethodPut || method == "SOURCE"
}

// Serve handles a PUT or SOURCE request for m: it authenticates the
// source, attaches it to the mount, creating the mount if m is one made
// on the fly, and copies the stream into the
// mount's ring until the source ends, falls silent for longer than the
// mount's source_timeout, another source takes the mount over, or life
// ends. life is the server's lifetime
// context: the request's own context cannot serve, because net/http
// cancels it when a connection is taken over.
func (h *Handler) Serve(life context.Context, w http.ResponseWriter, r *http.Request, m *mount.Mount) {
	log := h.log.With("mount", m.Path(), "remote", r.RemoteAddr)
	if !h.authenticate(r, m, log) {
		w.Header().Set("WWW-Authenticate", `Basic realm="Skywave", charset="UTF-8"`)
		http.Error(w, "The user name or password is wrong.", http.StatusUnauthorized)
		return
	}
	contentType := r.Header.Get("Content-Type")
	if contentType == "" {
		contentType = defaultContentType
	}
	// ctx ends at shutdown and when another source takes the mount over.
	ctx, stop := context.WithCancelCause(life)
	defer stop(nil)
	src, err := m.Attach(contentType, stop)
	if errors.Is(err, mount.ErrBusy) {
		log.Warn("A source was refused because the mount already has a source and its on_source_conflict is reject.", observe.ID("SW-SOURCE-BUSY"))
		http.Error(w, "This mount already has a source.", http.StatusForbidden)
		return
	}
	if errors.Is(err, mount.ErrTooManyMounts) {
		log.Warn("A source was refused because creating its mount would exceed server.max_mounts.", observe.ID("SW-MOUNT-LIMIT"))
		http.Error(w, "The server cannot create more mounts.", http.StatusServiceUnavailable)
		return
	}
	if err != nil {
		log.Error("A source could not be attached to its mount.", observe.ID("SW-SOURCE-ATTACH-FAILED"), "error", err)
		http.Error(w, "The source could not be attached.", http.StatusInternalServerError)
		return
	}
	defer func() {
		if src.Close() {
			log.Info("The mount was removed because its source disconnected; it had been created on the fly.")
		}
	}()
	// Another source may have created the same mount in the meantime.
	m = src.Mount()

	msg := "A source connected."
	switch {
	case src.CreatedMount():
		msg = "A source connected and created the mount on the fly with the settings in mount_defaults."
	case src.ReplacedAnother():
		msg = "A source connected and took over the mount from the source that was connected."
	}
	log.Info(msg, "method", r.Method, "content_type", contentType, "user_agent", r.UserAgent())
	var (
		stats   copyStats
		copyErr error
	)
	if r.Method == "SOURCE" || !declaresBody(r) {
		stats, copyErr = h.serveRaw(ctx, w, r, m, src)
	} else {
		stats, copyErr = h.servePut(ctx, w, r, m, src)
	}
	h.logEnd(ctx, log, m, stats, copyErr)
}

// authenticate checks the request's Basic credentials against m. The
// password is always verified, so a wrong user name takes as long as a
// wrong password.
func (h *Handler) authenticate(r *http.Request, m *mount.Mount, log *slog.Logger) bool {
	user, password, ok := r.BasicAuth()
	if !ok {
		log.Warn("A source sent no user name and password, so it was refused.", observe.ID("SW-SOURCE-AUTH-FAILED"))
		return false
	}
	ctx, cancel := context.WithTimeout(r.Context(), authTimeout)
	defer cancel()
	match, err := h.verifier.Verify(ctx, m.SourceHash(), []byte(password))
	if err != nil {
		log.Warn("A source was refused because its password could not be checked in time.", observe.ID("SW-SOURCE-AUTH-FAILED"), "error", err)
		return false
	}
	if !match || user != m.Config().SourceUser {
		log.Warn("A source gave a wrong user name or password, so it was refused.", observe.ID("SW-SOURCE-AUTH-FAILED"))
		return false
	}
	return true
}

// copyStats describes a finished source connection.
type copyStats struct {
	bytes int64
	since time.Time
}

// servePut streams the body of a PUT request. The 200 response is sent
// while the body is still arriving, so full-duplex mode is enabled. A
// source that asked for 100 Continue gets it from net/http on the first
// read, before the 200; any other source gets the 200 first.
func (h *Handler) servePut(ctx context.Context, w http.ResponseWriter, r *http.Request, m *mount.Mount, src *mount.Source) (copyStats, error) {
	stats := copyStats{since: time.Now()}
	rc := http.NewResponseController(w)
	if err := rc.EnableFullDuplex(); err != nil {
		return stats, fmt.Errorf("could not stream the response alongside the request body: %w", err)
	}
	accept := func() error {
		if err := rc.SetWriteDeadline(time.Now().Add(responseTimeout)); err != nil {
			return fmt.Errorf("could not set a write deadline: %w", err)
		}
		w.WriteHeader(http.StatusOK)
		if err := rc.Flush(); err != nil {
			return fmt.Errorf("could not send the response accepting the source: %w", err)
		}
		return nil
	}
	expectContinue := strings.EqualFold(r.Header.Get("Expect"), "100-continue")
	if !expectContinue {
		if err := accept(); err != nil {
			return stats, err
		}
	}
	guard := newDeadlineGuard(ctx, rc.SetReadDeadline)
	defer guard.stop()
	err := copyStream(r.Body, guard.set, m.Config().SourceTimeout.Std(), src, &stats, func() error {
		if expectContinue {
			expectContinue = false
			return accept()
		}
		return nil
	})
	return stats, err
}

// declaresBody reports whether a PUT request framed its body with a
// Content-Length or Transfer-Encoding header. Sources such as ffmpeg send
// PUT with neither and stream until they close the connection.
func declaresBody(r *http.Request) bool {
	return len(r.TransferEncoding) > 0 || r.Header.Get("Content-Length") != ""
}

// serveRaw streams a request whose body has no declared length: a SOURCE
// request, or a PUT without Content-Length or Transfer-Encoding. net/http
// treats such a request as having no body, so the connection is taken over
// once the head has been read, and the stream is read from it directly. A
// source that asked for 100 Continue gets it just before the 200.
func (h *Handler) serveRaw(ctx context.Context, w http.ResponseWriter, r *http.Request, m *mount.Mount, src *mount.Source) (copyStats, error) {
	stats := copyStats{since: time.Now()}
	conn, brw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return stats, fmt.Errorf("could not take over the connection: %w", err)
	}
	defer conn.Close() //nolint:errcheck // The stream has ended; nothing is left to send.
	if err := conn.SetWriteDeadline(time.Now().Add(responseTimeout)); err != nil {
		return stats, fmt.Errorf("could not set a write deadline: %w", err)
	}
	head := r.Proto + " 200 OK\r\n\r\n"
	if strings.EqualFold(r.Header.Get("Expect"), "100-continue") {
		head = r.Proto + " 100 Continue\r\n\r\n" + head
	}
	if _, err := io.WriteString(conn, head); err != nil {
		return stats, fmt.Errorf("could not send the response accepting the source: %w", err)
	}
	guard := newDeadlineGuard(ctx, conn.SetReadDeadline)
	defer guard.stop()
	return stats, copyStream(brw.Reader, guard.set, m.Config().SourceTimeout.Std(), src, &stats, nil)
}

// deadlineGuard sets read deadlines on a connection until its context
// ends; from then on every deadline it sets is in the past, so a pending
// or later read fails at once and a per-read deadline cannot undo the
// stop. mu orders the two writers; it guards no network I/O.
type deadlineGuard struct {
	mu       sync.Mutex
	stopped  bool
	setRaw   func(time.Time) error
	cancelFn func() bool
}

func newDeadlineGuard(ctx context.Context, set func(time.Time) error) *deadlineGuard {
	g := &deadlineGuard{setRaw: set}
	g.cancelFn = context.AfterFunc(ctx, func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.stopped = true
		_ = g.setRaw(time.Now()) // Best effort: the connection may already be closed.
	})
	return g
}

// set sets the read deadline to t, or to now once the context has ended.
func (g *deadlineGuard) set(t time.Time) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.stopped {
		t = time.Now()
	}
	return g.setRaw(t)
}

// stop releases the guard's context hook.
func (g *deadlineGuard) stop() { g.cancelFn() }

// copyStream reads from body into src until EOF or an error, setting a
// read deadline of timeout before every read. afterFirst, if set, runs
// after the first successful read.
func copyStream(body io.Reader, setDeadline func(time.Time) error, timeout time.Duration, src *mount.Source, stats *copyStats, afterFirst func() error) error {
	buf := make([]byte, readSize)
	first := true
	for {
		if err := setDeadline(time.Now().Add(timeout)); err != nil {
			return fmt.Errorf("could not set a read deadline: %w", err)
		}
		n, err := body.Read(buf)
		if n > 0 {
			// The ring keeps the chunk, so it gets its own exact-size copy;
			// buf is reused for the next read.
			src.Write(append([]byte(nil), buf[:n]...))
			stats.bytes += int64(n)
			if first && afterFirst != nil {
				first = false
				if err := afterFirst(); err != nil {
					return err
				}
			}
		}
		if err != nil {
			return err
		}
	}
}

// logEnd logs why a source connection ended.
func (h *Handler) logEnd(ctx context.Context, log *slog.Logger, m *mount.Mount, stats copyStats, err error) {
	attrs := []any{"bytes", stats.bytes, "duration", time.Since(stats.since).Round(time.Millisecond)}
	var netErr net.Error
	switch {
	case err == nil || errors.Is(err, io.EOF):
		log.Info("The source ended its stream.", attrs...)
	case errors.Is(context.Cause(ctx), mount.ErrReplaced):
		log.Info("The source was disconnected because another source took over the mount.", attrs...)
	case ctx.Err() != nil:
		log.Info("The source was disconnected because Skywave is shutting down.", attrs...)
	case errors.Is(err, os.ErrDeadlineExceeded) || errors.As(err, &netErr) && netErr.Timeout():
		log.Warn("The source sent no data within source_timeout and was disconnected.",
			append([]any{observe.ID("SW-SOURCE-TIMEOUT"), "timeout", m.Config().SourceTimeout.Std()}, attrs...)...)
	default:
		log.Warn("The connection to the source was lost.", append([]any{observe.ID("SW-SOURCE-CONNECTION-LOST"), "error", err}, attrs...)...)
	}
}
