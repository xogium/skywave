// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package dejitter

import (
	"math"
	"math/rand/v2"
	"testing"
	"time"
)

// frame is 20 ms of audio, as an Opus packet holds.
const frame = 20 * time.Millisecond

// release is when the simulation released frame number n.
type release struct {
	n  int
	at time.Duration
}

// simulate pushes frames that arrive at the times arrivals gives, in
// order, into a Buffer of depth, releases each as soon as it is due, and
// drains the Buffer after the last arrival. It returns every release
// and the Buffer. Time is simulated: nothing waits.
func simulate(t *testing.T, depth time.Duration, arrivals []time.Duration) ([]release, *Buffer[int]) {
	t.Helper()
	b := New[int](depth)
	var out []release
	now, next := time.Duration(0), 0
	pop := func() {
		for {
			n, ok := b.Pop(now)
			if !ok {
				return
			}
			out = append(out, release{n: n, at: now})
		}
	}
	for {
		pop()
		if next == len(arrivals) {
			if b.Drained() {
				break
			}
			if !b.draining {
				b.Drain(now)
				continue
			}
		}
		wait, ok := b.Wait(now)
		switch {
		case next < len(arrivals) && (!ok || arrivals[next] <= now+wait):
			now = max(now, arrivals[next])
			b.Push(now, next, frame, 100)
			next++
		case ok:
			now += max(wait, time.Nanosecond)
		default:
			t.Fatal("the simulation has nothing to wait for")
		}
	}
	pop()
	for i, r := range out {
		if r.n != i {
			t.Fatalf("release %d is frame %d: frames were dropped, repeated or reordered", i, r.n)
		}
	}
	if len(out) != len(arrivals) {
		t.Fatalf("%d frames were released of %d pushed", len(out), len(arrivals))
	}
	return out, b
}

// paced returns the arrival times of n frames from a source whose clock
// runs ppm parts per million fast, each delayed by up to jitter.
func paced(n int, ppm float64, jitter time.Duration, seed uint64) []time.Duration {
	rng := rand.New(rand.NewPCG(seed, seed)) //nolint:gosec // Simulated jitter must repeat from its seed.
	period := float64(frame) / (1 + ppm/1e6)
	arrivals := make([]time.Duration, n)
	last := time.Duration(0)
	for i := range arrivals {
		at := time.Duration(float64(i) * period)
		if jitter > 0 {
			at += time.Duration(rng.Int64N(int64(jitter)))
		}
		// TCP delivers in order.
		last = max(last, at)
		arrivals[i] = last
	}
	return arrivals
}

// spacing returns the largest gap between releases after the first
// second, and the largest distance of a release from an even pace.
func spacing(out []release) (maxGap time.Duration) {
	for i := 1; i < len(out); i++ {
		if out[i].at < time.Second+out[0].at {
			continue
		}
		maxGap = max(maxGap, out[i].at-out[i-1].at)
	}
	return maxGap
}

func TestSteadySource(t *testing.T) {
	depth := 2 * time.Second
	out, b := simulate(t, depth, paced(30000, 0, 0, 1)) // 10 minutes.
	if out[0].at != depth-frame {
		t.Errorf("the first frame was released at %s, want once the buffer held %s", out[0].at, depth)
	}
	if gap := spacing(out); gap > frame+time.Millisecond {
		t.Errorf("a steady source's frames were released up to %s apart, want about %s", gap, frame)
	}
	if b.Underruns() != 0 {
		t.Errorf("a steady source caused %d underruns", b.Underruns())
	}
}

// TestDriftingSources checks that over six hours the release rate
// follows a source whose clock is off by up to 1000 ppm, without
// underruns, and that the depth stays near its target.
func TestDriftingSources(t *testing.T) {
	for _, ppm := range []float64{-1000, -200, 200, 1000} {
		depth := 2 * time.Second
		arrivals := paced(6*3600*50, ppm, 0, 2)
		b := New[int](depth)
		now := time.Duration(0)
		minDepth, maxDepth := time.Hour, time.Duration(0)
		for i, at := range arrivals {
			now = at
			b.Push(now, i, frame, 100)
			for {
				if _, ok := b.Pop(now); !ok {
					break
				}
			}
			if now > time.Hour {
				d := b.Depth(now)
				minDepth, maxDepth = min(minDepth, d), max(maxDepth, d)
			}
		}
		if b.Underruns() != 0 {
			t.Errorf("%+.0f ppm: %d underruns", ppm, b.Underruns())
		}
		if want := 1 + ppm/1e6; math.Abs(b.Rate()-want) > 50e-6 {
			t.Errorf("%+.0f ppm: the release rate is %.6f after six hours, want about %.6f", ppm, b.Rate(), want)
		}
		if minDepth < depth*8/10 || maxDepth > depth*13/10 {
			t.Errorf("%+.0f ppm: the depth ranged from %s to %s after the first hour, want near %s", ppm, minDepth, maxDepth, depth)
		}
	}
}

// TestBurstySource checks that frames arriving in clumps, as over a
// poor link, are released at an even pace.
func TestBurstySource(t *testing.T) {
	depth := 2 * time.Second
	// Up to 1.5 s late each, in order: arrivals come in clumps.
	arrivals := paced(30000, 0, 1500*time.Millisecond, 3)
	out, b := simulate(t, depth, arrivals)
	if b.Underruns() != 0 {
		t.Errorf("jitter within the depth caused %d underruns", b.Underruns())
	}
	if gap := spacing(out); gap > frame*11/10 {
		t.Errorf("bursty arrivals were released up to %s apart, want an even %s", gap, frame)
	}
	var arrivalGap time.Duration
	for i := 1; i < len(arrivals); i++ {
		arrivalGap = max(arrivalGap, arrivals[i]-arrivals[i-1])
	}
	if arrivalGap < 500*time.Millisecond {
		t.Fatalf("the simulated source is not bursty: its largest gap is %s", arrivalGap)
	}
}

// TestStallRefills checks that a stall longer than the depth empties
// the buffer once, which then fills to its depth again before it
// releases more.
func TestStallRefills(t *testing.T) {
	depth := time.Second
	arrivals := paced(1000, 0, 0, 4)
	for i := 500; i < len(arrivals); i++ {
		arrivals[i] += 3 * time.Second
	}
	out, b := simulate(t, depth, arrivals)
	if b.Underruns() != 1 {
		t.Errorf("a 3 s stall caused %d underruns, want 1", b.Underruns())
	}
	// Frame 500 arrives 3 s late; the buffer releases it once it holds
	// a second of audio again.
	if got, want := out[500].at, arrivals[549]; got != want {
		t.Errorf("after the stall the next frame was released at %s, want %s, when a second of audio had arrived", got, want)
	}
}

// TestDrain checks that a source that ends with less than the depth
// buffered has it released at once and at pace.
func TestDrain(t *testing.T) {
	depth := 2 * time.Second
	out, b := simulate(t, depth, paced(30, 0, 0, 5)) // 600 ms, less than the depth.
	if out[0].at != 29*frame {
		t.Errorf("the first frame was released at %s, want when the source ended", out[0].at)
	}
	// At pace, within the control loop's largest correction.
	if got := out[29].at - out[0].at; got < 29*frame*99/100 || got > 29*frame*101/100 {
		t.Errorf("the drained frames took %s, want %s at pace", got, 29*frame)
	}
	if !b.Drained() || b.Underruns() != 0 {
		t.Errorf("Drained = %v, underruns %d", b.Drained(), b.Underruns())
	}
}

// TestValuesWithoutAudio checks that a value without audio, such as a
// title, is released with the audio that follows it.
func TestValuesWithoutAudio(t *testing.T) {
	b := New[string](100 * time.Millisecond)
	b.Push(0, "a", 60*time.Millisecond, 100)
	b.Push(0, "title", 0, 100)
	b.Push(0, "b", 60*time.Millisecond, 100)
	var got []string
	// The release clock runs slightly slow while the buffer holds less
	// than its depth, so b and the title are due a little after 60 ms.
	for _, now := range []time.Duration{0, 59 * time.Millisecond, 70 * time.Millisecond} {
		for {
			v, ok := b.Pop(now)
			if !ok {
				break
			}
			got = append(got, v+"@"+now.String())
		}
	}
	want := []string{"a@0s", "title@70ms", "b@70ms"}
	if len(got) != len(want) {
		t.Fatalf("released %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("released %q, want %q", got, want)
		}
	}
}

func TestFull(t *testing.T) {
	b := New[int](time.Second)
	for i := 0; !b.Full(); i++ {
		if i > 1000 {
			t.Fatal("the buffer is never full")
		}
		b.Push(0, i, 100*time.Millisecond, 100)
	}
	if held := b.Depth(0); held <= 2*time.Second+Room || held > 2*time.Second+Room+100*time.Millisecond {
		t.Errorf("the buffer is full holding %s, want just over %s", held, 2*time.Second+Room)
	}
}

// TestDriftAndJitterForADay checks a day of a source 300 ppm fast whose
// frames arrive up to a second late: no underruns, frames in order, and
// the depth near its target.
func TestDriftAndJitterForADay(t *testing.T) {
	depth := 2 * time.Second
	arrivals := paced(24*3600*50, 300, time.Second, 6)
	b := New[int](depth)
	next, want := 0, 0
	maxDepth := time.Duration(0)
	pop := func(now time.Duration) {
		for {
			n, ok := b.Pop(now)
			if !ok {
				return
			}
			if n != want {
				t.Fatalf("frame %d was released when frame %d was due", n, want)
			}
			want++
		}
	}
	now := time.Duration(0)
	for next < len(arrivals) {
		pop(now)
		if wait, ok := b.Wait(now); ok && now+wait < arrivals[next] {
			now += max(wait, time.Nanosecond)
			continue
		}
		now = max(now, arrivals[next])
		b.Push(now, next, frame, 100)
		next++
		if now > time.Hour {
			maxDepth = max(maxDepth, b.Depth(now))
		}
	}
	if b.Underruns() != 0 {
		t.Errorf("%d underruns in a day", b.Underruns())
	}
	if held := len(arrivals) - want; held <= 0 || time.Duration(held)*frame > depth+2*time.Second {
		t.Errorf("%d of %d frames were released by the end of the day", want, len(arrivals))
	}
	if maxDepth > depth+time.Second+100*time.Millisecond {
		t.Errorf("the depth reached %s, more than its %s and the jitter", maxDepth, depth)
	}
}

// TestWaitForUnderrun checks that once everything held is released,
// Wait says when the release clock runs out, so that a caller that
// sleeps for what Wait returns counts the underrun when it happens
// rather than at the next push.
func TestWaitForUnderrun(t *testing.T) {
	b := New[int](100 * time.Millisecond)
	b.Push(0, 1, 100*time.Millisecond, 100)
	if _, ok := b.Pop(0); !ok {
		t.Fatal("a buffer holding its depth released nothing")
	}
	now := time.Duration(0)
	for wakes := 0; ; wakes++ {
		wait, ok := b.Wait(now)
		if !ok {
			break
		}
		if wakes == 3 {
			t.Fatalf("Wait still has something pending after %d waits, at %s", wakes, now)
		}
		now += wait
	}
	if b.Underruns() != 1 {
		t.Fatalf("Underruns = %d once Wait has nothing pending, want 1", b.Underruns())
	}
	if now < 99*time.Millisecond || now > 101*time.Millisecond {
		t.Errorf("the underrun was counted at %s, want when 100ms of audio had run out", now)
	}
	b.Drain(now)
	if _, ok := b.Wait(now); ok {
		t.Error("Wait has something pending for a drained buffer that holds nothing")
	}
}

// TestValuesWithoutAudioBounded checks that values without audio, which do not
// fill the Buffer's depth, are held only up to MaxItems or MaxBytes:
// then Full reports so and the Buffer starts releasing them.
func TestValuesWithoutAudioBounded(t *testing.T) {
	for _, tt := range []struct {
		name string
		size int
	}{{"many", 1}, {"large", 1 << 20}} {
		t.Run(tt.name, func(t *testing.T) {
			b := New[int](2 * time.Second)
			pushed := 0
			for ; !b.Full(); pushed++ {
				if pushed > MaxItems {
					t.Fatalf("the Buffer is not full after %d values without audio", pushed)
				}
				b.Push(0, pushed, 0, tt.size)
			}
			if got, ok := b.Pop(time.Millisecond); !ok || got != 0 {
				t.Fatalf("a full Buffer of values without audio released %d, %v; want the first", got, ok)
			}
			for range pushed - 1 {
				if _, ok := b.Pop(time.Millisecond); !ok {
					t.Fatal("the Buffer stopped releasing values without audio")
				}
			}
			if b.Full() {
				t.Error("the Buffer is still full once it released everything")
			}
		})
	}
}
