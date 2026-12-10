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
	f := Frame(1)
	h, status := mp3.Parse(f)
	if status != codec.Valid || h.Length != FrameSize || h.Samples != 1152 || h.SampleRate != 44100 {
		t.Fatalf("Parse = %+v, %v", h, status)
	}
	if !bytes.Equal(f[4:], bytes.Repeat([]byte{1}, FrameSize-4)) {
		t.Error("the payload is not filled with fill")
	}
}
