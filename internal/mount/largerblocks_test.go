// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package mount

import (
	"encoding/binary"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/codec/flac/flactest"
	"github.com/xogium/skywave/internal/codec/ogg/oggtest"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/eventually"
	"github.com/xogium/skywave/internal/stream"
)

// TestLargerFLACBlocksWarned checks that an Ogg FLAC stream that goes on
// with larger blocks keeps its listeners and logs why some of their
// players fall silent, once, and that smaller or equal blocks log
// nothing.
func TestLargerFLACBlocksWarned(t *testing.T) {
	reg, logs := fallbackRegistryWith(t, func(c *config.Mount) { c.ReconnectGrace = config.Duration(time.Minute) }, [2]string{"/live", ""})
	m := reg.Lookup("/live")
	const id = "SW-FLAC-LARGER-BLOCKS"
	var r *reader
	link := func(serial uint32, block uint16, audio string) {
		t.Helper()
		info := flactest.StreamInfo(true)
		binary.BigEndian.PutUint16(info[6:], block)
		src := feed(t, m, "audio/ogg")
		src.SetKey("codec=flac sample_rate=44100 channels=2 bits_per_sample=16")
		src.SetSetup(stream.NewSetup(oggtest.Page(serial, 0, oggtest.BOS, 0, false, append([]byte("\x7fFLAC\x01\x00\x00\x00fLaC"), info...))))
		src.Write([]byte(audio))
		if r == nil {
			r = join(t, m, nil)
		}
		r.until(audio, nil)
		src.Close()
	}
	link(1, 4096, "first")
	link(2, 4096, "same")
	link(3, 1152, "smaller")
	if strings.Contains(logs.String(), id) {
		t.Errorf("blocks that did not grow were warned about:\n%s", logs.String())
	}
	link(4, 4608, "larger")
	eventually.True(t, 5*time.Second, "the warning", func() bool { return strings.Contains(logs.String(), id) })
	for _, want := range []string{"mount=/live", "block_size=4608", "previous_block_size=1152"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("the warning lacks %q:\n%s", want, logs.String())
		}
	}
	link(5, 1152, "small again")
	link(6, 4096, "large again")
	time.Sleep(20 * time.Millisecond) // A second line would be logged on a goroutine.
	if n := strings.Count(logs.String(), "id="+id); n != 1 {
		t.Errorf("the warning was logged %d times within a minute, want once", n)
	}
}
