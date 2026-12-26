// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package shoutcast

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strconv"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/codec/formats"
	"github.com/xogium/skywave/internal/ingest/pump"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/observe"
)

const (
	// maxUvoxSetupMessages bounds the messages a broadcaster may send
	// before Standby.
	maxUvoxSetupMessages = 100
	// uvoxKeyLen is the length of the cipher key sent to a broadcaster,
	// the most the protocol allows.
	uvoxKeyLen = 16
	// uvoxKeyChars are the characters of a cipher key: letters and
	// digits, so that it is a plain string.
	uvoxKeyChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
)

// uvoxConn is one Ultravox broadcaster's connection during its setup.
type uvoxConn struct {
	c   net.Conn
	br  *bufio.Reader
	buf []byte
	log *slog.Logger
	// login is how the broadcaster logged in, once it has.
	login auth.SourceLogin
}

// send writes the message of kind k carrying text.
func (u *uvoxConn) send(k uint16, text string) bool {
	return reply(u.c, string(AppendUvox(nil, k, text)))
}

// serveUltravox serves a broadcaster that speaks Ultravox 2.1, or 2.0,
// on a Shoutcast address: the cipher key, the login, the stream's
// configuration until Standby, then its data messages.
func (h *Handler) serveUltravox(life context.Context, c net.Conn, br *bufio.Reader, opt Options, log *slog.Logger, stopRead func() bool) {
	log = log.With("protocol", "ultravox")
	u := &uvoxConn{c: c, br: br, buf: make([]byte, MaxUvoxPayload+1), log: log}
	var key string
	var m *mount.Mount
	var mime, version string
	// declared holds the station's icy- values from the setup
	// messages, by header name.
	declared := make(map[string]string)
	for n := 0; ; n++ {
		if n == maxUvoxSetupMessages {
			log.Warn("An Ultravox source sent more setup messages than Skywave accepts before Standby, so the connection was closed.",
				observe.ID("SW-SHOUTCAST-HEADERS-INVALID"), "limit", maxUvoxSetupMessages)
			return
		}
		kind, payload, err := ReadUvox(br, u.buf)
		if err != nil {
			if m == nil {
				log.Warn("An Ultravox source's login was malformed or not received within server.read_header_timeout, so the connection was closed.",
					observe.ID("SW-SHOUTCAST-LOGIN-INVALID"), "error", err)
			} else {
				log.Warn("An Ultravox source's setup messages were malformed or not received within server.read_header_timeout, so the connection was closed.",
					observe.ID("SW-SHOUTCAST-HEADERS-INVALID"), "error", err)
			}
			return
		}
		if m == nil {
			// Only the cipher request and the login come before the
			// login is accepted.
			switch {
			case kind == uvoxRequestCipher && key == "":
				if key, err = newUvoxKey(); err != nil {
					log.Error("An Ultravox source's cipher key could not be made.", observe.ID("SW-ULTRAVOX-KEY-FAILED"), "error", err)
					return
				}
				if !u.send(kind, "ACK:"+key) {
					return
				}
			case kind == uvoxAuthenticate:
				if m, version = h.uvoxLogin(life, u, payload, key, opt); m == nil {
					return
				}
				log = u.log
			default:
				log.Warn("An Ultravox source sent a message before its login, so the connection was closed.",
					observe.ID("SW-SHOUTCAST-LOGIN-INVALID"), "type", fmt.Sprintf("0x%04x", kind))
				u.send(kind, "NAK:Sequence Error")
				return
			}
			continue
		}
		switch kind {
		case uvoxMimeType:
			mime = cstring(payload)
			if !formats.Streamable(mime) {
				log.Warn("A source was refused because its Content-Type is not an audio, video or Ogg type that listeners may receive.",
					observe.ID("SW-SOURCE-TYPE-REFUSED"), "content_type", mime)
				u.send(kind, "NAK:Mime Type Error")
				return
			}
			u.send(kind, "ACK")
		case uvoxSetup, uvoxListenerAuth:
			if kind == uvoxSetup {
				if _, _, err := parseUvoxPair(payload); err != nil {
					u.send(kind, "NAK:Parse Error")
					continue
				}
			}
			u.send(kind, "ACK")
		case uvoxBufferSize:
			want, least, err := parseUvoxPair(payload)
			if err != nil {
				u.send(kind, "NAK:Parse Error.")
				continue
			}
			// The mount's buffer is what it is; the broadcaster is told
			// the size it asked for, no less than its minimum.
			u.send(kind, "ACK:"+strconv.Itoa(max(min(want, m.Config().BufferSize/1024), least)))
		case uvoxMaxPayload:
			want, least, err := parseUvoxPair(payload)
			switch {
			case err != nil:
				u.send(kind, "NAK:Parse Error")
			case least > MaxUvoxPayload:
				u.send(kind, "NAK:Payload Size Error")
			default:
				u.send(kind, "ACK:"+strconv.Itoa(max(min(want, MaxUvoxPayload), least)))
			}
		case uvoxICYName, uvoxICYGenre, uvoxICYURL, uvoxICYPub:
			declared[uvoxICYHeaders[kind]] = cstring(payload)
			u.send(kind, "ACK")
		case uvoxFlushMetadata:
			u.send(kind, "ACK")
		case uvoxFileBegin:
			u.send(kind, "NAK:Not Supported")
		case uvoxTerminate:
			log.Info("An Ultravox source ended its connection before streaming.")
			return
		case uvoxStandby:
			if mime == "" {
				u.send(kind, "NAK:Configuration Error")
				continue
			}
			stopRead()
			info := meta.ParseStreamHeaders(func(name string) string { return declared[name] })
			h.uvoxStream(life, u, m, mime, info, version)
			return
		default:
			// Metadata, file data and anything else before Standby is
			// not kept.
		}
	}
}

// newUvoxKey returns a random cipher key.
func newUvoxKey() (string, error) {
	var b [uvoxKeyLen]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	for i := range b {
		b[i] = uvoxKeyChars[int(b[i])%len(uvoxKeyChars)]
	}
	return string(b[:]), nil
}

// uvoxLogin checks an Authenticate Broadcast and answers it. It returns
// the mount the broadcaster streams to and the version it gave, or nil
// when it was refused.
func (h *Handler) uvoxLogin(life context.Context, u *uvoxConn, payload []byte, key string, opt Options) (*mount.Mount, string) {
	login, err := ParseUvoxAuth(payload, key)
	version := login.Version
	if version == "" {
		version = "2.1"
	}
	if err != nil {
		u.log.Warn("An Ultravox source's login could not be read, so the connection was closed.",
			observe.ID("SW-SHOUTCAST-LOGIN-INVALID"), "error", err.Error())
		u.send(uvoxAuthenticate, "NAK:"+version+":"+err.Error())
		return nil, ""
	}
	m := h.target(opt.Mount, login.StreamID)
	if m == nil {
		u.log.Warn("A Shoutcast source gave a stream ID that no mount's shoutcast_id names, or its address's shoutcast_mount cannot be used, so it was refused.",
			observe.ID("SW-SHOUTCAST-STREAM-UNKNOWN"), "stream_id", login.StreamID, "shoutcast_mount", opt.Mount)
		u.send(uvoxAuthenticate, "NAK:"+version+":"+errUvoxStreamID.Error())
		return nil, ""
	}
	log := u.log.With("mount", m.Path())
	as := auth.SourceLogin{User: m.Config().SourceUser, Hash: m.SourceHash(), Client: addrOf(u.c.RemoteAddr())}
	user, password := Login{Credentials: login.Password}.Split(as.User)
	out := h.verifier.Authenticate(life, auth.Check{
		Login: &auth.Login{User: user, Password: password}, Client: as.Client, Mount: m.Path(),
		User: as.User, Hash: as.Hash,
		Log: log, Subject: "An Ultravox source", ID: observe.NewMessageID("SW-SOURCE-AUTH-FAILED"),
	})
	if !out.Accepted || out.RetryAfter > 0 {
		u.send(uvoxAuthenticate, "NAK:"+version+":Deny")
		return nil, ""
	}
	if !u.send(uvoxAuthenticate, "ACK:"+version+":Allow") {
		return nil, ""
	}
	u.log, u.login = log, as
	if login.UID != "" {
		u.log = log.With("uid", login.UID)
	}
	return m, version
}

// uvoxStream attaches the broadcaster to m and copies the payloads of
// its data messages into it.
func (h *Handler) uvoxStream(life context.Context, u *uvoxConn, m *mount.Mount, contentType string, info meta.StreamInfo, version string) {
	log := u.log
	ctx, stop := context.WithCancelCause(life)
	defer stop(nil)
	src, err := m.Attach(contentType, stop)
	switch {
	case errors.Is(err, mount.ErrBusy):
		log.Warn("A source was refused because the mount already has a source and its on_source_conflict is reject.", observe.ID("SW-SOURCE-BUSY"))
		u.send(uvoxStandby, "NAK:Stream In Use")
		return
	case errors.Is(err, mount.ErrRemoved):
		log.Warn("A source was refused because a reload changed its mount while another source streamed to it or while this source's password was checked: a mount whose [[mount]] table was removed takes no new source, and a source let in by a password its path no longer asks for must connect again.", observe.ID("SW-SOURCE-MOUNT-REMOVED"))
		u.send(uvoxStandby, "NAK:Stream In Use")
		return
	case errors.Is(err, mount.ErrRelayed):
		log.Warn("A source was refused because the mount has a relay_url, so its stream comes from the relay alone.", observe.ID("SW-SOURCE-RELAY-MOUNT"))
		u.send(uvoxStandby, "NAK:Stream In Use")
		return
	case errors.Is(err, mount.ErrTooManyMounts):
		log.Warn("A source was refused because creating its mount would exceed server.max_mounts.", observe.ID("SW-MOUNT-LIMIT"))
		u.send(uvoxStandby, "NAK:Stream In Use")
		return
	case err != nil:
		log.Error("A source could not be attached to its mount.", observe.ID("SW-SOURCE-ATTACH-FAILED"), "error", err)
		u.send(uvoxStandby, "NAK:Stream In Use")
		return
	}
	if !u.send(uvoxStandby, "ACK:Data transfer mode") {
		src.Close()
		return
	}
	attrs := []any{"version", version}
	if info.Name != "" {
		attrs = append(attrs, "stream_name", info.Name)
	}
	run := h.pump.Start(ctx, pump.Conn{
		Source: src, ContentType: contentType, Remote: u.c.RemoteAddr().String(), UserAgent: "Ultravox/" + version, Login: &u.login, Log: log, Attrs: attrs,
		Info: info,
	})
	defer run.Close()
	guard := pump.NewDeadlineGuard(ctx, u.c.SetReadDeadline)
	defer guard.Stop()
	defer run.ReadInBatches(u.c)()
	run.Finish(run.Copy(&uvoxData{u: u}, guard.Set, nil))
}

// uvoxData reads the audio of a broadcaster's data messages: the
// payloads of classes 0x7 and 0x8. Metadata and other messages are
// skipped, Flush Cached Metadata is answered, and Terminate ends the
// stream.
type uvoxData struct {
	u    *uvoxConn
	left []byte
}

func (d *uvoxData) Read(p []byte) (int, error) {
	for len(d.left) == 0 {
		kind, payload, err := ReadUvox(d.u.br, d.u.buf)
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || isNetErr(err) {
				return 0, err
			}
			return 0, fmt.Errorf("the source's Ultravox stream is malformed: %w", err)
		}
		switch class := uvoxClass(kind); {
		case class == uvoxClassMP3Data || class == uvoxClassOtherData:
			d.left = payload
		case kind == uvoxTerminate:
			return 0, io.EOF
		case kind == uvoxFlushMetadata:
			d.u.send(kind, "ACK")
		case kind == uvoxFileBegin:
			d.u.send(kind, "NAK:Not Supported")
		}
	}
	n := copy(p, d.left)
	d.left = d.left[n:]
	return n, nil
}

// isNetErr reports whether err comes from the connection, such as a read
// deadline, rather than from the stream's framing.
func isNetErr(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) || errors.Is(err, net.ErrClosed)
}
