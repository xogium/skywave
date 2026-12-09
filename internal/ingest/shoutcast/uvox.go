// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package shoutcast

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	//lint:ignore SA1019 Deprecated for new designs; Ultravox 2.1 requires XTEA.
	"golang.org/x/crypto/xtea" //nolint:staticcheck // Deprecated for new designs; Ultravox 2.1 requires XTEA.
)

// Ultravox 2.1 messages, as Nullsoft's protocol description defines
// them: a sync byte, a reserved and QoS byte, a 4-bit class and 12-bit
// type, a 16-bit payload length, the payload and a zero byte, all in
// network byte order.
const (
	uvoxSync = 0x5A
	// uvoxHeaderLen is the bytes before the payload.
	uvoxHeaderLen = 6
	// MaxUvoxPayload is the largest payload the protocol allows a
	// broadcaster to negotiate: 16 KiB less the header and the
	// trailing zero byte.
	MaxUvoxPayload = 16*1024 - uvoxHeaderLen - 1
)

// Message kinds, class and type together, that a broadcaster sends.
const (
	uvoxAuthenticate   = 0x1001
	uvoxSetup          = 0x1002
	uvoxBufferSize     = 0x1003
	uvoxStandby        = 0x1004
	uvoxTerminate      = 0x1005
	uvoxFlushMetadata  = 0x1006
	uvoxListenerAuth   = 0x1007
	uvoxMaxPayload     = 0x1008
	uvoxRequestCipher  = 0x1009
	uvoxMimeType       = 0x1040
	uvoxFileBegin      = 0x1050
	uvoxFileData       = 0x1051
	uvoxICYName        = 0x1100
	uvoxICYGenre       = 0x1101
	uvoxICYURL         = 0x1102
	uvoxICYPub         = 0x1103
	uvoxClassMP3Data   = 0x7
	uvoxClassOtherData = 0x8
)

// uvoxICYHeaders names the header that each Ultravox station message
// stands for.
var uvoxICYHeaders = map[uint16]string{
	uvoxICYName: "icy-name", uvoxICYGenre: "icy-genre", uvoxICYURL: "icy-url", uvoxICYPub: "icy-pub",
}

// uvoxClass returns the class of the message kind k.
func uvoxClass(k uint16) uint16 { return k >> 12 }

// IsUltravox reports whether the connection that br reads starts with an
// Ultravox message rather than a Shoutcast login line: the sync byte
// followed by a control byte, which a login line never holds.
func IsUltravox(br *bufio.Reader) bool {
	b, err := br.Peek(2)
	return err == nil && b[0] == uvoxSync && b[1] < 0x20
}

// ReadUvox reads one Ultravox message from br into buf, which must hold
// MaxUvoxPayload+1 bytes, and returns its kind and payload, which is
// part of buf. It returns an error for a message that does not start
// with the sync byte, is longer than MaxUvoxPayload, or does not end
// with a zero byte.
func ReadUvox(br *bufio.Reader, buf []byte) (uint16, []byte, error) {
	var h [uvoxHeaderLen]byte
	if _, err := io.ReadFull(br, h[:]); err != nil {
		return 0, nil, err
	}
	if h[0] != uvoxSync {
		return 0, nil, fmt.Errorf("an Ultravox message starts with 0x%02x instead of the sync byte 0x5a", h[0])
	}
	kind := binary.BigEndian.Uint16(h[2:4])
	n := int(binary.BigEndian.Uint16(h[4:6]))
	if n > MaxUvoxPayload {
		return 0, nil, fmt.Errorf("an Ultravox message of type 0x%04x holds %d bytes, more than the %d the protocol allows", kind, n, MaxUvoxPayload)
	}
	if _, err := io.ReadFull(br, buf[:n+1]); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return 0, nil, err
	}
	if buf[n] != 0 {
		return 0, nil, fmt.Errorf("an Ultravox message of type 0x%04x does not end with a zero byte", kind)
	}
	return kind, buf[:n], nil
}

// AppendUvox appends the message of kind k carrying text, followed by
// the NUL that ends every broadcaster payload, to dst.
func AppendUvox(dst []byte, k uint16, text string) []byte {
	n := len(text) + 1
	dst = append(dst, uvoxSync, 0, byte(k>>8), byte(k), byte(n>>8), byte(n)) //nolint:gosec // Replies are short.
	dst = append(dst, text...)
	return append(dst, 0, 0)
}

// cstring returns payload up to its first NUL, as broadcaster payloads
// are ASCIIZ strings.
func cstring(payload []byte) string {
	if i := bytes.IndexByte(payload, 0); i >= 0 {
		payload = payload[:i]
	}
	return string(payload)
}

// UvoxAuth is a parsed Authenticate Broadcast payload.
type UvoxAuth struct {
	// Version is the protocol version the broadcaster gave.
	Version string
	// StreamID is the stream identifier, 1 to MaxUvoxStreamID.
	StreamID int
	// UID and Password are the user identifier and the authentication
	// blob, deciphered.
	UID, Password string
}

// MaxUvoxStreamID is the largest stream identifier the protocol allows.
const MaxUvoxStreamID = 2147483647

// uvoxRefusal is a reason an Authenticate Broadcast is refused, as the
// protocol words it, sent back after NAK.
type uvoxRefusal string

func (r uvoxRefusal) Error() string { return string(r) }

// Reasons an Authenticate Broadcast is refused.
var (
	errUvoxParse    error = uvoxRefusal("Parse Error")
	errUvoxVersion  error = uvoxRefusal("Version Error")
	errUvoxStreamID error = uvoxRefusal("Stream ID Error")
)

// maxUIDBytes and maxAuthBlobBytes bound the deciphered fields, as the
// protocol's glossary does.
const (
	maxUIDBytes      = 64
	maxAuthBlobBytes = 1200
)

// ParseUvoxAuth parses the payload of an Authenticate Broadcast,
// <version>:<stream ID>:<UID>:<auth blob>, deciphering UID and auth blob
// with key when it is not empty, as Ultravox 2.1 sends them after the
// cipher was requested. Its error is errUvoxParse, errUvoxVersion or
// errUvoxStreamID, whose text is the reason to send back.
func ParseUvoxAuth(payload []byte, key string) (UvoxAuth, error) {
	parts := strings.SplitN(cstring(payload), ":", 4)
	if len(parts) != 4 {
		return UvoxAuth{}, errUvoxParse
	}
	var a UvoxAuth
	a.Version = parts[0]
	major, minor, _ := strings.Cut(a.Version, ".")
	maj, err := strconv.Atoi(major)
	if err != nil || maj < 1 || maj > 255 {
		return UvoxAuth{}, errUvoxParse
	}
	minr := 0
	if minor != "" {
		if minr, err = strconv.Atoi(minor); err != nil || minr < 0 || minr > 255 {
			return UvoxAuth{}, errUvoxParse
		}
	}
	if maj > 2 || maj == 2 && minr > 1 {
		return a, errUvoxVersion
	}
	sid, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return a, errUvoxParse
	}
	if sid < 1 || sid > MaxUvoxStreamID {
		return a, errUvoxStreamID
	}
	a.StreamID = int(sid)
	a.UID, a.Password = parts[2], parts[3]
	if key != "" {
		if a.UID, err = xteaDecipherHex(parts[2], key); err != nil {
			return a, errUvoxParse
		}
		if a.Password, err = xteaDecipherHex(parts[3], key); err != nil {
			return a, errUvoxParse
		}
	}
	if len(a.UID) > maxUIDBytes || len(a.Password) > maxAuthBlobBytes || a.Password == "" || hasControl([]byte(a.UID)) || hasControl([]byte(a.Password)) {
		return a, errUvoxParse
	}
	return a, nil
}

// parseUvoxPair parses a payload of two non-negative numbers separated
// by a colon, as Setup Broadcast and the negotiations send.
func parseUvoxPair(payload []byte) (int, int, error) {
	a, b, ok := strings.Cut(cstring(payload), ":")
	if !ok {
		return 0, 0, errUvoxParse
	}
	x, err1 := strconv.Atoi(a)
	y, err2 := strconv.Atoi(b)
	if err1 != nil || err2 != nil || x < 0 || y < 0 {
		return 0, 0, errUvoxParse
	}
	return x, y, nil
}

// xteaCipher returns the XTEA cipher for key as the protocol uses it:
// the key padded with zero bytes, or cut, to 16 bytes.
func xteaCipher(key string) *xtea.Cipher {
	var b [16]byte
	copy(b[:], key)
	c, err := xtea.NewCipher(b[:])
	if err != nil {
		panic(err) // A 16-byte key is always valid.
	}
	return c
}

// xteaDecipherHex deciphers s, hex digits in blocks of 16, with key, and
// returns the text without the zero bytes that pad its last block.
func xteaDecipherHex(s, key string) (string, error) {
	if len(s) == 0 || len(s)%(2*xtea.BlockSize) != 0 {
		return "", errUvoxParse
	}
	data, err := hex.DecodeString(s)
	if err != nil {
		return "", errUvoxParse
	}
	c := xteaCipher(key)
	for i := 0; i < len(data); i += xtea.BlockSize {
		c.Decrypt(data[i:], data[i:])
	}
	return string(bytes.TrimRight(data, "\x00")), nil
}
