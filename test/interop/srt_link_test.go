// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build interop

package interop

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// badLink is a UDP link on the loopback interface that loses one packet
// in twenty each way, and holds another one in twenty back so that it
// arrives after later ones. Its choices follow a fixed seed.
type badLink struct {
	in  net.PacketConn
	out net.Conn

	mu   sync.Mutex
	rng  *rand.Rand
	from net.Addr
}

// heldBack is how long a badLink holds a packet that is to arrive late.
const heldBack = 15 * time.Millisecond

// startBadLink starts a link to the UDP address to, which ends with the
// test, and returns the address packets are sent to.
func startBadLink(t *testing.T, to string) string {
	t.Helper()
	var lc net.ListenConfig
	in, err := lc.ListenPacket(context.Background(), "udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var d net.Dialer
	out, err := d.DialContext(context.Background(), "udp4", to)
	if err != nil {
		t.Fatal(err)
	}
	l := &badLink{in: in, out: out, rng: rand.New(rand.NewPCG(1, 2))} //nolint:gosec // Chooses which packets a test link loses.
	var running sync.WaitGroup
	running.Go(l.forward)
	running.Go(l.back)
	t.Cleanup(func() {
		if err := errors.Join(in.Close(), out.Close()); err != nil {
			t.Errorf("the link did not close: %v", err)
		}
		running.Wait()
	})
	return in.LocalAddr().String()
}

// forward passes the source's packets on until the link closes.
func (l *badLink) forward() {
	b := make([]byte, 2048)
	for {
		n, from, err := l.in.ReadFrom(b)
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			continue
		}
		l.mu.Lock()
		l.from = from
		l.mu.Unlock()
		l.pass(b[:n], func(p []byte) { _, _ = l.out.Write(p) }) // A packet that cannot be sent is one more lost.
	}
}

// back passes the server's packets to the source until the link closes.
func (l *badLink) back() {
	b := make([]byte, 2048)
	for {
		n, err := l.out.Read(b)
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			continue
		}
		l.mu.Lock()
		to := l.from
		l.mu.Unlock()
		l.pass(b[:n], func(p []byte) { _, _ = l.in.WriteTo(p, to) }) // A packet that cannot be sent is one more lost.
	}
}

// pass sends p with send, late or not at all.
func (l *badLink) pass(p []byte, send func([]byte)) {
	l.mu.Lock()
	fate := l.rng.Float64()
	l.mu.Unlock()
	switch {
	case fate < 0.05:
	case fate < 0.10:
		late := bytes.Clone(p)
		time.AfterFunc(heldBack, func() { send(late) })
	default:
		send(p)
	}
}

// gstLaunchSRT returns the path of a gst-launch-1.0 whose GStreamer can
// send over SRT, or skips the test.
func gstLaunchSRT(t *testing.T) string {
	t.Helper()
	launch, err := exec.LookPath("gst-launch-1.0")
	if err != nil {
		// Where GStreamer's own macOS packages put it, outside PATH.
		launch, err = exec.LookPath("/Library/Frameworks/GStreamer.framework/Commands/gst-launch-1.0")
	}
	if err != nil {
		if slices.Contains(strings.Split(os.Getenv("SKYWAVE_INTEROP_REQUIRE"), ","), "gstreamer") {
			t.Fatalf("GStreamer is required by SKYWAVE_INTEROP_REQUIRE but gst-launch-1.0 is not installed: %v", err)
		}
		t.Skip("gst-launch-1.0 is not installed")
	}
	inspect := filepath.Join(filepath.Dir(launch), "gst-inspect-1.0")
	for _, element := range []string{"srtsink", "mpegaudioparse"} {
		if out, err := exec.CommandContext(context.Background(), inspect, "--exists", element).CombinedOutput(); err != nil { //nolint:gosec // inspect is next to the gst-launch-1.0 found above.
			needSRT(t, "gstreamer", fmt.Sprintf("it has no %s element (%v):\n%s", element, err, out))
		}
	}
	return launch
}

// noiseMP3 writes a minute of noise as MP3 to a file and returns its
// path. No two frames of noise are alike, so that a frame missing from a
// recording, or out of place, shows.
func noiseMP3(t *testing.T) string {
	t.Helper()
	file := filepath.Join(tempDir(t), "noise.mp3")
	out, err := exec.CommandContext(context.Background(), need(t, "ffmpeg"), "-nostdin", "-hide_banner", "-loglevel", "error", //nolint:gosec // ffmpeg is found by need.
		"-f", "lavfi", "-i", "anoisesrc=duration=60:color=pink:amplitude=0.3:sample_rate=44100:seed=1",
		"-c:a", "libmp3lame", "-b:a", "128k", "-write_xing", "0", "-id3v2_version", "0", file).CombinedOutput()
	if err != nil {
		t.Fatalf("ffmpeg could not encode the noise: %v\n%s", err, out)
	}
	return file
}

// TestSRTLinks streams a file over SRT with ffmpeg and with GStreamer,
// which both use libsrt, over a clean link and over one that loses and
// reorders packets. A listener must receive the file's frames as they
// are, in order and without a gap, since SRT has lost packets sent again.
func TestSRTLinks(t *testing.T) {
	const latency = 500 * time.Millisecond
	for _, sender := range []struct {
		name string
		find func(*testing.T) string
		args func(file, addr string) []string
	}{
		{"ffmpeg", ffmpegSRT, func(file, addr string) []string {
			q := url.Values{"streamid": {"/srt"}, "passphrase": {srtPassphrase}, "pbkeylen": {"32"}, "pkt_size": {"1316"},
				"latency": {fmt.Sprint(latency.Microseconds())}}
			return []string{"-nostdin", "-hide_banner", "-loglevel", "warning", "-re", "-i", file, "-c", "copy",
				"-write_xing", "0", "-id3v2_version", "0", "-f", "mp3", "srt://" + addr + "?" + q.Encode()}
		}},
		{"gstreamer", gstLaunchSRT, func(file, addr string) []string {
			// The address comes first: setting it resets the rest.
			return []string{"-q", "filesrc", "location=" + file, "!", "mpegaudioparse", "!", "srtsink", "uri=srt://" + addr,
				"mode=caller", "streamid=/srt", "passphrase=" + srtPassphrase, "pbkeylen=32",
				fmt.Sprintf("latency=%d", latency.Milliseconds()), "sync=true"}
		}},
	} {
		for _, bad := range []bool{false, true} {
			link := "clean link"
			if bad {
				link = "bad link"
			}
			t.Run(sender.name+"/"+link, func(t *testing.T) {
				tool := sender.find(t)
				noise := noiseMP3(t)
				s := startSRTServer(t, "/srt")
				addr := s.srtAddr
				if bad {
					addr = startBadLink(t, addr)
				}
				startSource(t, tool, sender.args(noise, addr)...)
				recording := record(t, s.server, "/srt", 12*time.Second)
				sent, err := os.ReadFile(noise) //nolint:gosec // The test's own file.
				if err != nil {
					t.Fatal(err)
				}
				got, err := os.ReadFile(recording) //nolint:gosec // The test's own recording.
				if err != nil {
					t.Fatal(err)
				}
				// 128 kbit/s are 16000 bytes a second.
				if len(got) < 10*16000 {
					t.Errorf("the listener received %d bytes in 12 seconds, want at least %d", len(got), 10*16000)
				}
				if !bytes.Contains(sent, got) {
					t.Errorf("the %d bytes the listener received are not a run of the file's bytes: audio is missing, changed or out of order", len(got))
				}
			})
		}
	}
}
