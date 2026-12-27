// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package stream

import (
	"bytes"
	"encoding/binary"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/xogium/skywave/internal/meta"
)

func chunkOf(b byte, n int) []byte { return bytes.Repeat([]byte{b}, n) }

func readAll(t *testing.T, rd *Reader) ([]byte, error) {
	t.Helper()
	var out []byte
	for {
		bufs, err := rd.Read(nil, 1<<30)
		for _, b := range bufs {
			out = append(out, b...)
		}
		if err != nil || len(bufs) == 0 {
			return out, err
		}
	}
}

func TestRingReadInOrder(t *testing.T) {
	r := NewRing(1<<20, 16, 0)
	rd := r.NewReader(0)
	r.Append([]byte("ab"))
	r.Append([]byte("cd"))
	r.Append(nil) // Ignored.
	got, err := readAll(t, rd)
	if err != nil || string(got) != "abcd" {
		t.Fatalf("read %q, %v; want \"abcd\", nil", got, err)
	}
	r.Close()
	if bufs, err := rd.Read(nil, 10); !errors.Is(err, ErrEnded) || len(bufs) != 0 {
		t.Errorf("after Close, Read = %q, %v; want ErrEnded", bufs, err)
	}
}

func TestRingDataBeforeEnd(t *testing.T) {
	r := NewRing(1<<20, 16, 0)
	rd := r.NewReader(0)
	r.Append([]byte("tail"))
	r.Close()
	r.Append([]byte("ignored after close"))
	got, err := readAll(t, rd)
	if string(got) != "tail" || !errors.Is(err, ErrEnded) {
		t.Fatalf("read %q, %v; want the data written before Close, then ErrEnded", got, err)
	}
}

// TestRingEndWithNonEmptyDst checks that the end of the stream is
// reported when the caller passes a dst that already holds slices of its
// own, such as a response head.
func TestRingEndWithNonEmptyDst(t *testing.T) {
	r := NewRing(1<<20, 16, 0)
	rd := r.NewReader(0)
	r.Close()
	own := [][]byte{[]byte("head")}
	got, err := rd.Read(own, 1<<10)
	if len(got) != 1 || !errors.Is(err, ErrEnded) {
		t.Fatalf("Read returned %d slices, %v; want only the caller's slice and ErrEnded", len(got), err)
	}
}

func TestRingMaxBytesPerRead(t *testing.T) {
	r := NewRing(1<<20, 16, 0)
	rd := r.NewReader(0)
	for range 4 {
		r.Append(chunkOf('x', 100))
	}
	bufs, _ := rd.Read(nil, 250)
	if len(bufs) != 2 {
		t.Errorf("Read with a 250 byte limit returned %d chunks, want 2", len(bufs))
	}
	bufs, _ = rd.Read(nil, 10) // Smaller than one chunk: still one chunk.
	if len(bufs) != 1 {
		t.Errorf("Read with a limit below one chunk returned %d chunks, want 1", len(bufs))
	}
}

// TestRingMaxChunksPerRead checks that a Read of tiny chunks returns at
// most maxReadChunks of them, whatever maxBytes allows, and that the
// next Read goes on where it stopped.
func TestRingMaxChunksPerRead(t *testing.T) {
	const n = 2*maxReadChunks + 10
	r := NewRing(1<<20, 2*n, 0)
	rd := r.NewReader(0)
	for i := range n {
		r.Append([]byte{byte(i)})
	}
	var got []byte
	for _, want := range []int{maxReadChunks, maxReadChunks, 10} {
		bufs, err := rd.Read(nil, 1<<20)
		if err != nil || len(bufs) != want {
			t.Fatalf("Read returned %d chunks and %v, want %d", len(bufs), err, want)
		}
		for _, b := range bufs {
			got = append(got, b...)
		}
	}
	for i, b := range got {
		if b != byte(i) {
			t.Fatalf("byte %d is %d, want %d: a Read skipped or repeated a chunk", i, b, byte(i))
		}
	}
}

func TestRingEvictionBySlotsAndBytes(t *testing.T) {
	r := NewRing(1<<20, 4, 0)
	begun := func() *Reader {
		rd := r.NewReader(0)
		r.Append([]byte("x"))
		if _, err := rd.Read(nil, 1); err != nil {
			t.Fatal(err)
		}
		return rd
	}
	rd := begun()
	for i := range 5 {
		r.Append(chunkOf(byte('a'+i), 1))
	}
	if _, err := rd.Read(nil, 100); !errors.Is(err, ErrLagged) {
		t.Errorf("reader behind a full slot ring: err = %v, want ErrLagged", err)
	}

	r = NewRing(300, 64, 0)
	rd = begun()
	for range 4 {
		r.Append(chunkOf('y', 100))
	}
	if _, err := rd.Read(nil, 1000); !errors.Is(err, ErrLagged) {
		t.Errorf("reader behind the byte limit: err = %v, want ErrLagged", err)
	}
	if got := r.Held(); got != 300 {
		t.Errorf("Held() = %d, want the 300 bytes within the limit", got)
	}
	fresh := r.NewReader(1 << 20)
	got, err := readAll(t, fresh)
	if len(got) != 300 || err != nil {
		t.Errorf("a new reader got %d bytes, %v; want the 300 bytes held", len(got), err)
	}
}

func TestRingOversizedChunkKept(t *testing.T) {
	r := NewRing(10, 8, 0)
	r.Append(chunkOf('a', 5))
	r.Append(chunkOf('b', 50))
	got, _ := readAll(t, r.NewReader(1000))
	if !bytes.Equal(got, chunkOf('b', 50)) {
		t.Errorf("got %q, want only the oversized chunk", got)
	}
}

func TestRingBurst(t *testing.T) {
	r := NewRing(1<<20, 64, 0)
	for i := range 10 {
		r.Append(chunkOf(byte('0'+i), 100))
	}
	tests := []struct {
		burst int
		want  string
	}{
		{burst: 0, want: ""},
		{burst: 1, want: "9"},
		{burst: 100, want: "9"},
		{burst: 250, want: "789"},
		{burst: 1 << 20, want: "0123456789"},
	}
	for _, tt := range tests {
		got, _ := readAll(t, r.NewReader(tt.burst))
		var firsts []byte
		for i := 0; i < len(got); i += 100 {
			firsts = append(firsts, got[i])
		}
		if string(firsts) != tt.want {
			t.Errorf("burst %d starts at chunks %q, want %q", tt.burst, firsts, tt.want)
		}
	}
}

func TestRingWaitWakesOnAppendAndClose(t *testing.T) {
	r := NewRing(1<<20, 16, 0)
	rd := r.NewReader(0)
	w := rd.Wait()
	r.Append([]byte("x"))
	select {
	case <-w:
	case <-time.After(time.Second):
		t.Fatal("Append did not wake the waiting reader")
	}
	w = rd.Wait()
	r.Close()
	select {
	case <-w:
	case <-time.After(time.Second):
		t.Fatal("Close did not wake the waiting reader")
	}
}

// TestRingBatchesWakeups appends far more often than the interval and
// checks that readers are woken about once per interval, and that the
// last append is still delivered by the deferred wake-up.
func TestRingBatchesWakeups(t *testing.T) {
	const interval = 20 * time.Millisecond
	r := NewRing(1<<20, 4096, interval)
	rd := r.NewReader(0)
	start := time.Now()
	var w <-chan struct{}
	for i := range 200 {
		if i == 199 {
			// Taken before the last append, so that the wake-up that
			// follows it closes this channel even if it fires at once.
			w = rd.Wait()
		}
		r.Append([]byte("z"))
		time.Sleep(500 * time.Microsecond)
	}
	elapsed := time.Since(start)
	select {
	case <-w:
	case <-time.After(time.Second):
		t.Fatal("the last append was never followed by a wake-up")
	}
	got := int64(r.listeners.count.Load()) //nolint:gosec // A test count, far below the int64 range.
	limit := int64(elapsed/interval) + 3
	if got > limit {
		t.Errorf("%d wake-ups for 200 appends over %s, want at most %d", got, elapsed, limit)
	}
	if got < 2 {
		t.Errorf("%d wake-ups, want several while data was flowing", got)
	}
}

// TestRingConcurrentReaders runs one writer and many readers under the
// race detector and checks every reader sees an unbroken sequence.
func TestRingConcurrentReaders(t *testing.T) {
	const chunks = 2000
	r := NewRing(1<<20, 4096, time.Millisecond)
	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for range 32 {
		rd := r.NewReader(0)
		wg.Go(func() {
			want := uint64(0)
			var dst [][]byte
			for {
				w := rd.Wait()
				var err error
				dst, err = rd.Read(dst[:0], 4096)
				for _, b := range dst {
					if got := binary.BigEndian.Uint64(b); got != want {
						errs <- errors.New("a reader saw chunks out of order")
						return
					}
					want++
				}
				if errors.Is(err, ErrEnded) {
					if want != chunks {
						errs <- errors.New("a reader ended early")
					}
					return
				}
				if err != nil {
					errs <- err
					return
				}
				if len(dst) == 0 {
					<-w
				}
			}
		})
	}
	for i := range chunks {
		b := make([]byte, 8)
		binary.BigEndian.PutUint64(b, uint64(i))
		r.Append(b)
	}
	r.Close()
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestRingBehind(t *testing.T) {
	r := NewRing(1<<20, 16, 0)
	rd := r.NewReader(0)
	r.Append([]byte("a"))
	r.Append([]byte("b"))
	if rd.Behind() != 2 {
		t.Errorf("Behind() = %d, want 2", rd.Behind())
	}
	_, _ = rd.Read(nil, 100)
	if rd.Behind() != 0 {
		t.Errorf("Behind() after reading = %d, want 0", rd.Behind())
	}
}

func BenchmarkRingAppend(b *testing.B) {
	r := NewRing(1<<20, 4096, 25*time.Millisecond)
	data := make([][]byte, 1024)
	for i := range data {
		data[i] = make([]byte, 4096)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := range b.N {
		r.Append(data[i%len(data)])
	}
}

// BenchmarkReaderRead measures a listener's read path; with dst reused,
// reading allocates nothing beyond the writer's own chunk.
func BenchmarkReaderRead(b *testing.B) {
	r := NewRing(1<<20, 4096, 25*time.Millisecond)
	rd := r.NewReader(0)
	dst := make([][]byte, 0, 64)
	payload := make([]byte, 4096)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		r.Append(payload)
		dst, _ = rd.Read(dst[:0], 1<<16)
	}
}

func TestReaderReadDoesNotAllocate(t *testing.T) {
	r := NewRing(1<<20, 4096, 25*time.Millisecond)
	rd := r.NewReader(0)
	dst := make([][]byte, 0, 64)
	payload := make([]byte, 4096)
	for range 32 {
		r.Append(payload)
	}
	allocs := testing.AllocsPerRun(100, func() {
		dst, _ = rd.Read(dst[:0], 1<<16)
	})
	if allocs != 0 {
		t.Errorf("Reader.Read allocates %.1f times per call, want 0", allocs)
	}
}

// TestRingJoinPoints checks that a new reader starts only at a chunk a
// reader may start at, and receives that chunk's setup data first.
func TestRingJoinPoints(t *testing.T) {
	r := NewRing(1<<20, 64, 0)
	first := NewSetup([]byte("<s1>"))
	waiting := r.NewReader(0) // Starts before any data.
	r.AppendContinuation([]byte("x"))
	r.SetSetup(first)
	r.AppendContinuation([]byte("y"))
	r.Append([]byte("A"))
	r.AppendContinuation([]byte("b"))
	r.AppendContinuation([]byte("c"))
	r.Append([]byte("D"))
	r.AppendContinuation([]byte("e"))
	tests := []struct {
		burst int
		want  string
	}{
		{0, ""},
		{1, "<s1>De"},
		{2, "<s1>De"},
		{3, "<s1>AbcDe"},
		{1 << 20, "<s1>AbcDe"},
	}
	for _, tt := range tests {
		got, err := readAll(t, r.NewReader(tt.burst))
		if err != nil || string(got) != tt.want {
			t.Errorf("a reader with a burst of %d read %q, %v; want %q, nil", tt.burst, got, err, tt.want)
		}
	}
	if got, _ := readAll(t, waiting); string(got) != "<s1>AbcDe" {
		t.Errorf("a reader waiting before any data read %q, want %q", got, "<s1>AbcDe")
	}

	// A reader that has started never receives setup data again; a new
	// reader starting after a change receives the new setup.
	second := NewSetup([]byte("<s2"), []byte(">"))
	r.SetSetup(second)
	r.AppendContinuation([]byte("f"))
	r.Append([]byte("G"))
	if got, _ := readAll(t, waiting); string(got) != "fG" {
		t.Errorf("a reader that had started read %q after a setup change, want %q", got, "fG")
	}
	if got, _ := readAll(t, r.NewReader(1)); string(got) != "<s2>G" {
		t.Errorf("a new reader read %q after a setup change, want %q", got, "<s2>G")
	}
	if second.Len() != 4 {
		t.Errorf("Len() = %d, want 4", second.Len())
	}

	// With no setup, a reader starts at the next chunk it may start at.
	r.SetSetup(nil)
	late := r.NewReader(0)
	r.AppendContinuation([]byte("h"))
	r.Append([]byte("I"))
	if got, _ := readAll(t, late); string(got) != "I" {
		t.Errorf("a reader without setup read %q, want %q", got, "I")
	}
}

// TestRingJoinAfterTail checks that a reader whose burst reaches past the
// oldest chunk held, which a reader may not start at, moves on to the
// first chunk it may start at.
func TestRingJoinAfterTail(t *testing.T) {
	r := NewRing(3, 64, 0)
	r.Append([]byte("A"))
	r.AppendContinuation([]byte("b"))
	r.AppendContinuation([]byte("c"))
	r.Append([]byte("D")) // Drops "A": the oldest chunk held is "b".
	if got, _ := readAll(t, r.NewReader(1<<20)); string(got) != "D" {
		t.Errorf("read %q, want %q", got, "D")
	}
}

// TestRingBoundary checks that a Read stops before a chunk that starts a
// different stream, that the next Read reports it, and that a reader
// starting at such a chunk does not.
func TestRingBoundary(t *testing.T) {
	r := NewRing(1<<20, 64, 0)
	rd := r.NewReader(0)
	r.Append([]byte("a"))
	r.Append([]byte("b"))
	r.MarkBoundary()
	r.Append([]byte("C"))
	r.Append([]byte("D"))
	type read struct {
		data     string
		boundary bool
	}
	var got []read
	for {
		bufs, err := rd.Read(nil, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		if len(bufs) == 0 {
			break
		}
		got = append(got, read{string(bytes.Join(bufs, nil)), rd.Boundary()})
	}
	want := []read{{"ab", false}, {"CD", true}}
	if !slices.Equal(got, want) {
		t.Errorf("reads = %v, want %v", got, want)
	}
	if bufs, _ := rd.Read(nil, 1<<20); len(bufs) != 0 || rd.Boundary() {
		t.Errorf("a Read with nothing new returned %q with Boundary %t, want nothing and false", bufs, rd.Boundary())
	}

	// Only the next chunk is marked.
	r.Append([]byte("e"))
	if bufs, _ := rd.Read(nil, 1<<20); string(bytes.Join(bufs, nil)) != "e" || rd.Boundary() {
		t.Errorf("after the boundary, Read returned %q with Boundary %t, want \"e\" and false", bufs, rd.Boundary())
	}

	// A reader whose first chunk is a boundary starts there; to it, the
	// chunk is no boundary.
	r.MarkBoundary()
	r.Append([]byte("F"))
	late := r.NewReader(1)
	if bufs, _ := late.Read(nil, 1<<20); string(bytes.Join(bufs, nil)) != "F" || late.Boundary() {
		t.Errorf("a reader starting at a boundary read %q with Boundary %t, want \"F\" and false", bufs, late.Boundary())
	}
}

func TestRingNext(t *testing.T) {
	r := NewRing(1<<20, 64, 0)
	setup := NewSetup([]byte("<h>"))
	r.AppendContinuation([]byte("x")) // Not a start: passed over.
	r.SetSetup(setup)
	r.Append([]byte("a"))
	r.AppendContinuation([]byte("b"))
	r.MarkBoundary()
	r.Append([]byte("c"))
	rd := r.NewReader(1 << 20)
	want := []Chunk{
		{Data: []byte("a"), Join: true, Setup: setup},
		{Data: []byte("b"), Setup: setup},
		{Data: []byte("c"), Join: true, Setup: setup, Boundary: true},
	}
	for i, w := range want {
		c, ok, err := rd.Next()
		if !ok || err != nil || string(c.Data) != string(w.Data) || c.Join != w.Join || c.Setup != w.Setup || c.Boundary != w.Boundary {
			t.Fatalf("chunk %d = %+v, %t, %v; want %+v", i, c, ok, err, w)
		}
	}
	if _, ok, err := rd.Next(); ok || err != nil {
		t.Errorf("Next with nothing new = %t, %v; want false, nil", ok, err)
	}
	r.Close()
	if _, _, err := rd.Next(); !errors.Is(err, ErrEnded) {
		t.Errorf("Next after the end = %v, want ErrEnded", err)
	}

	// A reader whose first chunk is a boundary does not report it.
	r = NewRing(1<<20, 64, 0)
	late := r.NewReader(0)
	r.MarkBoundary()
	r.Append([]byte("d"))
	if c, ok, _ := late.Next(); !ok || c.Boundary {
		t.Errorf("a reader's first chunk = %+v, %t; want it without a boundary", c, ok)
	}

	// A reader the writer overtook lags.
	r = NewRing(1<<20, 2, 0)
	slow := r.NewReader(0)
	r.Append([]byte("d"))
	if _, ok, err := slow.Next(); !ok || err != nil {
		t.Fatalf("Next = %v, %v", ok, err)
	}
	for range 3 {
		r.Append([]byte("e"))
	}
	if _, _, err := slow.Next(); !errors.Is(err, ErrLagged) {
		t.Errorf("Next of an overtaken reader = %v, want ErrLagged", err)
	}
}

func TestRingLast(t *testing.T) {
	r := NewRing(1<<20, 4, 0)
	if got := r.Last(3); len(got) != 0 {
		t.Errorf("Last of an empty ring = %q, want nothing", got)
	}
	for _, s := range []string{"a", "b", "c", "d", "e"} {
		r.Append([]byte(s))
	}
	if got := bytes.Join(r.Last(3), nil); string(got) != "cde" {
		t.Errorf("Last(3) = %q, want \"cde\"", got)
	}
	// Only the chunks still held: the ring keeps 4.
	if got := bytes.Join(r.Last(10), nil); string(got) != "bcde" {
		t.Errorf("Last(10) = %q, want \"bcde\"", got)
	}
}

// title returns b's title, or "" when b is nil.
func title(b *meta.Block) string {
	if b == nil {
		return ""
	}
	return b.Title()
}

// TestRingMetadata checks that each chunk keeps the metadata that applied
// when it was appended, that a Read never returns data with two
// different titles, and that a reader that joins behind the newest data
// gets the title of the data it starts at.
func TestRingMetadata(t *testing.T) {
	r := NewRing(1<<20, 64, 0)
	rd := r.NewReader(0)
	r.Append([]byte("a"))
	r.SetMetadata(meta.NewBlock("One"))
	r.Append([]byte("b"))
	r.Append([]byte("c"))
	r.SetMetadata(meta.NewBlock("Two"))
	r.Append([]byte("d"))

	type read struct{ data, title string }
	var got []read
	for {
		bufs, err := rd.Read(nil, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		if len(bufs) == 0 {
			break
		}
		got = append(got, read{string(bytes.Join(bufs, nil)), title(rd.Metadata())})
	}
	want := []read{{"a", ""}, {"bc", "One"}, {"d", "Two"}}
	if !slices.Equal(got, want) {
		t.Errorf("reads = %v, want %v", got, want)
	}

	late := r.NewReader(2)
	if bufs, err := late.Read(nil, 1<<20); err != nil || string(bytes.Join(bufs, nil)) != "c" || title(late.Metadata()) != "One" {
		t.Errorf("a reader joining two bytes back read %q with title %q and error %v, want \"c\" with title One", bufs, title(late.Metadata()), err)
	}

	next := r.NewReader(4)
	var titles []string
	for {
		c, ok, err := next.Next()
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			break
		}
		titles = append(titles, string(c.Data)+":"+title(c.Metadata))
	}
	if want := []string{"a:", "b:One", "c:One", "d:Two"}; !slices.Equal(titles, want) {
		t.Errorf("Next returned %v, want %v", titles, want)
	}
}

func TestRingOmitSetup(t *testing.T) {
	r := NewRing(1<<20, 64, 0)
	r.SetSetup(NewSetup([]byte("<s>")))
	r.Append([]byte("A"))
	r.Append([]byte("B"))
	rd := r.NewReader(1)
	rd.OmitSetup()
	if got, err := readAll(t, rd); err != nil || string(got) != "B" {
		t.Errorf("a reader omitting setup read %q, %v; want \"B\"", got, err)
	}
	if got, _ := readAll(t, r.NewReader(1)); string(got) != "<s>B" {
		t.Errorf("a reader read %q, want \"<s>B\"", got)
	}
}

// TestRingReleasesDroppedChunks checks that the chunks dropped to keep
// within maxBytes are no longer held by their slots, so that a ring with
// many more slots than chunks keeps only maxBytes of data alive.
func TestRingReleasesDroppedChunks(t *testing.T) {
	const maxBytes, chunk = 4096, 500
	r := NewRing(maxBytes, maxBytes/64, 0)
	rd := r.NewReader(0)
	r.Append(make([]byte, chunk))
	if _, ok, err := rd.Next(); !ok || err != nil {
		t.Fatalf("Next = %v, %v", ok, err)
	}
	for range 1000 {
		r.Append(make([]byte, chunk))
	}
	held := 0
	for i := range r.slots {
		if c := r.slots[i].Load(); c != nil {
			held += len(c.data)
		}
	}
	if held > maxBytes {
		t.Errorf("the slots hold %d bytes of data, want at most maxBytes, %d", held, maxBytes)
	}
	if _, _, err := rd.Next(); !errors.Is(err, ErrLagged) {
		t.Errorf("a reader left behind got %v, want ErrLagged", err)
	}
	if got := len(r.Last(100)); got != maxBytes/chunk {
		t.Errorf("Last returned %d chunks, want the %d still held", got, maxBytes/chunk)
	}
}

// TestRingNewReaderOfDroppedChunk checks that a reader whose first chunk
// is dropped before its first read starts at the oldest one left where a
// reader may start, and that it lags like any other from then on.
func TestRingNewReaderOfDroppedChunk(t *testing.T) {
	for _, next := range []bool{false, true} {
		r := NewRing(1<<20, 4, 0)
		for _, s := range []string{"a", "b", "c", "d"} {
			r.Append([]byte(s))
		}
		rd := r.NewReader(1 << 20)
		r.AppendContinuation([]byte("e"))
		r.Append([]byte("f"))
		if next {
			c, ok, err := rd.Next()
			if !ok || err != nil || string(c.Data) != "c" {
				t.Errorf("Next = %q, %v, %v, want c", c.Data, ok, err)
			}
		} else if got, err := rd.Read(nil, 1); err != nil || len(got) != 1 || string(got[0]) != "c" {
			t.Errorf("Read = %q, %v, want c", got, err)
		}
		for range 4 {
			r.Append([]byte("g"))
		}
		if _, err := rd.Read(nil, 1); !errors.Is(err, ErrLagged) {
			t.Errorf("a reader that had started and fell behind got %v, want ErrLagged", err)
		}
	}
}

// TestRingWakesForwardersSooner checks that a reader that passes the data on
// does not wait as long as a listener for data that follows other data.
func TestRingWakesForwardersSooner(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := NewRing(1<<20, 64, time.Second)
		r.Append([]byte("first")) // Wakes both at once, and begins the intervals.
		rd := r.NewReader(0)
		begin := time.Now()
		listener, forwarder := rd.Wait(), rd.WaitForward()
		r.Append([]byte("second"))
		<-forwarder
		if d := time.Since(begin); d != forwardInterval {
			t.Errorf("a forwarding reader was woken after %s, want %s", d, forwardInterval)
		}
		<-listener
		if d := time.Since(begin); d != time.Second {
			t.Errorf("a listener was woken after %s, want 1s", d)
		}

		// The end of the stream wakes both at once.
		r.Append([]byte("third"))
		listener, forwarder = rd.Wait(), rd.WaitForward()
		begin = time.Now()
		r.Close()
		<-forwarder
		<-listener
		if d := time.Since(begin); d != 0 {
			t.Errorf("the end of the stream woke the readers after %s, want at once", d)
		}
	})
}

// TestRingWakesReadersBeforeItFills checks that readers do not sleep
// through a burst that would push what they have not read out of the ring.
func TestRingWakesReadersBeforeItFills(t *testing.T) {
	for _, tt := range []struct {
		name            string
		maxBytes, slots int
	}{
		{"by bytes", 64 << 10, 4096},
		{"by chunks", 1 << 30, 64},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := NewRing(tt.maxBytes, tt.slots, time.Second)
				rd := r.NewReader(0)
				begin, read := time.Now(), 0
				for range 500 { // Several times what the ring holds, at once.
					w := rd.Wait()
					bufs, err := rd.Read(nil, 1<<30)
					if err != nil {
						t.Fatalf("the reader lost its place after %d chunks: %v", read, err)
					}
					read += len(bufs)
					// Appends until the reader is woken, which must come
					// before the ring is full.
					for woken := false; !woken; {
						r.Append(chunkOf('x', 1024))
						select {
						case <-w:
							woken = true
						default:
						}
					}
				}
				if d := time.Since(begin); d != 0 {
					t.Errorf("the burst took %s, so the readers waited for an interval", d)
				}
			})
		})
	}
}
