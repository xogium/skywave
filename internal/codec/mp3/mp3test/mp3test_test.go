// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package mp3test

import (
	"bytes"
	"testing"

	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/mp3"
)

func TestFrameParses(t *testing.T) {
	f := Frame(0x81)
	h, status := mp3.Parse(f)
	if status != codec.Valid || h.Length != FrameSize || h.Samples != 1152 || h.SampleRate != 44100 {
		t.Fatalf("Parse = %+v, %v", h, status)
	}
	if f[4] != 0 || f[5] != 1 || !bytes.Equal(f[6:], bytes.Repeat([]byte{0x81}, FrameSize-6)) {
		t.Error("the payload is not filled with fill after a main_data_begin of 0")
	}
	var s mp3.Seam
	if !bytes.Equal(s.Apply(f), f) || !s.Done() {
		t.Error("the frame needs data of the frames before it")
	}
}
