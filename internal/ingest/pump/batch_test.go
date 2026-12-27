// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package pump

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"github.com/xogium/skywave/internal/auth/authtest"
	"github.com/xogium/skywave/internal/codec/mp3/mp3test"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/netx"
	"github.com/xogium/skywave/internal/netx/netxtest"
	"github.com/xogium/skywave/internal/observe"
)

// TestReadInBatches streams two seconds of MP3 whose frames come one by
// one, and checks how often the connection is read: ten times a second,
// after the first tenth, but for every frame on a mount with a de-jitter buffer or a very short
// source_timeout.
func TestReadInBatches(t *testing.T) {
	const frames = 77
	hash := authtest.Hash(t, "hackme")
	for _, tt := range []struct {
		name     string
		change   func(*config.Mount)
		min, max int
	}{
		{"batches", func(*config.Mount) {}, 21, 27},
		{"de-jitter buffer", func(m *config.Mount) { m.DejitterBuffer = config.Duration(time.Second) }, frames, frames},
		{"short source_timeout", func(m *config.Mount) { m.SourceTimeout = config.Duration(50 * time.Millisecond) }, frames, frames},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				mc := config.Mount{Path: "/live", MountSettings: config.DefaultMountSettings()}
				mc.SourcePasswordHash = hash
				tt.change(&mc)
				reg, err := mount.NewRegistry(mc.MountSettings, []config.Mount{mc}, 0)
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithCancelCause(t.Context())
				log := slog.New(slog.DiscardHandler)
				reg.Start(ctx, log, observe.NoEvents{})
				defer reg.Wait()
				defer cancel(nil)
				src, err := reg.Lookup("/live").Attach("audio/mpeg", cancel)
				if err != nil {
					t.Fatal(err)
				}
				run := New(&observe.Counters{}, observe.NoEvents{}).Start(ctx, Conn{Source: src, ContentType: "audio/mpeg", Log: log})
				defer run.Close()
				under := netxtest.NewConn()
				var sent []byte
				go func() {
					for i := range frames {
						f := mp3test.Frame(byte(i + 1))
						sent = append(sent, f...)
						under.Arrive(f)
						time.Sleep(26 * time.Millisecond)
					}
					_ = under.Close()
				}()
				c := netx.NewCountedConn(under, func() {})
				defer run.ReadInBatches(c)()
				var got bytes.Buffer
				if err := run.Copy(io.TeeReader(c, &got), c.SetReadDeadline, nil); !errors.Is(err, io.EOF) {
					t.Fatalf("the stream ended with %v, want EOF", err)
				}
				run.Finish(io.EOF)
				if !bytes.Equal(got.Bytes(), sent) {
					t.Errorf("%d bytes arrived that are not the %d sent", got.Len(), len(sent))
				}
				if n := under.Reads(); n < tt.min || n > tt.max {
					t.Errorf("%d frames took %d reads, want %d to %d", frames, n, tt.min, tt.max)
				}
			})
		})
	}
}
