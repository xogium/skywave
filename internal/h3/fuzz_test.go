// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package h3

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/h3/h3test"
)

// initialPacket returns a QUIC version 1 long-header Initial packet
// (RFC 9000 section 17.2.2) with an 8-byte destination connection ID, an
// empty source connection ID and token, and payload, padded to the 1200
// bytes a client's Initial must reach. The payload is not encrypted, so
// the server must drop it; it exercises the header parsing before that.
func initialPacket(payload []byte) []byte {
	p := []byte{0xc0, 0, 0, 0, 1, 8, 1, 2, 3, 4, 5, 6, 7, 8, 0, 0}
	length := uint16(len(payload)&0x3fff) + 1 // One byte of packet number; payloads stay well under 16 KiB.
	p = append(p, 0x40|byte(length>>8), byte(length&0xff), 0)
	p = append(p, payload...)
	if len(p) < 1200 {
		p = append(p, make([]byte, 1200-len(p))...)
	}
	return p
}

// FuzzDatagrams sends each input to an endpoint as one UDP datagram, as
// any host on the network can, and checks that the endpoint survives
// it: nothing panics, and every few inputs a real HTTP/3 request is
// still answered. Parsing QUIC packets is the QUIC implementation's
// work, fuzzed upstream; this target covers the way Skywave runs it.
func FuzzDatagrams(f *testing.F) {
	f.Add([]byte{})
	f.Add([]byte{0})
	f.Add(initialPacket(nil))
	f.Add(initialPacket(bytes.Repeat([]byte{0xff}, 64)))
	f.Add([]byte{0xc0, 0xff, 0xff, 0xff, 0xff, 0, 0})                                     // An unknown version.
	f.Add([]byte{0x80, 0, 0, 0, 0, 8, 1, 2, 3, 4, 5, 6, 7, 8, 8, 8, 7, 6, 5, 4, 3, 2, 1}) // Version negotiation.
	f.Add(append([]byte{0x40, 1, 2, 3, 4, 5, 6, 7, 8}, make([]byte, 40)...))              // A short header for no connection.
	f.Add(bytes.Repeat([]byte("GET / HTTP/1.1\r\n"), 4))

	fx := newFixture(f)
	ln, err := fx.endpoint.Listen(Admission{})
	if err != nil {
		f.Fatal(err)
	}
	srv := NewServer(context.Background(), ServerOptions{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok")) // A failure shows in the check below.
	})})
	wait := serve(f, ln, srv)
	f.Cleanup(func() {
		if err := ln.Close(); err != nil {
			f.Error(err)
		}
		if err := srv.Close(); err != nil {
			f.Error(err)
		}
		wait()
	})
	var d net.Dialer
	sender, err := d.DialContext(context.Background(), "udp", fx.endpoint.Addr().String())
	if err != nil {
		f.Fatal(err)
	}
	f.Cleanup(func() { _ = sender.Close() }) // Only sends.

	check := func(t *testing.T) {
		t.Helper()
		// Generous, since every fuzzing worker loads the machine.
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		resp := get(ctx, t, h3test.Client(t, fx.pool, testName), fx.url+"/")
		defer func() { _ = resp.Body.Close() }() // readAll closed it; this covers a failure before.
		if got := readAll(t, resp); got != "ok" {
			t.Fatalf("after the datagrams the endpoint answered %q", got)
		}
	}
	runs := 0
	f.Fuzz(func(t *testing.T, data []byte) {
		if _, err := sender.Write(data); err != nil {
			// The system refuses some datagrams, such as one too large
			// for UDP; those never reach the endpoint.
			return
		}
		runs++
		if runs%256 == 1 {
			check(t)
		}
	})
}
