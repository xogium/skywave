// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package netx

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/xogium/skywave/internal/netx/netxtest"
)

const testInterval = 100 * time.Millisecond

// TestBeat starts to wait at scattered moments, and checks that everything
// wakes together, an interval after the last beat or, when nothing waited
// for that one, after the first wait.
func TestBeat(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := NewBeat(testInterval)
		start := time.Now()
		var mu sync.Mutex
		var woken []time.Duration
		var wg sync.WaitGroup
		for _, at := range []time.Duration{0, 30, 99, 150, 199, 1010, 1100} {
			wg.Go(func() {
				time.Sleep(at * time.Millisecond)
				<-b.Next()
				mu.Lock()
				defer mu.Unlock()
				woken = append(woken, time.Since(start)/time.Millisecond)
			})
		}
		wg.Wait()
		want := []time.Duration{100, 100, 100, 200, 200, 1110, 1110}
		if !slices.Equal(woken, want) {
			t.Errorf("the waits ended after %d ms, want %d", woken, want)
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.next != nil {
			t.Error("the timer still runs with nothing waiting")
		}
	})
}

// TestReadInBatches sends pieces every 23 ms, the length of an AAC frame,
// on two connections and checks that each is read once per interval, that
// both are at the same moments, and that no data is lost, even when the
// batches stop with some of it unread.
func TestReadInBatches(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := NewBeat(testInterval)
		const pieces = 100 // 2.3 seconds.
		var wg sync.WaitGroup
		moments := make([]map[time.Time]bool, 2)
		for i := range moments {
			under := netxtest.NewConn()
			c := &ProxyConn{Conn: NewCountedConn(under, func() {})}
			stop := ReadInBatches(c, b)
			var sent bytes.Buffer
			wg.Go(func() {
				time.Sleep(time.Duration(i) * 7 * time.Millisecond)
				for n := range pieces {
					piece := bytes.Repeat([]byte{byte(n)}, 100+n)
					sent.Write(piece)
					under.Arrive(piece)
					time.Sleep(23 * time.Millisecond)
				}
				_ = under.Close()
			})
			wg.Go(func() {
				moments[i] = make(map[time.Time]bool)
				var got bytes.Buffer
				p := make([]byte, 64) // Smaller than a piece.
				for {
					n, err := c.Read(p)
					got.Write(p[:n])
					moments[i][time.Now()] = true
					if got.Len() > 9000 {
						stop()
					}
					if err != nil {
						if !errors.Is(err, io.EOF) {
							t.Errorf("connection %d ended with %v, want EOF", i, err)
						}
						break
					}
				}
				if !bytes.Equal(got.Bytes(), sent.Bytes()) {
					t.Errorf("connection %d gave %d bytes that are not the %d sent", i, got.Len(), sent.Len())
				}
			})
			wg.Go(func() {
				// By then nothing has reached 9000 bytes.
				time.Sleep(time.Second + testInterval/2)
				// About 5 before the pace is known, then one an interval.
				if got := under.Reads(); got < 12 || got > 16 {
					t.Errorf("connection %d was read %d times in the first second, want about 14", i, got)
				}
			})
		}
		wg.Wait()
		shared := 0
		for at := range moments[0] {
			if moments[1][at] {
				shared++
			}
		}
		if shared < 8 {
			t.Errorf("the two connections were read at the same moment %d times, want at least 8", shared)
		}
	})
}

// TestReadInBatchesFast checks that a connection which has more than one
// batch to give is read again without a wait.
func TestReadInBatchesFast(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		under := netxtest.NewConn()
		c := NewCountedConn(under, func() {})
		defer ReadInBatches(c, NewBeat(testInterval))()
		under.Arrive(make([]byte, 10*batchSize+1))
		start := time.Now()
		if _, err := io.ReadFull(c, make([]byte, 10*batchSize+1)); err != nil {
			t.Fatal(err)
		}
		if took := time.Since(start); took != 0 {
			t.Errorf("reading all that had arrived took %s, want no wait", took)
		}
	})
}

// TestReadInBatchesBulk checks that a connection which sends in bulk is not
// held back by a receive buffer that fills up between two beats, neither at
// first nor after it was read in batches, and that it is read in batches
// again afterwards.
func TestReadInBatchesBulk(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const (
			window = 64 << 10
			bulk   = 2 << 20 // Takes 144 ms to send at the least.
			pieces = 40
			piece  = 500
		)
		under := netxtest.NewConn()
		c := NewCountedConn(under, func() {})
		defer ReadInBatches(c, NewBeat(testInterval))()
		var total atomic.Int64
		done := make(chan struct{})
		go func() {
			defer close(done)
			n, err := io.Copy(io.Discard, c)
			if err != nil {
				t.Errorf("reading ended with %v", err)
			}
			total.Store(n)
		}()
		for _, when := range []string{"at first", "after batches"} {
			start := time.Now()
			under.Send(make([]byte, bulk), window)
			if took := time.Since(start); took > 300*time.Millisecond {
				t.Errorf("%s, sending %d bytes took %s, want no more than 300ms", when, bulk, took)
			}
			time.Sleep(5 * testInterval)
			before := under.Reads()
			for range pieces {
				under.Arrive(make([]byte, piece))
				time.Sleep(testInterval / 4)
			}
			// Up to an interval's worth before the pace is known.
			if got := under.Reads() - before; got > pieces/4+6 {
				t.Errorf("%s, %d pieces after the bulk took %d reads, want about %d", when, pieces, got, pieces/4)
			}
		}
		_ = under.Close()
		<-done
		if want := int64(2 * (bulk + pieces*piece)); total.Load() != want {
			t.Errorf("%d bytes were read, want %d", total.Load(), want)
		}
	})
}

// TestReadInBatchesHurry checks that a wait for a beat ends at once when
// the connection is closed or its read deadline is set to now, and that a
// deadline in the future does not end it.
func TestReadInBatchesHurry(t *testing.T) {
	for _, tt := range []struct {
		name string
		do   func(net.Conn) error
		took time.Duration
		want error
	}{
		{"close", net.Conn.Close, 0, io.EOF},
		{"read deadline", func(c net.Conn) error { return c.SetReadDeadline(time.Now()) }, 0, os.ErrDeadlineExceeded},
		{"later read deadline", func(c net.Conn) error { return c.SetReadDeadline(time.Now().Add(time.Millisecond)) }, 99 * time.Hour, os.ErrDeadlineExceeded},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const long = 99 * time.Hour
				under := netxtest.NewConn()
				c := NewCountedConn(under, func() {})
				defer ReadInBatches(c, NewBeat(long))()
				c.batch.Load().slow = true
				under.Arrive([]byte("a"))
				p := make([]byte, 8)
				if n, err := c.Read(p); n != 1 || err != nil {
					t.Fatalf("the first read gave %d, %v", n, err)
				}
				start := time.Now()
				var err error
				done := make(chan struct{})
				go func() {
					defer close(done)
					_, err = c.Read(p)
				}()
				synctest.Wait()
				if err := tt.do(c); err != nil {
					t.Fatal(err)
				}
				<-done
				if took := time.Since(start); took != tt.took || !errors.Is(err, tt.want) {
					t.Errorf("the read ended after %s with %v, want %s and %v", took, err, tt.took, tt.want)
				}
			})
		})
	}
}

// TestReadInBatchesWithoutCountedConn checks that there is nothing to do
// without a panic for connections that cannot be read in batches.
func TestReadInBatchesWithoutCountedConn(*testing.T) {
	a, b := net.Pipe()
	defer a.Close() //nolint:errcheck // Test cleanup.
	defer b.Close() //nolint:errcheck // Test cleanup.
	ReadInBatches(nil, NewBeat(testInterval))()
	ReadInBatches(a, NewBeat(testInterval))()
	ReadInBatches(&ProxyConn{Conn: a}, NewBeat(testInterval))()
}

func TestConnOf(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close() //nolint:errcheck // Test cleanup.
	defer b.Close() //nolint:errcheck // Test cleanup.
	if got := ConnOf(WithConn(context.Background(), a)); got != a {
		t.Errorf("ConnOf gave %v, want the connection given to WithConn", got)
	}
	if got := ConnOf(context.Background()); got != nil {
		t.Errorf("ConnOf gave %v without WithConn, want nil", got)
	}
}
