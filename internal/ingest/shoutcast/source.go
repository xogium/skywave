// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package shoutcast accepts sources that use the Shoutcast source
// protocol: a login line with the password, an optional stream ID and an
// optional user name, header lines, and then the stream, on an address
// of its own.
package shoutcast

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/codec/formats"
	"github.com/xogium/skywave/internal/ingest/pump"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/observe"
)

// Replies a source receives. Encoders show the line they get, so each
// refusal says why in a few words.
const (
	replyAccepted       = "OK2\r\nicy-caps:11\r\n\r\n"
	replyWrongPassword  = "invalid password\r\n"
	replyBackedOff      = "invalid password: too many wrong logins from this address, try again later\r\n"
	replyUnknownStream  = "invalid password: no mount has this stream ID\r\n"
	replyBusy           = "stream in use\r\n"
	replyNoMount        = "server cannot create more mounts\r\n"
	replyRelayed        = "mount relays another server and takes no sources\r\n"
	replyRemoved        = "mount was removed and takes no new source\r\n"
	replyTypeRefused    = "content type refused\r\n"
	replyAttachFailed   = "source could not be attached\r\n"
	replyInvalidRequest = "invalid login\r\n"
)

const (
	// defaultContentType is used when a source declares none: the
	// Shoutcast protocol began with MP3 alone.
	defaultContentType = "audio/mpeg"
	// replyTimeout bounds writing a reply.
	replyTimeout = 10 * time.Second
	// readBufferSize is the size of the buffered reader in front of the
	// connection, which also bounds one header line.
	readBufferSize = 4096
)

// Handler accepts Shoutcast sources for mounts.
type Handler struct {
	verifier *auth.Verifier
	mounts   *mount.Registry
	pump     *pump.Pump
	log      *slog.Logger
}

// NewHandler returns a Handler that finds mounts in mounts, checks
// passwords with verifier, counts sources and their bytes in counters,
// and tells events when a source connects, ends, drifts or is
// throttled.
func NewHandler(verifier *auth.Verifier, mounts *mount.Registry, counters *observe.Counters, events observe.Emitter, log *slog.Logger) *Handler {
	return &Handler{verifier: verifier, mounts: mounts, pump: pump.New(counters, events), log: log}
}

// Options are the settings of one connection.
type Options struct {
	// Mount is the shoutcast_mount of the address the source connected
	// to: the mount it streams to unless it gives a stream ID.
	Mount string
	// Address is that address as the configuration writes it.
	Address string
	// HeaderTimeout bounds the login and the header lines together, and
	// MaxHeaderBytes their size.
	HeaderTimeout  time.Duration
	MaxHeaderBytes int
}

// Serve reads a Shoutcast source's login and headers from c, checks its
// password against the mount it names, and copies its stream into the
// mount until the source ends, falls silent for longer than the mount's
// source_timeout, another source takes the mount over, or life ends. It
// closes c.
func (h *Handler) Serve(life context.Context, c net.Conn, opt Options) {
	defer c.Close() //nolint:errcheck // The connection is done; nothing is left to send.
	remote := c.RemoteAddr().String()
	log := h.log.With("remote", remote, "address", opt.Address)
	// Until the stream starts, the connection ends with the server too.
	stopRead := context.AfterFunc(life, func() { _ = c.SetReadDeadline(time.Now()) })
	defer stopRead()
	if err := c.SetReadDeadline(time.Now().Add(opt.HeaderTimeout)); err != nil {
		return
	}
	br := bufio.NewReaderSize(c, readBufferSize)
	if IsUltravox(br) {
		h.serveUltravox(life, c, br, opt, log, stopRead)
		return
	}
	line, err := ReadLine(br, MaxLoginBytes)
	if err != nil {
		log.Warn("A Shoutcast source's login line was missing, too long or not received within server.read_header_timeout, so the connection was closed.",
			observe.ID("SW-SHOUTCAST-LOGIN-INVALID"), "error", err)
		reply(c, replyInvalidRequest)
		return
	}
	login, err := ParseLogin(line)
	if err != nil {
		log.Warn("A Shoutcast source's login line could not be read, so the connection was closed.",
			observe.ID("SW-SHOUTCAST-LOGIN-INVALID"), "error", err)
		reply(c, replyInvalidRequest)
		return
	}
	m := h.target(opt.Mount, login.StreamID)
	if m == nil {
		log.Warn("A Shoutcast source gave a stream ID that no mount's shoutcast_id names, or its address's shoutcast_mount cannot be used, so it was refused.",
			observe.ID("SW-SHOUTCAST-STREAM-UNKNOWN"), "stream_id", login.StreamID, "shoutcast_mount", opt.Mount)
		reply(c, replyUnknownStream)
		return
	}
	log = log.With("mount", m.Path())
	as := auth.SourceLogin{User: m.Config().SourceUser, Hash: m.SourceHash(), Client: addrOf(c.RemoteAddr())}
	user, password := login.Split(as.User)
	out := h.verifier.Authenticate(life, auth.Check{
		Login: &auth.Login{User: user, Password: password}, Client: as.Client, Mount: m.Path(),
		User: as.User, Hash: as.Hash,
		Log: log, Subject: "A Shoutcast source", ID: observe.NewMessageID("SW-SOURCE-AUTH-FAILED"),
	})
	switch {
	case out.RetryAfter > 0:
		reply(c, replyBackedOff)
		return
	case !out.Accepted:
		reply(c, replyWrongPassword)
		return
	}
	if !reply(c, replyAccepted) {
		return
	}
	head, err := ReadHead(br, opt.MaxHeaderBytes)
	if err != nil {
		log.Warn("A Shoutcast source's header lines were too large, malformed or not received within server.read_header_timeout, so the connection was closed.",
			observe.ID("SW-SHOUTCAST-HEADERS-INVALID"), "error", err)
		return
	}
	stopRead()
	h.stream(life, c, br, m, as, head, log)
}

// target returns the mount a login with stream ID id streams to: the
// mount whose shoutcast_id is id, or for no ID, or ID 1 when no mount
// has it, the mount at path, created on the fly if need be. It returns
// nil when there is none.
func (h *Handler) target(path string, id int) *mount.Mount {
	if id != 0 {
		for _, m := range h.mounts.Mounts() {
			if m.Config().ShoutcastID == id {
				return m
			}
		}
		if id != 1 {
			return nil
		}
	}
	return h.mounts.ForSource(path)
}

// stream attaches the source, which logged in as login, to m and copies
// its stream, read through br, into it.
func (h *Handler) stream(life context.Context, c net.Conn, br *bufio.Reader, m *mount.Mount, login auth.SourceLogin, head Head, log *slog.Logger) {
	contentType := head.ContentType
	if contentType == "" {
		contentType = defaultContentType
	}
	if !formats.Streamable(contentType) {
		log.Warn("A source was refused because its Content-Type is not an audio, video or Ogg type that listeners may receive.",
			observe.ID("SW-SOURCE-TYPE-REFUSED"), "content_type", contentType)
		reply(c, replyTypeRefused)
		return
	}
	// ctx ends at shutdown and when another source takes the mount over.
	ctx, stop := context.WithCancelCause(life)
	defer stop(nil)
	src, err := m.Attach(contentType, stop)
	switch {
	case errors.Is(err, mount.ErrBusy):
		log.Warn("A source was refused because the mount already has a source and its on_source_conflict is reject.", observe.ID("SW-SOURCE-BUSY"))
		reply(c, replyBusy)
		return
	case errors.Is(err, mount.ErrRemoved):
		log.Warn("A source was refused because a reload changed its mount while another source streamed to it or while this source's password was checked: a mount whose [[mount]] table was removed takes no new source, and a source let in by a password its path no longer asks for must connect again.", observe.ID("SW-SOURCE-MOUNT-REMOVED"))
		reply(c, replyRemoved)
		return
	case errors.Is(err, mount.ErrRelayed):
		log.Warn("A source was refused because the mount has a relay_url, so its stream comes from the relay alone.", observe.ID("SW-SOURCE-RELAY-MOUNT"))
		reply(c, replyRelayed)
		return
	case errors.Is(err, mount.ErrTooManyMounts):
		log.Warn("A source was refused because creating its mount would exceed server.max_mounts.", observe.ID("SW-MOUNT-LIMIT"))
		reply(c, replyNoMount)
		return
	case err != nil:
		log.Error("A source could not be attached to its mount.", observe.ID("SW-SOURCE-ATTACH-FAILED"), "error", err)
		reply(c, replyAttachFailed)
		return
	}
	attrs := []any{"protocol", "shoutcast"}
	if head.Info.Name != "" {
		attrs = append(attrs, "stream_name", head.Info.Name)
	}
	run := h.pump.Start(ctx, pump.Conn{
		Source: src, ContentType: contentType, Remote: c.RemoteAddr().String(), UserAgent: head.UserAgent, Login: &login, Log: log, Attrs: attrs,
		Info: head.Info,
	})
	defer run.Close()
	guard := pump.NewDeadlineGuard(ctx, c.SetReadDeadline)
	defer guard.Stop()
	defer run.ReadInBatches(c)()
	run.Finish(run.Copy(br, guard.Set, nil))
}

// reply writes msg to c within replyTimeout and reports whether it was
// sent.
func reply(c net.Conn, msg string) bool {
	if err := c.SetWriteDeadline(time.Now().Add(replyTimeout)); err != nil {
		return false
	}
	_, err := io.WriteString(c, msg)
	return err == nil
}

// addrOf returns the IP address of addr, unmapped, or the zero Addr.
func addrOf(addr net.Addr) netip.Addr {
	ap, err := netip.ParseAddrPort(addr.String())
	if err != nil {
		return netip.Addr{}
	}
	return ap.Addr().Unmap()
}
