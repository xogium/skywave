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
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/codec/formats"
	"github.com/xogium/skywave/internal/ingest/pump"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/netx"
	"github.com/xogium/skywave/internal/observe"
)

// responseTimeout bounds writing the response that accepts a source.
// Tests shorten it.
var responseTimeout = 10 * time.Second

// defaultContentType is used when a source declares none.
const defaultContentType = "application/octet-stream"

// Handler accepts sources for mounts.
type Handler struct {
	verifier *auth.Verifier
	pump     *pump.Pump
	log      *slog.Logger
}

// NewHandler returns a Handler that checks passwords with verifier,
// counts sources and their bytes in counters, and tells events when a
// source connects, ends, drifts or is throttled.
func NewHandler(verifier *auth.Verifier, counters *observe.Counters, events observe.Emitter, log *slog.Logger) *Handler {
	return &Handler{verifier: verifier, pump: pump.New(counters, events), log: log}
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
	// The request's context, not life, bounds the check: it ends when the
	// source disconnects while waiting, and the connection is not taken
	// over until the check has passed.
	login := auth.SourceLogin{User: m.Config().SourceUser, Hash: m.SourceHash(), Client: auth.ClientAddr(r)}
	out := h.verifier.Authenticate(r.Context(), auth.Check{ //nolint:contextcheck // See above.
		Request: r, Client: login.Client, Mount: m.Path(), User: login.User, Hash: login.Hash,
		Log: log, Subject: "A source", ID: observe.NewMessageID("SW-SOURCE-AUTH-FAILED"),
	})
	switch {
	case out.RetryAfter > 0:
		// Logged once per backoff by Authenticate, not per request.
		w.Header().Set("Retry-After", strconv.Itoa(out.RetryAfterSeconds()))
		http.Error(w, auth.BackedOffReply(out.RetryAfterSeconds()), http.StatusTooManyRequests)
		return
	case !out.Accepted:
		w.Header().Set("WWW-Authenticate", `Basic realm="Skywave", charset="UTF-8"`)
		http.Error(w, "The user name or password is wrong.", http.StatusUnauthorized)
		return
	}
	contentType := r.Header.Get("Content-Type")
	if contentType == "" {
		contentType = defaultContentType
	}
	if !formats.Streamable(contentType) {
		log.Warn("A source was refused because its Content-Type is not an audio, video or Ogg type that listeners may receive.",
			observe.ID("SW-SOURCE-TYPE-REFUSED"), "content_type", contentType)
		http.Error(w, "Skywave streams only audio, video, Ogg and application/octet-stream content types.", http.StatusUnsupportedMediaType)
		return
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
	if errors.Is(err, mount.ErrRemoved) {
		log.Warn("A source was refused because a reload changed its mount while another source streamed to it or while this source's password was checked: a mount whose [[mount]] table was removed takes no new source, and a source let in by a password its path no longer asks for must connect again.", observe.ID("SW-SOURCE-MOUNT-REMOVED"))
		http.Error(w, "This mount was removed from the configuration and takes no new source.", http.StatusForbidden)
		return
	}
	if errors.Is(err, mount.ErrRelayed) {
		log.Warn("A source was refused because the mount has a relay_url, so its stream comes from the relay alone.", observe.ID("SW-SOURCE-RELAY-MOUNT"))
		http.Error(w, "This mount relays a stream from another server and takes no sources.", http.StatusForbidden)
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
	run := h.pump.Start(ctx, pump.Conn{
		Source: src, ContentType: contentType, Remote: r.RemoteAddr, UserAgent: r.UserAgent(), Login: &login, Log: log,
		Info:  meta.ParseStreamHeaders(r.Header.Get),
		Attrs: []any{"method", r.Method},
	})
	defer run.Close()
	var copyErr error
	// HTTP/2 frames every request body, so only an HTTP/1 request can
	// carry a stream without a declared length.
	if r.ProtoMajor < 2 && (r.Method == "SOURCE" || !declaresBody(r)) {
		copyErr = serveRaw(ctx, w, r, run)
	} else {
		copyErr = servePut(ctx, w, r, run)
	}
	run.Finish(copyErr)
}

// servePut streams the body of a PUT request. The 200 response is sent
// while the body is still arriving, so full-duplex mode is enabled;
// replyReader decides when. A source that asked for 100 Continue gets it
// from net/http on the first read, and the 200 after its first data: for
// such a request net/http cannot write a response while a read of the
// body waits. Its body has a declared end, so it has no need to close the
// connection before it reads the response.
func servePut(ctx context.Context, w http.ResponseWriter, r *http.Request, run *pump.Run) error {
	rc := http.NewResponseController(w)
	if err := rc.EnableFullDuplex(); err != nil {
		return fmt.Errorf("could not stream the response alongside the request body: %w", err)
	}
	accept := func() error {
		if err := rc.SetWriteDeadline(time.Now().Add(responseTimeout)); err != nil {
			return fmt.Errorf("could not set a write deadline: %w", err)
		}
		// The body is the stream, read to its end; the connection's
		// fate does not need settling in advance.
		w.Header().Del("Connection")
		w.WriteHeader(http.StatusOK)
		if err := rc.Flush(); err != nil {
			return fmt.Errorf("could not send the response accepting the source: %w", err)
		}
		// Nothing more is written until the stream ends. Over HTTP/2 a
		// deadline that passes resets the stream even while nothing is
		// being written, and so does the server's own write timeout,
		// which a zero deadline also cancels.
		if err := rc.SetWriteDeadline(time.Time{}); err != nil {
			return fmt.Errorf("could not clear the write deadline: %w", err)
		}
		return nil
	}
	guard := pump.NewDeadlineGuard(ctx, rc.SetReadDeadline)
	defer guard.Stop()
	if r.ProtoMajor < 2 {
		// Over HTTP/2 the connection also carries other requests.
		defer run.ReadInBatches(netx.ConnOf(r.Context()))() //nolint:contextcheck // Only the connection is taken from it.
	}
	if expectsContinue(r) {
		return run.Copy(r.Body, guard.Set, accept)
	}
	body := &replyReader{body: r.Body, reply: accept}
	defer body.finish()
	return run.Copy(body, guard.Set, nil)
}

// expectsContinue reports whether the source asked for 100 Continue
// before it sends its stream.
func expectsContinue(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("Expect"), "100-continue")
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
// source that asked for 100 Continue gets it at once, and replyReader
// decides when the 200 is sent.
func serveRaw(ctx context.Context, w http.ResponseWriter, r *http.Request, run *pump.Run) error {
	conn, brw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return fmt.Errorf("could not take over the connection: %w", err)
	}
	defer conn.Close() //nolint:errcheck // The stream has ended; nothing is left to send.
	if err := conn.SetWriteDeadline(time.Now().Add(responseTimeout)); err != nil {
		return fmt.Errorf("could not set a write deadline: %w", err)
	}
	if expectsContinue(r) {
		if _, err := io.WriteString(conn, r.Proto+" 100 Continue\r\n\r\n"); err != nil {
			return fmt.Errorf("could not send the source the 100 Continue it asked for: %w", err)
		}
	}
	body := &replyReader{body: brw.Reader, reply: func() error {
		if err := conn.SetWriteDeadline(time.Now().Add(responseTimeout)); err != nil {
			return err
		}
		_, err := io.WriteString(conn, r.Proto+" 200 OK\r\n\r\n")
		return err
	}}
	defer body.finish()
	guard := pump.NewDeadlineGuard(ctx, conn.SetReadDeadline)
	defer guard.Stop()
	defer run.ReadInBatches(conn)()
	return run.Copy(body, guard.Set, nil)
}
