// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package icecast

import (
	"bytes"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/codec/mp3/mp3test"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/eventually"
)

func TestSecondSourceRefused(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c1, br1 := h.dial(t)
	send(t, c1, "SOURCE /live HTTP/1.0\r\nAuthorization: %s\r\n\r\n", basic("source", password))
	if got := readStatus(t, br1); got != "HTTP/1.0 200 OK" {
		t.Fatalf("first source status = %q", got)
	}
	c2, br2 := h.dial(t)
	send(t, c2, "PUT /live HTTP/1.1\r\nHost: example.com\r\nAuthorization: %s\r\nContent-Length: 1\r\n\r\nx", basic("source", password))
	if got := readStatus(t, br2); got != "HTTP/1.1 403 Forbidden" {
		t.Errorf("second source status = %q, want 403", got)
	}
	if !strings.Contains(h.logs.String(), "id=SW-SOURCE-BUSY") {
		t.Errorf("logs lack SW-SOURCE-BUSY:\n%s", h.logs.String())
	}
	if h.mount.Feed() == nil {
		t.Error("the first source lost the mount")
	}
}

func TestSourceForRemovedMountRefused(t *testing.T) {
	h := newHarnessWith(t, 5*time.Second, func(mc *config.Mount) { mc.OnSourceConflict = config.ConflictReplace })
	c1, br1 := h.dial(t)
	send(t, c1, "SOURCE /live HTTP/1.0\r\nAuthorization: %s\r\n\r\n", basic("source", password))
	if got := readStatus(t, br1); got != "HTTP/1.0 200 OK" {
		t.Fatalf("first source status = %q", got)
	}
	eventually.True(t, 5*time.Second, "the first source to attach", func() bool { return h.mount.Feed() != nil })
	u, err := h.reg.Prepare(h.mount.Config().MountSettings, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	h.reg.Apply(u)
	c2, br2 := h.dial(t)
	send(t, c2, "PUT /live HTTP/1.1\r\nHost: example.com\r\nAuthorization: %s\r\nContent-Length: 1\r\n\r\nx", basic("source", password))
	if got := readStatus(t, br2); got != "HTTP/1.1 403 Forbidden" {
		t.Errorf("second source status = %q, want 403", got)
	}
	if !strings.Contains(h.logs.String(), "id=SW-SOURCE-MOUNT-REMOVED") {
		t.Errorf("logs lack SW-SOURCE-MOUNT-REMOVED:\n%s", h.logs.String())
	}
	if h.mount.Feed() == nil {
		t.Error("the first source lost the removed mount")
	}
}

func TestSourceTakeover(t *testing.T) {
	h := newHarnessWith(t, 5*time.Second, func(mc *config.Mount) { mc.OnSourceConflict = config.ConflictReplace })
	c1, br1 := h.dial(t)
	send(t, c1, "SOURCE /live HTTP/1.0\r\nAuthorization: %s\r\n\r\nold", basic("source", password))
	if got := readStatus(t, br1); got != "HTTP/1.0 200 OK" {
		t.Fatalf("first source status = %q", got)
	}
	eventually.True(t, 5*time.Second, "the first source's data", func() bool { return received(h) == "old" })
	listener, _, _ := h.mount.Output().Join(1 << 20)
	if bufs, err := listener.Read(nil, 100); err != nil || string(bytes.Join(bufs, nil)) != "old" {
		t.Fatalf("a listener read %q, %v; want \"old\"", bufs, err)
	}

	c2, br2 := h.dial(t)
	send(t, c2, "SOURCE /live HTTP/1.0\r\nAuthorization: %s\r\n\r\nnew", basic("source", password))
	if got := readStatus(t, br2); got != "HTTP/1.0 200 OK" {
		t.Fatalf("second source status = %q, want 200", got)
	}
	// The first source's connection is closed by the server.
	if rest, err := io.ReadAll(br1); err != nil || string(rest) != "\r\n" {
		t.Errorf("first source read %q, %v after the takeover; want the end of the head, then EOF", rest, err)
	}
	// The second source's stream is of the same type, so the listener
	// keeps playing: it receives the new data after a boundary.
	var got []byte
	eventually.True(t, 5*time.Second, "the listener to receive the second source's data", func() bool {
		bufs, err := listener.Read(nil, 100)
		if err != nil {
			t.Fatalf("the listener read %v, want the second source's data", err)
		}
		if len(bufs) > 0 && !listener.Boundary() {
			t.Fatalf("the listener received %q without a boundary", bufs)
		}
		got = append(got, bytes.Join(bufs, nil)...)
		return string(got) == "new"
	})
	eventually.True(t, 5*time.Second, "the takeover to be logged", func() bool {
		return strings.Contains(h.logs.String(), "The source was disconnected because another source took over the mount.")
	})
	if !strings.Contains(h.logs.String(), "A source connected and took over the mount from the source that was connected.") {
		t.Errorf("logs lack the takeover line:\n%s", h.logs.String())
	}
	eventually.True(t, 5*time.Second, "the listeners staying to be logged", func() bool {
		return strings.Contains(h.logs.String(), "so they stayed connected")
	})
}

// TestSourceKilled checks that a source an administrator disconnects is
// closed and logged as such, and that the API reports its address.
func TestSourceKilled(t *testing.T) {
	h := newHarnessWith(t, 5*time.Second, func(*config.Mount) {})
	c, br := h.dial(t)
	send(t, c, "SOURCE /live HTTP/1.0\r\nAuthorization: %s\r\nUser-Agent: encoder/2\r\n\r\ndata", basic("source", password))
	if got := readStatus(t, br); got != "HTTP/1.0 200 OK" {
		t.Fatalf("source status = %q", got)
	}
	eventually.True(t, 5*time.Second, "the source's data", func() bool { return received(h) == "data" })
	if st := h.mount.Status(); st.Source == nil || st.Source.Remote != c.LocalAddr().String() || st.Source.UserAgent != "encoder/2" {
		t.Errorf("the mount reports its source as %+v, want %s with encoder/2", st.Source, c.LocalAddr())
	}
	if !h.mount.KillSource() {
		t.Fatal("KillSource found no source")
	}
	if rest, err := io.ReadAll(br); err != nil || string(rest) != "\r\n" {
		t.Errorf("the source read %q, %v after it was disconnected; want the end of the head, then EOF", rest, err)
	}
	eventually.True(t, 5*time.Second, "the disconnection to be logged", func() bool {
		return strings.Contains(h.logs.String(), "The source was disconnected by an administrator.")
	})
}

// TestSourceTakeoverIncompatible checks that a takeover by a stream
// that cannot continue the running one is logged as
// SW-SOURCE-INCOMPATIBLE, naming what differs.
func TestSourceTakeoverIncompatible(t *testing.T) {
	h := newHarnessWith(t, 5*time.Second, func(mc *config.Mount) { mc.OnSourceConflict = config.ConflictReplace })
	c1, br1 := h.dial(t)
	send(t, c1, "SOURCE /live HTTP/1.0\r\nAuthorization: %s\r\nContent-Type: audio/x-one\r\n\r\nold", basic("source", password))
	if got := readStatus(t, br1); got != "HTTP/1.0 200 OK" {
		t.Fatalf("first source status = %q", got)
	}
	eventually.True(t, 5*time.Second, "the first source's data", func() bool { return received(h) == "old" })
	c2, br2 := h.dial(t)
	send(t, c2, "SOURCE /live HTTP/1.0\r\nAuthorization: %s\r\nContent-Type: audio/x-two\r\n\r\nnew", basic("source", password))
	if got := readStatus(t, br2); got != "HTTP/1.0 200 OK" {
		t.Fatalf("second source status = %q, want 200", got)
	}
	eventually.True(t, 5*time.Second, "the incompatible takeover to be logged", func() bool {
		return strings.Contains(h.logs.String(), "id=SW-SOURCE-INCOMPATIBLE")
	})
	if !strings.Contains(h.logs.String(), "type audio/x-two instead of audio/x-one") {
		t.Errorf("the warning does not name the differing content types:\n%s", h.logs.String())
	}
}

// TestSourceTakeoverFrameParameters checks that an MPEG audio stream
// continues another only when their frames have the same parameters.
func TestSourceTakeoverFrameParameters(t *testing.T) {
	for _, tt := range []struct {
		name  string
		frame []byte
		log   string
	}{
		{"same", mp3test.Frame(2), "so they stayed connected"},
		// 48 kHz instead of 44.1 kHz: 384 bytes at 128 kbit/s.
		{"other rate", append([]byte{0xFF, 0xFB, 0x94, 0x00}, bytes.Repeat([]byte{2}, 380)...), "sample rate 48000 instead of 44100"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarnessWith(t, 5*time.Second, func(mc *config.Mount) { mc.OnSourceConflict = config.ConflictReplace })
			c1 := sourceConn(t, h, "audio/mpeg")
			if _, err := c1.Write(bytes.Repeat(mp3test.Frame(1), 4)); err != nil {
				t.Fatal(err)
			}
			eventually.True(t, 5*time.Second, "the first source's frames", func() bool { return len(chunks(h)) > 0 })
			c2 := sourceConn(t, h, "audio/mpeg")
			if _, err := c2.Write(bytes.Repeat(tt.frame, 4)); err != nil {
				t.Fatal(err)
			}
			eventually.True(t, 5*time.Second, "the takeover's effect on listeners to be logged", func() bool {
				return strings.Contains(h.logs.String(), tt.log)
			})
			if incompatible := strings.Contains(h.logs.String(), "id=SW-SOURCE-INCOMPATIBLE"); incompatible != (tt.name != "same") {
				t.Errorf("SW-SOURCE-INCOMPATIBLE logged: %t, want %t:\n%s", incompatible, tt.name != "same", h.logs.String())
			}
		})
	}
}

func TestSourceReconnectsWithinGrace(t *testing.T) {
	h := newHarnessWith(t, 5*time.Second, func(mc *config.Mount) { mc.ReconnectGrace = config.Duration(time.Hour) })
	c1 := sourceConn(t, h, "audio/mpeg")
	if _, err := c1.Write(bytes.Repeat(mp3test.Frame(1), 4)); err != nil {
		t.Fatal(err)
	}
	eventually.True(t, 5*time.Second, "the first source's frames", func() bool { return len(chunks(h)) > 0 })
	_ = c1.Close()
	eventually.True(t, 5*time.Second, "the first source to leave", func() bool { return h.mount.Feed() == nil })
	c2 := sourceConn(t, h, "audio/mpeg")
	if _, err := c2.Write(bytes.Repeat(mp3test.Frame(2), 4)); err != nil {
		t.Fatal(err)
	}
	eventually.True(t, 5*time.Second, "the listeners staying to be logged", func() bool {
		return strings.Contains(h.logs.String(), "so they stayed connected")
	})
	if !strings.Contains(h.logs.String(), "A source connected to the mount within its reconnect_grace") {
		t.Errorf("logs lack the line for a source that came back:\n%s", h.logs.String())
	}
}
